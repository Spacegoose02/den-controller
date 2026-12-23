package shutdown

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/systems"
)

var (
	watchGap  = 10 * time.Second
	verifyGap = 24 * time.Hour
	freshFor  = 2 * time.Minute
)

// watch is what the UPS watch remembers between looks.
type watch struct {
	text  string
	since int64 // the first reading of this power cut
	seen  int64 // when the last reading that counted was made
	hits  int   // readings in a row that call for a shutdown
	fired bool  // this power cut has had its shutdown

	failed string // why it couldn't begin
}

// fresh reports whether a system's data is from a check that just worked. A
// system that stops answering keeps its old readings.
func fresh(s systems.System, now time.Time) bool {
	return s.Status.Data != nil && s.Status.GoodAt == s.Status.CheckedAt && now.Sub(time.Unix(s.Status.GoodAt, 0)) < freshFor
}

// reading finds the chosen UPS.
func (m *Manager) reading(a AutoSettings) (u plugin.UPS, at int64, ok bool) {
	s, err := m.sys.Get(a.System)
	if err != nil || !fresh(s, time.Now()) {
		return u, 0, false
	}
	for _, x := range s.Status.Data.UPS {
		if x.ID == a.UPS {
			return x, s.Status.GoodAt, true
		}
	}
	return u, 0, false
}

// due reports whether a reading calls for a shutdown. on is the time on battery
// in seconds.
func (a AutoSettings) due(u plugin.UPS, on int64) bool {
	switch u.State {
	case plugin.UPSLow:
		return true
	case plugin.UPSBattery:
		return a.After > 0 && on >= int64(a.After)*60 || u.Charge >= 0 && u.Charge <= float64(a.Charge) || a.Minutes > 0 && u.Runtime > 0 && u.Runtime <= int64(a.Minutes)*60
	}
	return false
}

// SetAuto turns the power cut shutdown on or off. Turning it on needs a working
// key on every server it covers.
func (m *Manager) SetAuto(ctx context.Context, a AutoSettings) error {
	v, err := m.look()
	if err != nil {
		return err
	}
	if a.Charge < 5 || a.Charge > 95 || a.Minutes < 0 || a.Minutes > 240 || a.After < 0 || a.After > 240 {
		return bad("choose a charge from 5 to 95 percent, and times of up to 240 minutes")
	}
	if a.On {
		if !v.known {
			return bad("say which server the controller runs on first")
		}
		if _, _, ok := m.reading(a); !ok {
			return bad("choose a UPS that the controller can read right now")
		}
		list := v.covered(a)
		if len(list) == 0 {
			return bad("no server is included")
		}
		for _, t := range list {
			if !t.Access.Ready {
				return bad("set up shutdown access for %s, or leave it out", t.Name)
			}
			if err := m.record(ctx, t, m.probe(ctx, t)); err != nil {
				return err
			}
		}
	}
	set := v.set
	a.Carriers = nil
	if a.On {
		// Detecting these needs answers from the servers, so do it now for good.
		set.Host = Elsewhere
		if h := v.host(); h != nil {
			set.Host = h.ID
		}
		for _, t := range v.targets {
			if t.Carrier {
				a.Carriers = append(a.Carriers, t.ID)
			}
		}
	}
	set.Auto = a
	if err := m.store(set); err != nil {
		return err
	}
	m.mu.Lock()
	m.watch = watch{}
	m.mu.Unlock()
	return nil
}

// covered lists the servers a power cut shuts down, in order.
func (v *view) covered(a AutoSettings) []Target {
	var out []Target
	for _, t := range v.targets {
		if t.Included && !t.Carrier && !slices.Contains(a.Carriers, t.ID) && (!t.Host || a.Host) {
			out = append(out, t)
		}
	}
	return out
}

// Watch looks at the UPS until the context given to New ends. It does nothing
// while the power cut shutdown is off.
func (m *Manager) Watch() {
	for _, text := range m.cut {
		m.tell("bad", text)
	}
	t := time.NewTicker(watchGap)
	defer t.Stop()
	verified := time.Now()
	for {
		select {
		case <-m.root.Done():
			return
		case <-t.C:
		}
		m.tick()
		m.unhush(time.Now())
		if time.Since(verified) > verifyGap {
			verified = time.Now()
			m.verifyAll()
		}
	}
}

// verifyAll finds keys that stopped working before they are needed.
func (m *Manager) verifyAll() {
	v, err := m.look()
	if err != nil {
		return
	}
	for _, t := range v.targets {
		if t.Access.Ready && t.State != "down" {
			if err := m.record(m.root, t, m.probe(m.root, t)); err != nil && m.root.Err() == nil {
				m.note("controller", "", "Check shutdown access", t.Name, err, "")
				if t.Access.Error == "" { // it worked the last time
					m.tell("warn", "Shutdown access doesn't work any more. "+err.Error())
				}
			}
		}
	}
}

func (m *Manager) tick() {
	set, err := m.Settings()
	if err != nil {
		return
	}
	a := set.Auto
	say := func(f string, x ...any) { m.watch.text = fmt.Sprintf(f, x...) }
	if !a.On {
		m.mu.Lock()
		m.watch = watch{}
		m.mu.Unlock()
		return
	}
	u, at, ok := m.reading(a)
	m.mu.Lock()
	w := &m.watch
	if ok && (u.State == plugin.UPSBattery || u.State == plugin.UPSLow) && w.since == 0 {
		w.since = at
	}
	due := ok && a.due(u, at-w.since)
	switch {
	case !ok:
		// No fresh reading is never a reason to shut down.
		w.hits = 0
		say("The UPS can't be read, so nothing would happen now")
	case u.State == plugin.UPSOnline:
		w.hits, w.fired, w.seen, w.since = 0, false, at, 0
		say("%s is on mains power", u.Name)
		if m.active != nil && m.active.Kind == Auto {
			m.cancel(errPower)
		}
	case !due:
		w.hits, w.seen = 0, at
		if u.State == plugin.UPSBattery {
			say("%s is on battery. The shutdown hasn't been reached yet", u.Name)
		} else {
			say("%s doesn't say whether it is on battery, so nothing would happen now", u.Name)
		}
	case w.fired:
		say("%s is on battery. The shutdown has already run", u.Name)
	case at != w.seen:
		w.hits, w.seen = w.hits+1, at
		say("%s is on battery and has reached your limit", u.Name)
	}
	// One reading can be a glitch or a self-test, so it takes two.
	due = due && !w.fired && w.hits >= 2
	busy := m.active != nil
	if due && busy {
		m.cancel(errTakeover) // the next look starts ours
	}
	if due && !busy {
		w.fired = true
	}
	m.mu.Unlock()
	if ok && u.State != plugin.UPSOnline {
		m.sys.Refresh(a.System)
	}
	if due && !busy {
		if err := m.powerCut(a, u); err != nil {
			m.mu.Lock()
			w.fired = false // try again at the next look, but record a reason once
			told := w.failed == err.Error()
			w.failed = err.Error()
			m.mu.Unlock()
			if !told {
				m.note("controller", "", "Shut down after a power cut", "", err, "")
				m.tell("bad", "The power is out, but the shutdown can't begin: "+err.Error())
			}
		}
	}
}

// powerCut shuts down the covered servers one after another. Unlike a person's
// run it goes on when one fails, because the battery doesn't wait.
func (m *Manager) powerCut(a AutoSettings, u plugin.UPS) error {
	v, err := m.look()
	if err != nil {
		return err
	}
	if !v.known {
		return errors.New("it isn't known which server the controller runs on")
	}
	r := &Run{Kind: Auto, Title: "Shut down after a power cut", Actor: "controller"}
	list := v.covered(a)
	for _, t := range list {
		r.Steps = append(r.Steps, Step{Kind: stepOff, Title: "Shut down " + t.Name, System: t.System, Target: t.ID, Last: t.Host, State: "waiting"})
	}
	hurry := func() bool {
		x, _, ok := m.reading(a)
		return ok && x.State == plugin.UPSLow
	}
	return m.begin(r, func(ctx context.Context, r *Run) error {
		m.note("controller", "", "Power cut", u.Name, nil, fmt.Sprintf("%.0f%% left", u.Charge))
		var names, failed []string
		for _, t := range list {
			names = append(names, t.Name)
		}
		m.tell("bad", "The power is out and the battery has reached your limit. Shutting down "+strings.Join(names, ", "))
		for i, t := range list {
			err := m.step(ctx, r, i, func() (string, error) {
				if !t.Access.Ready {
					return "", errors.New("it has no working shutdown access")
				}
				if !m.alive(ctx, m.address(ctx, t)) && !m.alive(ctx, m.address(ctx, t)) {
					return "It doesn't answer, so it is probably off", nil
				}
				return "", m.off(ctx, r, i, t, hurry)
			})
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			if err != nil {
				failed = append(failed, t.Name)
			}
		}
		if len(failed) > 0 {
			return errors.New("these may still be on: " + strings.Join(failed, ", "))
		}
		return nil
	})
}
