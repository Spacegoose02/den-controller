package systems

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

const logsFor = 45 * time.Second

var errNoLogs = InputError{errors.New("the controller can't read logs from this type of system")}

// openLogs returns a system and a client that can read its logs.
func (m *Manager) openLogs(id string) (System, plugin.Kind, *plugin.Client, error) {
	s, k, c, err := m.Open(id, vault.Always)
	if err == nil && k.Logs == nil {
		err = errNoLogs
	}
	return s, k, c, err
}

// LogSources lists the logs of one guest, or of the system itself.
func (m *Manager) LogSources(ctx context.Context, id, guest string) (*plugin.LogSources, error) {
	s, k, c, err := m.openLogs(id)
	if err != nil {
		return nil, err
	}
	if guest != "" && (s.Status.Data == nil || !slices.ContainsFunc(s.Status.Data.Guests, func(g plugin.Guest) bool {
		return g.ID == guest && slices.Contains(k.Logs.Guests, g.Kind)
	})) {
		return nil, InputError{errors.New("this isn't on the system any more, or it has no log")}
	}
	defer c.HTTP.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, logsFor)
	defer cancel()
	out, err := k.Logs.Sources(ctx, c, guest)
	if err != nil {
		return nil, InputError{err}
	}
	if out.Items == nil {
		out.Items = []plugin.LogSource{}
	}
	if out.Notes == nil {
		out.Notes = []string{}
	}
	return out, nil
}

// ReadLog returns the newest lines of a log, with secrets hidden.
func (m *Manager) ReadLog(ctx context.Context, id string, q plugin.LogQuery) (*plugin.LogPage, error) {
	_, k, c, err := m.openLogs(id)
	if err != nil {
		return nil, err
	}
	defer c.HTTP.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, logsFor)
	defer cancel()
	p, err := k.Logs.Read(ctx, c, q)
	if err != nil {
		return nil, InputError{err}
	}
	var known []string
	for _, f := range k.Fields {
		if f.Secret {
			v, err := c.Secret(f.Name)
			if err != nil {
				return nil, err
			}
			known = append(known, v)
		}
	}
	p.Clean(q, known)
	return p, nil
}
