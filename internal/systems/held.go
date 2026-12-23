package systems

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

// Held is a system's control credential, read once so that a long shutdown
// can go on after the vault locks again.
type Held struct {
	m *Manager
	k plugin.Kind
	s System
	c *plugin.Client
}

var arrayFor = 10 * time.Minute // the longest an array may take to start or stop

// Hold reads the control credential of a system. The vault has to be open.
func (m *Manager) Hold(id string) (*Held, error) {
	s, k, c, err := m.Open(id, vault.Locked)
	if err != nil {
		return nil, err
	}
	return &Held{m, k, s, c}, nil
}

// Name is the system's name.
func (h *Held) Name() string { return h.s.Name }

// client is a new one each time, because actions change its time limit.
func (h *Held) client(limit time.Duration) *plugin.Client {
	c := &plugin.Client{Base: h.c.Base, Secret: h.c.Secret, HTTP: plugin.NewHTTP(h.s.pin)}
	c.HTTP.Timeout = limit
	return c
}

// Go runs f in the background. Wait also waits for it, so that it can record
// how it ended before the database closes. It returns false during shutdown.
func (m *Manager) Go(f func()) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.root.Err() != nil {
		return false
	}
	m.wait.Add(1)
	go func() { defer m.wait.Done(); f() }()
	return true
}

// Fresh checks a system again. ok is false when it didn't answer.
func (m *Manager) Fresh(id string) (s System, ok bool) {
	_, ok = m.fresh(id)
	s, err := m.Get(id)
	return s, ok && err == nil
}

// Check proves that the credential still works and still can't do too much.
func (h *Held) Check(ctx context.Context) error {
	c := h.client(plugin.Timeout)
	defer c.HTTP.CloseIdleConnections()
	return h.k.Control.Check(ctx, c)
}

// CheckArray returns plugin.ErrNoArray when the credential can't stop the array.
func (h *Held) CheckArray(ctx context.Context) error {
	if h.k.Control.Array == nil {
		return plugin.ErrNoArray
	}
	c := h.client(plugin.Timeout)
	defer c.HTTP.CloseIdleConnections()
	return h.k.Control.Array.Check(ctx, c)
}

// Act runs an action on a guest and waits until the guest's state shows it.
// When ctx ends first, the action itself goes on.
func (h *Held) Act(ctx context.Context, guest, action string) error {
	s, g, err := h.m.Can(h.s.ID, guest, action)
	if err != nil {
		return err
	}
	if s.URL != h.s.URL || s.pin != h.s.pin {
		return errors.New("the system was changed in the meantime")
	}
	done := make(chan error, 1)
	if err := h.m.launch(h.k, s, h.client(plugin.Timeout), g, action, func(err error) { done <- err }); err != nil {
		return err
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Array starts or stops the array and waits until the system reports it.
func (h *Held) Array(ctx context.Context, action string) error {
	want := map[string]string{plugin.Start: "started", plugin.Stop: "stopped"}[action]
	if h.k.Control.Array == nil || want == "" {
		return plugin.ErrNoArray
	}
	if s, err := h.m.Get(h.s.ID); err != nil || s.URL != h.s.URL || s.pin != h.s.pin {
		return errors.New("the system was changed in the meantime")
	}
	ctx, cancel := context.WithTimeout(ctx, arrayFor)
	defer cancel()
	c := h.client(2 * time.Minute)
	defer c.HTTP.CloseIdleConnections()
	err := h.k.Control.Array.Act(ctx, c, action)
	if err != nil && !errors.Is(err, plugin.ErrUnsure) {
		return err
	}
	seen := false
	for {
		st, ok := h.m.fresh(h.s.ID)
		if ok && st.Data.Array != nil {
			if seen = true; st.Data.Array.State == want {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return ctx.Err()
			}
			if !seen {
				return errors.New("the array was asked, but the system stopped answering, so the result isn't known")
			}
			return fmt.Errorf("the array still isn't %s. Something on the server may still be using it", want)
		case <-time.After(settleGap):
		}
	}
}
