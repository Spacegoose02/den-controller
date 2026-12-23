// Package dns changes the names and blocking of DNS servers, and takes changes
// back.
package dns

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

// View is what the page of a DNS server shows.
type View struct {
	*plugin.DNSState
	Changes []Done `json:"changes"` // newest first
}

// Done is a change made from here that can still be taken back.
type Done struct {
	ID   int64  `json:"id"`
	At   int64  `json:"at"`
	Text string `json:"text"`
	back plugin.DNSChange
}

// changes keeps the changes of one server until the controller restarts. Its
// lock also keeps two changes from getting in each other's way.
type changes struct {
	sync.Mutex
	url  string
	next int64
	done []Done
}

const keepChanges = 10

// Servers manages the DNS servers among the connected systems.
type Servers struct {
	Systems *systems.Manager
	logs    sync.Map // *changes by system
}

// open reads the control credential, which needs an open vault. The caller
// unlocks the changes.
func (m *Servers) open(id string) (plugin.DNS, *plugin.Client, *changes, error) {
	s, _, c, err := m.Systems.Open(id, vault.Locked)
	if err != nil {
		return plugin.DNS{}, nil, nil, err
	}
	d, ok := plugin.DNSOf(s.Kind)
	if !ok {
		return d, nil, nil, systems.InputError{Err: errors.New("this isn't a DNS server")}
	}
	l, _ := m.logs.LoadOrStore(id, &changes{})
	log := l.(*changes)
	log.Lock()
	if log.url != s.URL { // another server, so the old changes don't belong to it
		log.url, log.done = s.URL, nil
	}
	return d, c, log, nil
}

func explain(err error) error {
	if errors.Is(err, plugin.ErrAuth) {
		err = errors.New("the system refused the control credential: replace it under Controls")
	}
	return systems.InputError{Err: err}
}

func (l *changes) view(s *plugin.DNSState) *View {
	for _, p := range []*[]string{&s.Can, &s.Zones, &s.Blocked, &s.Allowed, &s.Notes} {
		if *p == nil {
			*p = []string{}
		}
	}
	if s.Names == nil {
		s.Names = []plugin.DNSName{}
	}
	v := &View{DNSState: s, Changes: slices.Clone(l.done)}
	slices.Reverse(v.Changes)
	if v.Changes == nil {
		v.Changes = []Done{}
	}
	return v
}

// Read reads a DNS server's names and blocking.
func (m *Servers) Read(ctx context.Context, id string) (*View, error) {
	d, c, log, err := m.open(id)
	if err != nil {
		return nil, err
	}
	defer log.Unlock()
	defer c.HTTP.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	s, err := d.Read(ctx, c)
	if err != nil {
		return nil, explain(err)
	}
	return log.view(s), nil
}

// Change makes one change, or takes back the change with the number undo.
// own is the name the controller is opened with, which no change may touch. The
// returned change is what was tried.
func (m *Servers) Change(ctx context.Context, id string, x plugin.DNSChange, undo int64, own string) (*View, plugin.DNSChange, error) {
	d, c, log, err := m.open(id)
	if err != nil {
		return nil, x, err
	}
	defer log.Unlock()
	defer c.HTTP.CloseIdleConnections()
	if undo > 0 {
		at := slices.IndexFunc(log.done, func(x Done) bool { return x.ID == undo })
		if at < 0 {
			return nil, x, systems.InputError{Err: errors.New("this change can't be undone any more")}
		}
		x = log.done[at].back
	}
	// Closing the page must not leave a change half made.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	before, err := d.Read(ctx, c)
	if err != nil {
		return nil, x, explain(err)
	}
	if err := x.Prepare(before, own); err != nil {
		return nil, x, systems.InputError{Err: err}
	}
	failed := d.Do(ctx, c, x)
	after, err := d.Read(ctx, c)
	if err != nil {
		if failed != nil {
			err = failed
		}
		return nil, x, systems.InputError{Err: fmt.Errorf("the change was sent, but the controller couldn't see whether it worked: %w", err)}
	}
	// What the server now shows counts, even after an answer that got lost.
	switch {
	case x.Do == plugin.DNSFlush && failed == nil, x.Do != plugin.DNSFlush && x.Done(after):
	case failed != nil:
		return nil, x, explain(failed)
	default:
		return nil, x, systems.InputError{Err: errors.New("the server accepted the change, but it doesn't show")}
	}
	if undo > 0 {
		log.done = slices.DeleteFunc(log.done, func(x Done) bool { return x.ID == undo })
	} else if back, ok := x.Undo(); ok {
		log.next++
		log.done = append(log.done, Done{ID: log.next, At: time.Now().Unix(), Text: x.Say(), back: back})
		log.done = log.done[max(0, len(log.done)-keepChanges):]
	}
	return log.view(after), x, nil
}
