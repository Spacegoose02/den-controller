package systems

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
)

// AutoControl turns on controls with a login that is used once and never
// stored: the plugin makes a limited credential with it. did says what it set up.
func (m *Manager) AutoControl(ctx context.Context, id string, login map[string]string) (did string, err error) {
	s, err := m.Get(id)
	if err != nil {
		return "", err
	}
	k, _ := kind(s.Kind)
	if k.Control == nil || k.Control.Auto == nil {
		return "", InputError{errors.New("this type of system has to be set up by hand")}
	}
	// Ask for the vault first, or the new credential would have nowhere to go.
	if err := m.vault.Ready(); err != nil {
		return "", err
	}
	in := map[string]string{}
	for _, f := range k.Control.Auto.Fields {
		v := login[f.Name]
		if !f.Secret { // a password may begin or end with a space
			v = strings.TrimSpace(v)
		}
		if v == "" && !f.Optional || len(v) > 4096 {
			return "", InputError{fmt.Errorf("fill in: %s", f.Label)}
		}
		in[f.Name] = v
	}
	c := client(s.URL, s.pin, in)
	defer c.HTTP.CloseIdleConnections()
	// Closing the page must not leave this half done.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 40*time.Second)
	defer cancel()
	secrets, did, err := k.Control.Auto.Do(ctx, c)
	if errors.Is(err, plugin.ErrAuth) {
		err = errors.New("the system refused this login")
	}
	if err != nil {
		return "", InputError{err}
	}
	return did, m.SetControl(ctx, id, secrets)
}
