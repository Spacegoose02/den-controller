package api

import (
	"errors"
	"net/http"

	"github.com/Spacegoose02/den-controller/internal/vault"
)

func init() {
	feature(func(s *Server, h route) { h("POST /api/systems/{id}/control/auto", confirmed, s.autoControl) })
}

func (s *Server) autoControl(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Login map[string]string }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	sys, err := s.Systems.Get(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	did, err := s.Systems.AutoControl(r.Context(), sys.ID, in.Login)
	if errors.Is(err, vault.ErrLocked) || errors.Is(err, vault.ErrNoPassphrase) {
		return nil, err // a question for the owner, not an attempt that failed
	}
	s.note(r, "", "Turn on controls", sys.Name, err, "with a one-time administrator login, "+did)
	return nil, err
}
