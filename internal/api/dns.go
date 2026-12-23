package api

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/Spacegoose02/den-controller/internal/dns"
	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

// Every DNS route needs an open vault, because even looking uses the control
// credential: AdGuard Home has no other.
func init() {
	feature(func(s *Server, h route) {
		d := &dnsAPI{s, &dns.Servers{Systems: s.Systems}}
		h("GET /api/systems/{id}/dns", member, d.look)
		h("POST /api/systems/{id}/dns", member, d.change)
		h("POST /api/systems/{id}/dns/undo", member, d.undo)
	})
}

type dnsAPI struct {
	*Server
	servers *dns.Servers
}

func (s *dnsAPI) look(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.servers.Read(r.Context(), r.PathValue("id"))
}

func (s *dnsAPI) change(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in plugin.DNSChange
	if err := read(r, &in); err != nil {
		return nil, err
	}
	return s.try(r, in, 0)
}

func (s *dnsAPI) undo(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ ID int64 }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	if in.ID <= 0 {
		return nil, fail(422, "input", "choose a change to undo")
	}
	return s.try(r, plugin.DNSChange{}, in.ID)
}

func (s *dnsAPI) try(r *http.Request, x plugin.DNSChange, undo int64) (*dns.View, error) {
	sys, err := s.Systems.Get(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	own := ""
	if u, err := url.Parse(s.Origin); err == nil {
		own = strings.ToLower(u.Hostname())
	}
	out, x, err := s.servers.Change(r.Context(), sys.ID, x, undo, own)
	if errors.Is(err, vault.ErrLocked) || errors.Is(err, vault.ErrNoPassphrase) {
		return nil, err // a question for the owner, not an attempt that failed
	}
	action, detail := "Change DNS", x.Say()
	if undo > 0 {
		action = "Undo DNS change"
	}
	target := sys.Name
	if err != nil && detail != "" {
		target += ": " + detail // the detail of a failure is its reason
	}
	s.note(r, "", action, target, err, detail)
	return out, err
}
