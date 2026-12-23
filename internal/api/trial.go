package api

import (
	"errors"
	"net/http"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/trial"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

// trials adds the routes that change one sort of system, where the system takes
// each change back unless somebody keeps it. path is what follows the system in
// the address, and empty makes a change to read a request into.
//
// Every route needs an open vault, because the helper on the system answers
// only the control credential. Settling a change needs no fresh sign-in: the
// time for it is short, and it only ends what was approved.
func trials[S plugin.Tried, X plugin.Change[S]](s *Server, h route, path string, m *trial.Manager[S, X], empty func() X) {
	at := "/api/systems/{id}/" + path
	h("GET "+at, member, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return m.Read(r.Context(), r.PathValue("id"))
	})
	h("POST "+at, confirmed, func(w http.ResponseWriter, r *http.Request) (any, error) {
		x := empty()
		if err := read(r, x); err != nil {
			return nil, err
		}
		sys, err := s.Systems.Get(r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		// The answer that keeps the change should come over a new connection, which
		// proves more than one that was open before.
		w.Header().Set("Connection", "close")
		out, err := m.Try(r.Context(), sys.ID, x)
		if question(err) {
			return nil, err
		}
		target, detail := sys.Name, x.Say()
		if err != nil && detail != "" {
			target += ": " + detail // the detail of a failure is its reason
		}
		s.note(r, "", "Try "+path+" change", target, err, detail)
		return out, err
	})
	settle := func(keep bool) handler {
		action := "Undo " + path + " change"
		if keep {
			action = "Keep " + path + " change"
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
			out, text, err := m.Settle(r.Context(), sys.ID, in.ID, keep)
			if question(err) {
				return nil, err
			}
			s.note(r, "", action, sys.Name, err, text)
			return out, err
		}
	}
	h("POST "+at+"/keep", member, settle(true))
	h("POST "+at+"/undo", member, settle(false))
}

// question reports whether an error only asks the owner to open the vault.
func question(err error) bool {
	return errors.Is(err, vault.ErrLocked) || errors.Is(err, vault.ErrNoPassphrase)
}
