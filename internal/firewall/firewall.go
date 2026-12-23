// Package firewall changes the address lists of firewalls. Every change is
// tried first: the firewall takes it back by itself unless somebody keeps it.
package firewall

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

// Firewalls manages the firewalls among the connected systems.
type Firewalls struct {
	Systems *systems.Manager
	all     sync.Map // *firewall by system
}

// firewall remembers what the changes of one firewall were, until the
// controller restarts. Its lock keeps two changes apart.
type firewall struct {
	sync.Mutex
	texts map[string]string // by the ID of the change
}

// ErrCutOff means that a change was sent, and that the firewall didn't answer
// since. It takes the change back by itself.
var ErrCutOff = errors.New("the firewall stopped answering after this change. Wait: it puts the old settings back by itself within two minutes")

// open reads the control credential, which needs an open vault. The caller
// unlocks the firewall.
func (m *Firewalls) open(id string) (plugin.Firewall, *plugin.Client, *firewall, error) {
	s, _, c, err := m.Systems.Open(id, vault.Locked)
	if err != nil {
		return plugin.Firewall{}, nil, nil, err
	}
	k, ok := plugin.FirewallOf(s.Kind)
	if !ok {
		return k, nil, nil, systems.InputError{Err: errors.New("the controller can't change this kind of system")}
	}
	x, _ := m.all.LoadOrStore(id, &firewall{texts: map[string]string{}})
	f := x.(*firewall)
	f.Lock()
	return k, c, f, nil
}

func explain(err error) error {
	if errors.Is(err, plugin.ErrAuth) {
		err = errors.New("the firewall refused the control credential: replace it under Controls")
	}
	return systems.InputError{Err: err}
}

func (f *firewall) read(ctx context.Context, k plugin.Firewall, c *plugin.Client) (*plugin.FirewallState, error) {
	c.HTTP.CloseIdleConnections() // an open connection can outlive a rule that blocks new ones
	s, err := k.Read(ctx, c)
	if err != nil {
		return nil, err
	}
	if s.Open != nil {
		s.Open.Text = f.texts[s.Open.ID]
	}
	if s.Last != nil {
		s.Last.Text = f.texts[s.Last.ID]
	}
	return s, nil
}

// Read reads a firewall's lists and whether a change is open.
func (m *Firewalls) Read(ctx context.Context, id string) (*plugin.FirewallState, error) {
	k, c, f, err := m.open(id)
	if err != nil {
		return nil, err
	}
	defer f.Unlock()
	defer c.HTTP.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	s, err := f.read(ctx, k, c)
	if err != nil {
		return nil, explain(err)
	}
	return s, nil
}

// Try makes a change that waits to be kept. The returned change is what was
// tried.
func (m *Firewalls) Try(ctx context.Context, id string, x plugin.FirewallChange) (*plugin.FirewallState, plugin.FirewallChange, error) {
	k, c, f, err := m.open(id)
	if err != nil {
		return nil, x, err
	}
	defer f.Unlock()
	defer c.HTTP.CloseIdleConnections()
	// Closing the page must not leave a change half made.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	before, err := f.read(ctx, k, c)
	if err != nil {
		return nil, x, explain(err)
	}
	if err := x.Prepare(before); err != nil {
		return nil, x, systems.InputError{Err: err}
	}
	if err := k.Try(ctx, c, x); err != nil {
		return nil, x, explain(err)
	}
	after, err := f.read(ctx, k, c)
	switch {
	case err != nil:
		return nil, x, systems.InputError{Err: ErrCutOff}
	case after.Open == nil:
		return nil, x, systems.InputError{Err: errors.New("the firewall already took the change back")}
	case !x.Done(after):
		_ = k.Undo(ctx, c, after.Open.ID)
		return nil, x, systems.InputError{Err: errors.New("the firewall accepted the change, but it doesn't show. The firewall takes it back")}
	}
	f.texts[after.Open.ID] = x.Say()
	after.Open.Text = x.Say()
	return after, x, nil
}

// Settle keeps the open change or takes it back, and returns what it was.
func (m *Firewalls) Settle(ctx context.Context, id, change string, keep bool) (*plugin.FirewallState, string, error) {
	k, c, f, err := m.open(id)
	if err != nil {
		return nil, "", err
	}
	defer f.Unlock()
	defer c.HTTP.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 75*time.Second)
	defer cancel()
	text := f.texts[change]
	if keep {
		if err := k.Keep(ctx, c, change); err != nil {
			return nil, text, explain(err)
		}
		s, err := f.read(ctx, k, c)
		if err != nil {
			return nil, text, systems.InputError{Err: fmt.Errorf("the change stays, but the controller couldn't look again: %w", err)}
		}
		return s, text, nil
	}
	if err := k.Undo(ctx, c, change); err != nil {
		return nil, text, explain(err)
	}
	// The firewall may be away for a moment while it loads the old settings.
	for {
		select {
		case <-ctx.Done():
			return nil, text, systems.InputError{Err: errors.New("the firewall is still taking the change back: look again in a minute")}
		case <-time.After(undoLook):
		}
		look, cancel := context.WithTimeout(ctx, 10*time.Second)
		s, err := f.read(look, k, c)
		cancel()
		if err != nil || s.Open != nil {
			continue
		}
		if s.Last == nil || s.Last.ID != change || s.Last.Result != "undone" {
			return nil, text, systems.InputError{Err: errors.New("the firewall couldn't put the old settings back: check its lists in OPNsense")}
		}
		return s, text, nil
	}
}

// undoLook is how long to wait between looks while a change is taken back.
var undoLook = time.Second
