package systems

import (
	"context"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

const (
	updatesEvery = time.Hour
	updatesFor   = 5 * time.Minute // asking many image registries takes a while
)

// Updates is the result of the latest look for updates on one system.
type Updates struct {
	ID       string          `json:"id"` // the system's
	Name     string          `json:"name"`
	KindName string          `json:"kindName"`
	URL      string          `json:"url"`
	Busy     bool            `json:"busy"`
	Error    string          `json:"error,omitempty"`
	GoodAt   int64           `json:"goodAt,omitempty"` // when Items was read
	Items    []plugin.Update `json:"items"`
	Notes    []string        `json:"notes"`
	Control  bool            `json:"control"` // whether there is a credential to install them with
	Jobs     []Job           `json:"jobs,omitempty"`
	// InstallNote says what happens when an update goes wrong.
	InstallNote string `json:"installNote,omitempty"`
}

func (m *Manager) watchUpdates(ctx context.Context, s System, r *running) {
	k, ok := kind(s.Kind)
	if !ok || k.Updates == nil {
		return
	}
	c := &plugin.Client{Base: s.URL, HTTP: plugin.NewHTTP(s.pin), Secret: func(n string) (string, error) { return m.vault.Get(s.ID, vault.Always, n) }}
	c.HTTP.Timeout = updatesFor
	defer c.HTTP.CloseIdleConnections()
	t := time.NewTicker(updatesEvery)
	defer t.Stop()
	for now := false; ; {
		m.mu.Lock()
		r.updates.Busy = true
		m.mu.Unlock()
		tctx, cancel := context.WithTimeout(ctx, updatesFor)
		u, err := k.Updates(tctx, c, now)
		cancel()
		if ctx.Err() != nil {
			return
		}
		m.mu.Lock()
		if err != nil {
			// Keep what is known: the page says how old it is.
			r.updates.Busy, r.updates.Error = false, err.Error()
		} else {
			r.updates = Updates{GoodAt: time.Now().Unix(), Items: u.Items, Notes: u.Notes}
		}
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			now = false
		case <-r.pokeUpdates:
			now = true
		}
	}
}

// AllUpdates lists every system's updates.
func (m *Manager) AllUpdates() ([]Updates, error) {
	list, err := m.load("")
	if err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Updates{}
	for _, s := range list {
		var u Updates
		if r := m.live[s.ID]; r != nil {
			u = r.updates
		}
		u.ID, u.Name, u.KindName, u.URL = s.ID, s.Name, s.KindName, s.URL
		k, _ := kind(s.Kind)
		items := make([]plugin.Update, len(u.Items))
		for i, x := range u.Items {
			x.Can = k.Control.CanInstall(x)
			items[i] = x
		}
		u.Items, u.Control, u.Jobs = items, s.Control, m.jobsOf(s.ID)
		if k.Control != nil {
			u.InstallNote = k.Control.InstallNote
		}
		if u.Notes == nil {
			u.Notes = []string{}
		}
		out = append(out, u)
	}
	return out, nil
}

// CheckUpdates makes every system look for updates now.
func (m *Manager) CheckUpdates() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.live {
		r.askUpdates()
	}
}

// askUpdates makes a system look for updates soon. The caller holds m.mu.
func (r *running) askUpdates() {
	select {
	case r.pokeUpdates <- struct{}{}:
		r.updates.Busy = true
	default:
	}
}

// count is the number of updates found on a system, or -1 while that is
// unknown. The caller holds m.mu.
func (m *Manager) count(id string) int {
	r := m.live[id]
	if r == nil || r.updates.GoodAt == 0 {
		return -1
	}
	return len(r.updates.Items)
}
