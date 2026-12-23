package shutdown

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/Spacegoose02/den-controller/internal/systems"
)

// Alerts sends news to the owner's phone, and keeps a system quiet while it is
// down on purpose.
type Alerts interface {
	Event(system, name, level, text string) error
	Mute(system string, d time.Duration) error
	Mutes() (map[string]int64, error)
}

const (
	quietKey = "shutdown.quiet"
	// quietFor is the longest a system stays quiet. If it is still down then,
	// the owner hears about it.
	quietFor = 12 * time.Hour
	// backFor is how long a system has to be back before it may alert again.
	// Problems from starting up need a few checks to clear.
	backFor = 3 * time.Minute
)

// hush is a system that a run keeps quiet.
type hush struct {
	Until int64 `json:"until"`
	After int64 `json:"after"` // readings up to here may be from before it went down
	Was   int64 `json:"was"`   // until when the owner had muted it already
	Array bool  `json:"array"` // only its array stops, so it is back when that starts

	back time.Time // since when it has been back
}

// tell sends an alert. A shutdown never fails because of it.
func (m *Manager) tell(level, text string) {
	if m.Alerts == nil {
		return
	}
	if err := m.Alerts.Event("", "", level, text); err != nil {
		log.Printf("shutdown: could not send an alert: %v", err)
	}
}

func (m *Manager) loadQuiet() error {
	m.quiet = map[string]*hush{}
	var raw []byte
	err := m.db.QueryRow(`SELECT value FROM settings WHERE key=?`, quietKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, &m.quiet)
}

// saveQuiet stores the list, so that it outlives the controller's own shutdown.
// The caller holds m.quietMu.
func (m *Manager) saveQuiet() {
	raw, err := json.Marshal(m.quiet)
	if err == nil {
		_, err = m.db.Exec(`INSERT INTO settings (key,value) VALUES (?,?) ON CONFLICT DO UPDATE SET value=excluded.value`, quietKey, raw)
	}
	if err != nil {
		log.Printf("shutdown: could not store what is quiet: %v", err)
	}
}

// hush mutes the systems that a run takes down. A longer mute that the owner
// set stays as it is.
func (m *Manager) hush(r *Run) {
	if m.Alerts == nil {
		return
	}
	todo := map[string]*hush{}
	for _, s := range r.Steps {
		if s.Kind != stepArrayStop && s.Kind != stepOff {
			continue
		}
		// The other servers of a cluster stay on, so they can still alert.
		if r.Kind == Server && strings.Contains(s.Target, "/") {
			continue
		}
		if todo[s.System] == nil {
			todo[s.System] = &hush{Array: true}
		}
		if s.Kind == stepOff {
			todo[s.System].Array = false
		}
	}
	if len(todo) == 0 {
		return
	}
	m.quietMu.Lock()
	defer m.quietMu.Unlock()
	now := time.Now()
	have, err := m.Alerts.Mutes()
	for id, h := range todo {
		if err != nil {
			break
		}
		if have[id] > now.Add(quietFor).Unix() {
			delete(m.quiet, id)
			continue
		}
		h.Was = have[id]
		if old := m.quiet[id]; old != nil && old.Until == have[id] {
			h.Was = old.Was // the mute is from an earlier run
		}
		if err = m.Alerts.Mute(id, quietFor); err != nil {
			break
		}
		var set map[string]int64
		if set, err = m.Alerts.Mutes(); err == nil {
			h.Until, h.After = set[id], now.Unix()
			m.quiet[id] = h
		}
	}
	if err != nil {
		log.Printf("shutdown: could not mute alerts: %v", err)
	}
	m.saveQuiet()
}

// wentDown makes only later readings count as being back.
func (m *Manager) wentDown() {
	m.quietMu.Lock()
	defer m.quietMu.Unlock()
	if len(m.quiet) == 0 {
		return
	}
	for _, h := range m.quiet {
		h.After, h.back = time.Now().Unix(), time.Time{}
	}
	m.saveQuiet()
}

// unhush lets systems alert again once they are back. A system that a halted
// run never took down counts as back too.
func (m *Manager) unhush(now time.Time) {
	m.mu.Lock()
	busy := m.active != nil
	m.mu.Unlock()
	m.quietMu.Lock()
	defer m.quietMu.Unlock()
	if busy || m.Alerts == nil || len(m.quiet) == 0 {
		return
	}
	mutes, err := m.Alerts.Mutes()
	if err != nil {
		return
	}
	changed := false
	for id, h := range m.quiet {
		if mutes[id] != h.Until { // it ran out, or the owner changed it
			delete(m.quiet, id)
			changed = true
			continue
		}
		s, err := m.sys.Get(id)
		if errors.Is(err, systems.ErrNotFound) {
			delete(m.quiet, id)
			changed = true
			continue
		}
		if err != nil || !h.over(s, now) {
			h.back = time.Time{}
			continue
		}
		if h.back.IsZero() {
			h.back = now
		}
		if now.Sub(h.back) < backFor {
			continue
		}
		if err := m.Alerts.Mute(id, max(0, time.Unix(h.Was, 0).Sub(now))); err != nil {
			log.Printf("shutdown: could not unmute alerts: %v", err)
			continue
		}
		delete(m.quiet, id)
		changed = true
	}
	if changed {
		m.saveQuiet()
	}
}

// over reports whether a system runs again.
func (h *hush) over(s systems.System, now time.Time) bool {
	if !fresh(s, now) || s.Status.GoodAt <= h.After {
		return false
	}
	d := s.Status.Data
	if h.Array && d.Array != nil && d.Array.State == "stopped" {
		return false
	}
	for _, n := range d.Nodes {
		if !n.Online {
			return false
		}
	}
	return true
}

// report tells the owner how a run ended. Whoever stopped a run knows already.
func (m *Manager) report(r Run, cause error) {
	switch {
	case r.State == "done" && r.Kind == Auto:
		m.tell("ok", "Power cut: "+m.names(r)+" shut down as planned")
	case r.State == "done":
		m.tell("ok", r.Title+": done")
	case errors.Is(cause, errPower):
		text := "The power came back, so the shutdown ended early."
		if n := m.names(r); n != "" {
			text += " Already told to shut down: " + n
		}
		m.tell("warn", text)
	case r.State == "failed" && m.root.Err() == nil:
		m.tell("bad", r.Title+" failed. "+r.Message)
	}
}

// names lists the servers that a run told to shut down.
func (m *Manager) names(r Run) string {
	var out []string
	for _, s := range r.Steps {
		if s.Kind == stepOff && s.Began > 0 {
			out = append(out, strings.TrimPrefix(s.Title, "Shut down "))
		}
	}
	return strings.Join(out, ", ")
}

// quietly runs f with the alerts of what it takes down muted.
func (m *Manager) quietly(ctx context.Context, r *Run, f func(context.Context, *Run) error) error {
	m.hush(r)
	defer m.wentDown()
	return f(ctx, r)
}
