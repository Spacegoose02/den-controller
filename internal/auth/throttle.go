package auth

import (
	"net/netip"
	"sync"
	"time"
)

const (
	freeTries = 5
	firstWait = 30 * time.Second
	maxWait   = 15 * time.Minute
)

// throttle slows repeated failures from one address. Other addresses are not
// affected, so nobody can lock the owner out.
type throttle struct {
	mu  sync.Mutex
	m   map[string]*miss
	now func() time.Time
}

type miss struct {
	n     int
	until time.Time
	last  time.Time
}

func newThrottle() *throttle { return &throttle{m: map[string]*miss{}, now: time.Now} }

// bucket groups an IPv6 /64, since one device can use any address in it.
func bucket(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap().WithZone("")
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.String()
}

// begin counts an attempt as a miss before it is checked, so parallel guesses
// can't slip through together. It returns how long to wait, or 0 to go ahead.
func (t *throttle) begin(ip string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	now, k := t.now(), bucket(ip)
	for key, x := range t.m {
		if now.Sub(x.last) > time.Hour {
			delete(t.m, key)
		}
	}
	x := t.m[k]
	if x == nil {
		x = &miss{}
		t.m[k] = x
	}
	if now.Before(x.until) {
		return x.until.Sub(now)
	}
	x.n++
	x.last = now
	if x.n >= freeTries {
		x.until = now.Add(min(firstWait<<min(x.n-freeTries, 10), maxWait))
	}
	return 0
}

func (t *throttle) clear(ip string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.m, bucket(ip))
}
