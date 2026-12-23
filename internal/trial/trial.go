// Package trial makes changes that could cut the controller off. Every change
// is tried first: the system takes it back by itself unless somebody keeps it.
package trial

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

// Manager makes changes to one sort of system, such as firewalls.
type Manager[S plugin.Tried, X plugin.Change[S]] struct {
	Systems *systems.Manager
	Of      func(kind string) (k plugin.Tries[S, X], ok bool) // how to change a kind of system
	Word    string                                            // what the owner calls such a system
	all     sync.Map                                          // *system by ID
}

// system remembers what the changes of one system were, until the controller
// restarts. Its lock keeps two changes apart.
type system struct {
	sync.Mutex
	texts map[string]string // by the ID of the change
}

// open reads the control credential, which needs an open vault. The caller
// unlocks the system.
func (m *Manager[S, X]) open(id string) (k plugin.Tries[S, X], c *plugin.Client, f *system, err error) {
	s, _, c, err := m.Systems.Open(id, vault.Locked)
	if err != nil {
		return k, nil, nil, err
	}
	var ok bool
	k, ok = m.Of(s.Kind)
	if !ok {
		return k, nil, nil, systems.InputError{Err: errors.New("the controller can't change this kind of system")}
	}
	x, _ := m.all.LoadOrStore(id, &system{texts: map[string]string{}})
	f = x.(*system)
	f.Lock()
	return k, c, f, nil
}

func (m *Manager[S, X]) explain(err error) error {
	if errors.Is(err, plugin.ErrAuth) {
		err = fmt.Errorf("the %s refused the control credential: replace it under Controls", m.Word)
	}
	return systems.InputError{Err: err}
}

func (m *Manager[S, X]) read(ctx context.Context, k plugin.Tries[S, X], c *plugin.Client, f *system) (S, *plugin.Trial, error) {
	var none S
	c.HTTP.CloseIdleConnections() // an open connection can outlive a rule that blocks new ones
	s, err := k.Read(ctx, c)
	if err != nil {
		return none, nil, err
	}
	t := s.Waiting()
	if t.Open != nil {
		t.Open.Text = f.texts[t.Open.ID]
	}
	if t.Last != nil {
		t.Last.Text = f.texts[t.Last.ID]
	}
	return s, t, nil
}

func (m *Manager[S, X]) fail(format string, args ...any) error {
	return systems.InputError{Err: fmt.Errorf(format, args...)}
}

// Read reads what can be changed, and whether a change is open.
func (m *Manager[S, X]) Read(ctx context.Context, id string) (none S, err error) {
	k, c, f, err := m.open(id)
	if err != nil {
		return none, err
	}
	defer f.Unlock()
	defer c.HTTP.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	s, _, err := m.read(ctx, k, c, f)
	if err != nil {
		return none, m.explain(err)
	}
	return s, nil
}

// Try makes a change that waits to be kept. It fills in x as it was tried.
func (m *Manager[S, X]) Try(ctx context.Context, id string, x X) (none S, err error) {
	k, c, f, err := m.open(id)
	if err != nil {
		return none, err
	}
	defer f.Unlock()
	defer c.HTTP.CloseIdleConnections()
	// Closing the page must not leave a change half made.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	before, _, err := m.read(ctx, k, c, f)
	if err != nil {
		return none, m.explain(err)
	}
	if err := x.Prepare(before); err != nil {
		return none, systems.InputError{Err: err}
	}
	if err := k.Try(ctx, c, x); err != nil {
		return none, m.explain(err)
	}
	after, t, err := m.read(ctx, k, c, f)
	switch {
	case err != nil:
		return none, m.fail("the %s stopped answering after this change. Wait: it puts the old settings back by itself within three minutes", m.Word)
	case t.Open == nil:
		return none, m.fail("the %s already took the change back", m.Word)
	case !x.Done(after):
		_ = k.Undo(ctx, c, t.Open.ID)
		return none, m.fail("the %[1]s accepted the change, but it doesn't show. The %[1]s takes it back", m.Word)
	}
	t.Open.Text = x.Say()
	f.texts[t.Open.ID] = t.Open.Text
	return after, nil
}

// Settle keeps the open change or takes it back, and returns what it was.
func (m *Manager[S, X]) Settle(ctx context.Context, id, change string, keep bool) (none S, text string, err error) {
	k, c, f, err := m.open(id)
	if err != nil {
		return none, "", err
	}
	defer f.Unlock()
	defer c.HTTP.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 75*time.Second)
	defer cancel()
	text = f.texts[change]
	if keep {
		if err := k.Keep(ctx, c, change); err != nil {
			return none, text, m.explain(err)
		}
		s, _, err := m.read(ctx, k, c, f)
		if err != nil {
			return none, text, m.fail("the change stays, but the controller couldn't look again: %w", err)
		}
		return s, text, nil
	}
	if err := k.Undo(ctx, c, change); err != nil {
		return none, text, m.explain(err)
	}
	// The system may be away for a moment while it loads the old settings.
	for {
		select {
		case <-ctx.Done():
			return none, text, m.fail("the %s is still taking the change back: look again in a minute", m.Word)
		case <-time.After(undoLook):
		}
		look, cancel := context.WithTimeout(ctx, 10*time.Second)
		s, t, err := m.read(look, k, c, f)
		cancel()
		if err != nil || t.Open != nil {
			continue
		}
		if t.Last == nil || t.Last.ID != change || t.Last.Result != "undone" {
			return none, text, m.fail("the %s couldn't put the old settings back: check them on the %[1]s itself", m.Word)
		}
		return s, text, nil
	}
}

// undoLook is how long to wait between looks while a change is taken back.
const undoLook = time.Second
