package api

import (
	"errors"
	"net/http"

	"github.com/Spacegoose02/den-controller/internal/firewall"
	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

// Every route needs an open vault, because the undo helper on the firewall
// answers only the control credential. Settling a change needs no fresh
// sign-in: the time for it is short, and it only ends what was approved.
func init() {
	feature(func(s *Server, h route) {
		f := &firewallAPI{s, &firewall.Firewalls{Systems: s.Systems}}
		h("GET /api/systems/{id}/firewall", member, f.look)
		h("POST /api/systems/{id}/firewall", confirmed, f.try)
		h("POST /api/systems/{id}/firewall/keep", member, f.settle(true))
		h("POST /api/systems/{id}/firewall/undo", member, f.settle(false))
	})
}

type firewallAPI struct {
	*Server
	firewalls *firewall.Firewalls
}

func (s *firewallAPI) look(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.firewalls.Read(r.Context(), r.PathValue("id"))
}

// question reports whether an error only asks the owner to open the vault.
func question(err error) bool {
	return errors.Is(err, vault.ErrLocked) || errors.Is(err, vault.ErrNoPassphrase)
}

func (s *firewallAPI) try(w http.ResponseWriter, r *http.Request) (any, error) {
	var in plugin.FirewallChange
	if err := read(r, &in); err != nil {
		return nil, err
	}
	sys, err := s.Systems.Get(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	// The answer that keeps the change should come over a new connection, which
	// proves more than one that was open before.
	w.Header().Set("Connection", "close")
	out, x, err := s.firewalls.Try(r.Context(), sys.ID, in)
	if question(err) {
		return nil, err
	}
	target, detail := sys.Name, x.Say()
	if err != nil && x.To.Name != "" {
		target += ": " + detail // the detail of a failure is its reason
	}
	s.note(r, "", "Try firewall change", target, err, detail)
	return out, err
}

func (s *firewallAPI) settle(keep bool) handler {
	action := "Undo firewall change"
	if keep {
		action = "Keep firewall change"
	}
	return func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ ID string }
		if err := read(r, &in); err != nil {
			return nil, err
		}
		sys, err := s.Systems.Get(r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		out, text, err := s.firewalls.Settle(r.Context(), sys.ID, in.ID, keep)
		if question(err) {
			return nil, err
		}
		s.note(r, "", action, sys.Name, err, text)
		return out, err
	}
}
