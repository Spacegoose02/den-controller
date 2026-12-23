package shutdown

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// phone is a stand-in for the alerts.
type phone struct {
	mu    sync.Mutex
	told  []string
	mutes map[string]int64
}

func (p *phone) Event(_, _, level, text string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.told = append(p.told, level+": "+text)
	return nil
}

func (p *phone) Mute(id string, d time.Duration) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.mutes, id)
	if d > 0 {
		p.mutes[id] = time.Now().Add(d).Unix()
	}
	return nil
}

func (p *phone) Mutes() (map[string]int64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]int64{}
	for k, v := range p.mutes {
		out[k] = v
	}
	return out, nil
}

// heard waits for the run's news and returns all of it.
func (p *phone) heard(t *testing.T, want ...string) {
	t.Helper()
	var got []string
	for range 200 {
		p.mu.Lock()
		got = slices.Clone(p.told)
		p.mu.Unlock()
		if len(got) >= len(want) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(got) != len(want) {
		t.Fatalf("told %q\nwant %q", got, want)
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			t.Errorf("told %q\nwant %q", got[i], want[i])
		}
	}
	p.mu.Lock()
	p.told = nil
	p.mu.Unlock()
}

func (p *phone) muted(id string) bool { all, _ := p.Mutes(); return all[id] > 0 }

func withPhone(t *testing.T) (*rig, *phone) {
	r, p := newRig(t), &phone{mutes: map[string]int64{}}
	r.m.Alerts = p
	return r, p
}

func TestQuietArray(t *testing.T) {
	r, p := withPhone(t)
	id := r.ids["Tower"]
	mine := time.Now().Add(time.Hour).Unix() // the owner had muted it for an hour
	p.mutes[id] = mine
	r.do(Array, "Tower")
	p.heard(t, "ok: Stop the array on Tower: done")
	if p.mutes[id] <= mine || p.muted(r.ids["Lab"]) {
		t.Errorf("mutes %v", p.mutes)
	}
	// It stays quiet while the array is stopped, also after a restart.
	r.m = r.restart()
	r.m.Alerts = p
	time.Sleep(1100 * time.Millisecond)
	r.sys.Fresh(id)
	r.m.unhush(time.Now())
	if h := r.m.quiet[id]; h == nil || !h.back.IsZero() || p.mutes[id] <= mine {
		t.Error("alerts about the stopped array")
	}
	r.do(Back, "Tower")
	p.heard(t, "ok: Start again what was stopped: done")
	time.Sleep(1100 * time.Millisecond)
	r.sys.Fresh(id)
	r.m.unhush(time.Now())
	if p.mutes[id] <= mine {
		t.Error("alerts while it is still starting")
	}
	r.m.quiet[id].back = time.Now().Add(-backFor)
	r.m.unhush(time.Now())
	if got := p.mutes[id]; got == 0 || got > mine || len(r.m.quiet) > 0 {
		t.Errorf("the owner's own mute is lost: %v", p.mutes)
	}
}

func TestQuietFailure(t *testing.T) {
	r, p := withPhone(t)
	r.stuck["web"] = true
	r.do(Array, "Tower")
	p.heard(t, "bad: Stop the array on Tower failed. Stop 1 container on Tower: web")
	// Nothing went down, so its alerts come back. What the owner changes stays.
	id := r.ids["Tower"]
	if !p.muted(id) {
		t.Error("not muted")
	}
	p.mutes[id]++
	r.m.unhush(time.Now())
	if !p.muted(id) || len(r.m.quiet) > 0 {
		t.Error("the owner's own mute was undone")
	}
}

func TestQuietPowerCut(t *testing.T) {
	r, p := withPhone(t)
	r.access()
	if err := r.m.SetAuto(context.Background(), AutoSettings{On: true, System: r.ids["Tower"], UPS: "ups/u", Charge: 50, Host: true}); err != nil {
		t.Fatal(err)
	}
	r.set("ONBATT", 30)
	r.tickNow()
	r.tickNow()
	r.ended()
	p.heard(t, "bad: The power is out and the battery has reached your limit. Shutting down Lab, Tower, Nas",
		"warn: Nas shuts down now, and the controller goes with it")
	for n, id := range r.ids {
		if !p.muted(id) {
			t.Errorf("%s isn't muted", n)
		}
	}
}
