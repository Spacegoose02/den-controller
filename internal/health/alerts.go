package health

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/systems"
)

const (
	aboutLoad  = "load"
	aboutEvent = "event" // something that happened once, from Event

	loadHigh = 95.0             // percent of processor or memory
	loadFor  = 10 * time.Minute // before it counts
	// A problem has to show in two checks, 30 seconds apart, and be gone from
	// three, so that something that comes and goes doesn't ring all night.
	settle = 25 * time.Second
	gone   = 3
)

// sighting is a problem that is seen but not an alert yet, or an alert that
// may be over.
type sighting struct {
	since  time.Time
	missed int
}

type problem struct {
	level, about, text string
	after              time.Duration // how long it must last
}

// problems lists what a check found wrong, by key.
func problems(s systems.System, set Settings) map[string]problem {
	out := map[string]problem{}
	if away(s) {
		text := "Can't be reached: " + s.Status.Message
		level, about := "bad", plugin.AboutState
		if s.Kind == plugin.Printer.ID && s.Status.State != "auth" && s.Status.State != "cert" {
			level, about = "warn", plugin.AboutOther // most are switched off after use
		}
		switch s.Status.State {
		case "auth":
			text = "Refuses the controller's credential"
		case "cert":
			text = "Shows a different certificate than the one you accepted"
		}
		out["away"] = problem{level, about, text, time.Duration(set.DownAfter) * time.Minute}
		return out
	}
	d := s.Status.Data
	for _, i := range d.Issues {
		p := problem{i.Level, i.About, i.Text, settle}
		if i.About == plugin.AboutUPS {
			p.after = 0 // a power cut can't wait
		}
		// Two issues with one key: keep the worse one.
		if old, ok := out[i.Key]; !ok || old.level == "warn" {
			out[i.Key] = p
		}
	}
	for _, n := range d.Nodes {
		on := ""
		if len(d.Nodes) > 1 {
			on = " on " + n.Name
		}
		if n.CPU >= loadHigh {
			out["cpu|"+n.Name] = problem{"warn", aboutLoad, fmt.Sprintf("The processor%s has been at %.0f%% for a while", on, n.CPU), loadFor}
		}
		if n.Memory >= loadHigh {
			out["memory|"+n.Name] = problem{"warn", aboutLoad, fmt.Sprintf("Memory%s has been %.0f%% full for a while", on, n.Memory), loadFor}
		}
	}
	return out
}

// Alert is a problem that lasted long enough to matter.
type Alert struct {
	ID       int64  `json:"id"`
	SystemID string `json:"systemId"`
	System   string `json:"system"`
	About    string `json:"about"`
	Level    string `json:"level"`
	Text     string `json:"text"`
	Started  int64  `json:"startedAt"`
	Ended    int64  `json:"endedAt,omitempty"`
	Snoozed  int64  `json:"snoozedUntil,omitempty"`

	key       string
	toldLevel string
	toldAt    int64
	toldEnd   bool
	silent    bool
}

const alertCols = `id,system_id,system,key,about,level,text,started_at,ended_at,snoozed_until,told_level,told_at,told_end,silent`

func (m *Monitor) alerts(where string, args ...any) ([]Alert, error) {
	rows, err := m.db.Query(`SELECT `+alertCols+` FROM health_alerts WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Alert{}
	for rows.Next() {
		var a Alert
		if err := rows.Scan(&a.ID, &a.SystemID, &a.System, &a.key, &a.About, &a.Level, &a.Text, &a.Started, &a.Ended, &a.Snoozed,
			&a.toldLevel, &a.toldAt, &a.toldEnd, &a.silent); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// judge starts and ends alerts. A system that can't be read keeps the alerts
// it had, because nothing says that they are over.
func (m *Monitor) judge(list, fresh []systems.System) error {
	set, err := m.Settings()
	if err != nil {
		return err
	}
	open, err := m.alerts(`ended_at=0`)
	if err != nil {
		return err
	}
	now := m.now()
	bySystem := map[string]map[string]Alert{}
	for _, a := range open {
		if bySystem[a.SystemID] == nil {
			bySystem[a.SystemID] = map[string]Alert{}
		}
		bySystem[a.SystemID][a.key] = a
	}
	for _, s := range fresh {
		if !good(s) && !away(s) {
			continue // one missed check
		}
		found := problems(s, set)
		have := bySystem[s.ID]
		for _, key := range slices.Sorted(maps.Keys(found)) {
			p, id := found[key], s.ID+"|"+key
			see := m.pending[id]
			if see == nil {
				see = &sighting{since: now}
				m.pending[id] = see
			}
			see.missed = 0
			if a, ok := have[key]; ok {
				if a.Text != p.text || a.Level != p.level || a.System != s.Name {
					if _, err := m.db.Exec(`UPDATE health_alerts SET text=?,level=?,system=? WHERE id=?`, p.text, p.level, s.Name, a.ID); err != nil {
						return err
					}
				}
			} else if now.Sub(see.since) >= p.after {
				if _, err := m.db.Exec(`INSERT INTO health_alerts (system_id,system,key,about,level,text,started_at) VALUES (?,?,?,?,?,?,?)`,
					s.ID, s.Name, key, p.about, p.level, p.text, see.since.Unix()); err != nil {
					return err
				}
			}
		}
		// What isn't seen any more.
		keys := map[string]bool{}
		for key := range have {
			keys[key] = true
		}
		for id := range m.pending {
			if key, ok := strings.CutPrefix(id, s.ID+"|"); ok {
				keys[key] = true
			}
		}
		for key := range keys {
			if _, still := found[key]; still {
				continue
			}
			id := s.ID + "|" + key
			a, alerted := have[key]
			if !alerted {
				delete(m.pending, id)
				continue
			}
			if away(s) && key != "away" {
				continue // nothing says that it is over
			}
			see := m.pending[id]
			if see == nil {
				see = &sighting{since: now}
				m.pending[id] = see
			}
			see.missed++
			if see.missed < gone && key != "away" && a.About != plugin.AboutUPS {
				continue
			}
			delete(m.pending, id)
			if err := m.end(a.ID, now); err != nil {
				return err
			}
		}
	}
	// Alerts of systems that were removed.
	for id, have := range bySystem {
		if slices.ContainsFunc(list, func(s systems.System) bool { return s.ID == id }) {
			continue
		}
		for _, a := range have {
			if _, err := m.db.Exec(`UPDATE health_alerts SET ended_at=?,silent=1 WHERE id=?`, now.Unix(), a.ID); err != nil {
				return err
			}
		}
	}
	maps.DeleteFunc(m.pending, func(id string, _ *sighting) bool {
		sys, _, _ := strings.Cut(id, "|")
		return !slices.ContainsFunc(list, func(s systems.System) bool { return s.ID == sys })
	})
	return nil
}

func (m *Monitor) end(id int64, at time.Time) error {
	_, err := m.db.Exec(`UPDATE health_alerts SET ended_at=? WHERE id=?`, at.Unix(), id)
	return err
}

// Event reports something that happened once, such as a shutdown that failed,
// and sends it to the phone. system is its ID and name, or empty. level is
// "bad", "warn" or "ok".
func (m *Monitor) Event(system, name, level, text string) error {
	now := m.now()
	_, err := m.db.Exec(`INSERT INTO health_alerts (system_id,system,key,about,level,text,started_at,ended_at) VALUES (?,?,?,?,?,?,?,?)`,
		system, name, fmt.Sprintf("event|%d", now.UnixNano()), aboutEvent, level, text, now.Unix(), now.Unix())
	return err
}

// Open lists the alerts that still last, the worst first.
func (m *Monitor) Open() ([]Alert, error) {
	return m.alerts(`ended_at=0 ORDER BY level<>'bad', started_at DESC`)
}

// Past lists alerts that are over, newest first, before an ID or from the newest.
func (m *Monitor) Past(before int64, n int) ([]Alert, error) {
	if before <= 0 {
		before = 1 << 62
	}
	return m.alerts(`ended_at>0 AND id<? ORDER BY id DESC LIMIT ?`, before, n)
}

var ErrNoAlert = errors.New("this alert is over")

// Snooze keeps an alert off the phone for a while. Zero ends the snooze.
func (m *Monitor) Snooze(id int64, d time.Duration) (Alert, error) {
	list, err := m.alerts(`id=? AND ended_at=0`, id)
	if err != nil {
		return Alert{}, err
	}
	if len(list) == 0 {
		return Alert{}, ErrNoAlert
	}
	a := list[0]
	a.Snoozed = 0
	if d > 0 {
		a.Snoozed = m.now().Add(d).Unix()
	}
	_, err = m.db.Exec(`UPDATE health_alerts SET snoozed_until=? WHERE id=?`, a.Snoozed, id)
	return a, err
}
