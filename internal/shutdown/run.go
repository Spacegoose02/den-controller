package shutdown

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/sshx"
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

// Run is a shutdown that is going on or has ended.
type Run struct {
	ID     int64  `json:"id"`
	Kind   string `json:"kind"`
	Target string `json:"target,omitempty"`
	Title  string `json:"title"`
	Actor  string `json:"actor"`
	Began  int64  `json:"began"`
	Ended  int64  `json:"ended,omitempty"`
	// State is running, done, failed, stopped, or handed when the controller's
	// own server was told to go down.
	State   string   `json:"state"`
	Message string   `json:"message,omitempty"`
	Steps   []Step   `json:"steps"`
	Stopped []Ref    `json:"stopped,omitempty"`
	Arrays  []string `json:"arrays,omitempty"` // systems whose array it stopped
	ip      string
}

func (r *Run) clone() Run {
	c := *r
	c.Steps = slices.Clone(r.Steps)
	for i := range c.Steps {
		c.Steps[i].Guests = slices.Clone(c.Steps[i].Guests)
	}
	c.Stopped, c.Arrays = slices.Clone(r.Stopped), slices.Clone(r.Arrays)
	return c
}

const (
	offMiss  = 4 // this many missed answers in a row mean that it is off
	guestFor = 8 * time.Minute
	startFor = 3 * time.Minute // for guests to be listed after an array starts
	atOnce   = 4               // containers stopped together
)

var (
	errStopped  = errors.New("you stopped it")
	errTakeover = errors.New("a power cut took over")
	errPower    = errors.New("the power is back")
	ErrChanged  = errors.New("something changed since you looked. Read the steps again")
	ErrBusy     = errors.New("a shutdown is already running")
)

func (m *Manager) save(r *Run) {
	raw, err := json.Marshal(r)
	if err == nil {
		if r.ID == 0 {
			res, e := m.db.Exec(`INSERT INTO shutdown_runs (data) VALUES (?)`, raw)
			if err = e; e == nil {
				r.ID, err = res.LastInsertId()
			}
		} else {
			_, err = m.db.Exec(`UPDATE shutdown_runs SET data=? WHERE id=?`, raw, r.ID)
		}
	}
	if err != nil {
		log.Printf("shutdown: could not store the run: %v", err)
	}
}

func (m *Manager) runs(n int) ([]Run, error) {
	rows, err := m.db.Query(`SELECT id,data FROM shutdown_runs ORDER BY id DESC LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		var r Run
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		r.ID = id
		out = append(out, r)
	}
	return out, rows.Err()
}

// lastStop is the newest run that stopped something it can start again.
func (m *Manager) lastStop() (*Run, error) {
	list, err := m.runs(20)
	for i := range list {
		if r := &list[i]; r.State != "running" && len(r.Stopped)+len(r.Arrays) > 0 {
			return r, nil
		}
	}
	return nil, err
}

// recover closes runs that were going on when the controller stopped.
func (m *Manager) recover() error {
	list, err := m.runs(20)
	if err != nil {
		return err
	}
	for _, r := range list {
		switch r.State {
		case "running":
			r.State, r.Message = "failed", "The controller stopped during this run. Check what is still on"
			m.cut = append(m.cut, r.Title+" didn't finish. "+r.Message)
		case "handed":
			r.State, r.Message = "done", r.Message+". The controller has started again since"
		default:
			continue
		}
		for i := range r.Steps {
			switch s := &r.Steps[i]; s.State {
			case "running":
				s.State, s.Detail = "failed", "The controller stopped before it saw the result"
			case "waiting":
				s.State = "skipped"
			case "handed":
				s.State = "done"
			}
		}
		if r.Ended == 0 {
			r.Ended = time.Now().Unix()
		}
		m.save(&r)
	}
	return nil
}

// Start begins a run that a person asked for. hash is the one of the plan they saw.
func (m *Manager) Start(kind, target, hash, actor, ip string) error {
	p, err := m.Plan(kind, target)
	if err != nil {
		return err
	}
	if len(p.Blockers) > 0 {
		return bad("%s", p.Blockers[0])
	}
	if m.Busy != nil {
		if why := m.Busy(); why != "" {
			return bad("%s", why)
		}
	}
	if p.Hash != hash {
		return systems.InputError{Err: ErrChanged}
	}
	held := map[string]*systems.Held{}
	for _, id := range p.controls {
		if held[id], err = m.sys.Hold(id); err != nil {
			return err
		}
	}
	return m.begin(&Run{Kind: kind, Target: target, Title: p.Title, Actor: actor, Steps: p.Steps, ip: ip}, func(ctx context.Context, r *Run) error {
		return m.follow(ctx, r, held)
	})
}

// begin runs f in the background and records how it ended.
func (m *Manager) begin(r *Run, f func(context.Context, *Run) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active != nil {
		return systems.InputError{Err: ErrBusy}
	}
	if m.root.Err() != nil {
		return bad("the controller is stopping")
	}
	r.Began, r.State = time.Now().Unix(), "running"
	m.save(r)
	if r.ID == 0 {
		return errors.New("the run could not be stored")
	}
	ctx, cancel := context.WithCancelCause(m.root)
	m.active, m.cancel = r, cancel
	m.note(r.Actor, r.ip, "Begin: "+r.Title, "", nil, fmt.Sprintf("%d steps", len(r.Steps)))
	// systems.Wait covers this, so the end is stored before the database closes.
	if !m.sys.Go(func() {
		defer cancel(nil)
		m.end(ctx, r, m.quietly(ctx, r, f))
	}) {
		m.active, m.cancel = nil, nil // the next start marks the stored run as cut off
		return bad("the controller is stopping")
	}
	return nil
}

func (m *Manager) end(ctx context.Context, r *Run, err error) {
	m.mu.Lock()
	r.Ended = time.Now().Unix()
	cause := context.Cause(ctx)
	handed := slices.ContainsFunc(r.Steps, func(s Step) bool { return s.State == "handed" })
	switch {
	case handed:
		r.State, err = "handed", nil
	case err == nil:
		r.State = "done"
	case errors.Is(cause, errPower):
		r.State, r.Message, err = "stopped", "The power came back, so the rest stays on", nil
	case errors.Is(cause, errStopped):
		r.State, r.Message = "stopped", "You stopped it. Anything already asked to stop still does"
	case errors.Is(cause, errTakeover):
		r.State, r.Message = "stopped", "A power cut shutdown took over"
	case m.root.Err() != nil:
		r.State, r.Message, err = "failed", "The controller stopped during this run. Check what is still on", errors.New("the controller stopped during this run")
	default:
		r.State, r.Message = "failed", err.Error()
	}
	for i := range r.Steps {
		if r.Steps[i].State == "waiting" {
			r.Steps[i].State = "skipped"
		}
	}
	m.save(r)
	done := *r
	m.active, m.cancel = nil, nil
	m.mu.Unlock()
	if errors.Is(cause, errStopped) && err != nil {
		err = errStopped
	}
	m.note(done.Actor, done.ip, "End: "+done.Title, "", err, done.Message)
	m.report(done, cause)
}

// Stop ends the run before its next step.
func (m *Manager) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel == nil {
		return bad("nothing is running")
	}
	m.cancel(errStopped)
	return nil
}

// change edits the run while others may be reading it.
func (m *Manager) change(r *Run, f func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f()
	m.save(r)
}

// step runs f as step i. skip is a reason why there was nothing to do.
func (m *Manager) step(ctx context.Context, r *Run, i int, f func() (skip string, err error)) error {
	s := &r.Steps[i]
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	m.change(r, func() { s.State, s.Began = "running", time.Now().Unix() })
	skip, err := f()
	m.change(r, func() {
		s.Ended = time.Now().Unix()
		switch {
		case s.State == "handed":
		case err != nil:
			s.State, s.Detail = "failed", err.Error()
		case skip != "":
			s.State, s.Detail = "skipped", skip
		default:
			s.State = "done"
		}
	})
	if err != nil && ctx.Err() == nil {
		if i < len(r.Steps)-1 && r.Kind != Auto {
			return fmt.Errorf("%s: %w. The steps after it didn't run", s.Title, err)
		}
		return fmt.Errorf("%s: %w", s.Title, err)
	}
	return err
}

// follow does a person's run, step by step, and halts at the first problem.
func (m *Manager) follow(ctx context.Context, r *Run, held map[string]*systems.Held) error {
	noArray := map[string]bool{}
	for i := range r.Steps {
		s := r.Steps[i] // a copy: only change writes to the run
		err := m.step(ctx, r, i, func() (string, error) {
			switch s.Kind {
			case stepCheck:
				return "", m.check(ctx, r, held, noArray)
			case stepStop:
				return "", m.guests(ctx, r, i, held[s.System], plugin.Stop)
			case stepStart:
				return "", m.guests(ctx, r, i, held[s.System], plugin.Start)
			case stepArrayStop:
				if noArray[s.System] {
					return "The control credential may not stop the array, so the server does it as it shuts down", nil
				}
				return "", m.array(ctx, r, i, held[s.System], plugin.Stop)
			case stepArrayStart:
				return "", m.array(ctx, r, i, held[s.System], plugin.Start)
			case stepOff:
				t, err := m.target(s.Target)
				if err != nil {
					return "", err
				}
				return "", m.off(ctx, r, i, t, nil)
			}
			return "", errors.New("unknown step")
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// check tries everything the run needs before anything stops.
func (m *Manager) check(ctx context.Context, r *Run, held map[string]*systems.Held, noArray map[string]bool) error {
	for id, h := range held {
		s, ok := m.sys.Fresh(id)
		if !ok {
			return fmt.Errorf("%s doesn't answer", s.Name)
		}
		cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		err := h.Check(cctx)
		cancel()
		if err != nil {
			return fmt.Errorf("the control credential for %s: %w", s.Name, err)
		}
	}
	for _, s := range r.Steps {
		switch s.Kind {
		case stepArrayStop, stepArrayStart:
			err := held[s.System].CheckArray(ctx)
			if errors.Is(err, plugin.ErrNoArray) && slices.ContainsFunc(r.Steps, func(x Step) bool { return x.Kind == stepOff && x.System == s.System }) {
				noArray[s.System] = true
				continue
			}
			if errors.Is(err, plugin.ErrNoArray) {
				return fmt.Errorf("%w. Add Update for Array to the control key in Unraid", err)
			}
			if err != nil {
				return err
			}
		case stepOff:
			t, err := m.target(s.Target)
			if err != nil {
				return err
			}
			if err := m.record(ctx, t, m.probe(ctx, t)); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

// guests stops or starts the guests of a step together, waits for all of them,
// and names the ones that didn't.
func (m *Manager) guests(ctx context.Context, r *Run, i int, h *systems.Held, action string) error {
	list := slices.Clone(r.Steps[i].Guests)
	want := map[string]string{plugin.Stop: "stopped", plugin.Start: "running"}[action]
	limit := make(chan struct{}, atOnce)
	var wg sync.WaitGroup
	for n, g := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if g.Kind != "vm" { // virtual machines take minutes, so all of them at once
				select {
				case limit <- struct{}{}:
					defer func() { <-limit }()
				case <-ctx.Done():
				}
			}
			err := m.one(ctx, h, g, action, want, func() {
				// Remember it before the answer, so that it can be started again
				// even when the run ends in between.
				if action == plugin.Stop {
					m.change(r, func() { r.Stopped = append(r.Stopped, g) })
				}
			})
			if err != nil {
				m.change(r, func() { r.Steps[i].Guests[n].Error = err.Error() })
				list[n].Error = err.Error()
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	var failed []string
	for _, g := range list {
		if g.Error != "" {
			failed = append(failed, g.Name+" ("+g.Error+")")
		}
	}
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, ", "))
	}
	return nil
}

func (m *Manager) one(ctx context.Context, h *systems.Held, g Ref, action, want string, before func()) error {
	ctx, cancel := context.WithTimeout(ctx, guestFor)
	defer cancel()
	// Someone may have stopped or started it already.
	for end := time.Now().Add(startFor); ; {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s, err := m.sys.Get(g.System)
		if err != nil {
			return err
		}
		at := -1
		if s.Status.Data != nil {
			at = slices.IndexFunc(s.Status.Data.Guests, func(x plugin.Guest) bool { return x.ID == g.ID })
		}
		if at >= 0 {
			if s.Status.Data.Guests[at].State == want {
				return nil
			}
			break
		}
		if action == plugin.Stop {
			return nil // it is gone
		}
		if time.Now().After(end) {
			return errors.New("it isn't listed on the server")
		}
		select {
		case <-ctx.Done():
		case <-time.After(m.offGap):
			m.sys.Refresh(g.System)
		}
	}
	before()
	return h.Act(ctx, g.ID, action)
}

func (m *Manager) array(ctx context.Context, r *Run, i int, h *systems.Held, action string) error {
	s := r.Steps[i]
	if action == plugin.Stop {
		m.change(r, func() {
			r.Arrays = append(r.Arrays, s.System)
			if s.Last {
				r.Steps[i].State = "handed"
				r.Message = "The controller stops together with this array"
			}
		})
	}
	if s.Last && action == plugin.Stop {
		m.tell("warn", "The controller stops now, together with the array on "+h.Name()+". No alerts reach you until it is back")
	}
	err := h.Array(ctx, action)
	if s.Last && action == plugin.Stop && m.root.Err() == nil {
		// Still here, so the result is known after all.
		m.change(r, func() { r.Steps[i].State, r.Message = "running", "" })
	}
	return err
}

// off tells a server to shut itself down and waits until it stops answering.
// hurry, when not nil, ends the waiting early.
func (m *Manager) off(ctx context.Context, r *Run, i int, t Target, hurry func() bool) error {
	last := r.Steps[i].Last
	key, err := m.vault.Get(t.System, vault.Always, secretName(t.Node))
	if err != nil {
		return err
	}
	addr := m.address(ctx, t)
	if last {
		// Store this first: the controller may be gone a moment later.
		m.change(r, func() {
			r.Steps[i].State = "handed"
			r.Message = t.Name + " was told to shut down, and the controller goes with it"
		})
	}
	if last {
		m.tell("warn", t.Name+" shuts down now, and the controller goes with it. No alerts reach you until it is back")
	}
	m.note(r.Actor, r.ip, "Send shutdown command", t.Name, nil, "")
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	out, err := m.shell.Run(sctx, addr, t.hostKey, key, cmdOff)
	cancel()
	if err == nil && strings.Contains(out, ready) {
		err = errors.New("the server didn't take the command")
	}
	// It may hang up, or be too busy stopping to answer. Then see whether it goes.
	unsure := errors.Is(err, sshx.ErrDropped)
	if err != nil && !unsure {
		if last {
			m.change(r, func() { r.Steps[i].State, r.Message = "running", "" })
		}
		m.note(r.Actor, r.ip, "Send shutdown command", t.Name, err, "")
		return plugin.Explain(err)
	}
	missed := 0
	for end := time.Now().Add(m.offFor); time.Now().Before(end); {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(m.offGap):
		}
		if m.alive(ctx, addr) {
			missed = 0
		} else if missed++; missed >= offMiss && ctx.Err() == nil {
			return nil
		}
		if hurry != nil && hurry() {
			m.change(r, func() {
				r.Steps[i].Detail = "Told to shut down. The battery is nearly empty, so the controller didn't wait"
			})
			return nil
		}
	}
	if last {
		m.change(r, func() { r.Steps[i].State, r.Message = "running", "" })
	}
	err = fmt.Errorf("it was told to shut down %d minutes ago, but it still answers", int(m.offFor.Minutes()))
	m.note(r.Actor, r.ip, "Send shutdown command", t.Name, err, "")
	return err
}
