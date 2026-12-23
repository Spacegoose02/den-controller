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

// logs finds a system and the read-only credential for its logs.
func (m *Manager) logs(id string) (System, *plugin.Logs, map[string]string, error) {
	s, err := m.Get(id)
	if err != nil {
		return s, nil, nil, err
	}
	k, _ := kind(s.Kind)
	if k.Logs == nil {
		return s, nil, nil, errNoLogs
	}
	secrets := map[string]string{}
	for _, f := range k.Fields {
		if secrets[f.Name], err = m.vault.Get(id, vault.Always, f.Name); err != nil {
			return s, nil, nil, err
		}
	}
	return s, k.Logs, secrets, nil
}

// LogSources lists the logs of one guest, or of the system itself.
func (m *Manager) LogSources(ctx context.Context, id, guest string) (*plugin.LogSources, error) {
	s, l, secrets, err := m.logs(id)
	if err != nil {
		return nil, err
	}
	if guest != "" && (s.Status.Data == nil || !slices.ContainsFunc(s.Status.Data.Guests, func(g plugin.Guest) bool {
		return g.ID == guest && slices.Contains(l.Guests, g.Kind)
	})) {
		return nil, InputError{errors.New("this isn't on the system any more, or it has no log")}
	}
	c := client(s.URL, s.pin, secrets)
	defer c.HTTP.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, logsFor)
	defer cancel()
	out, err := l.Sources(ctx, c, guest)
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
	s, l, secrets, err := m.logs(id)
	if err != nil {
		return nil, err
	}
	c := client(s.URL, s.pin, secrets)
	defer c.HTTP.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, logsFor)
	defer cancel()
	p, err := l.Read(ctx, c, q)
	if err != nil {
		return nil, InputError{err}
	}
	k, _ := kind(s.Kind)
	var known []string
	for _, f := range k.Fields {
		if f.Secret {
			known = append(known, secrets[f.Name])
		}
	}
	p.Clean(q, known)
	return p, nil
}
