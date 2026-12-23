package api

import (
	"log"
	"net/http"

	"github.com/Spacegoose02/den-controller/internal/patch"
	"github.com/Spacegoose02/den-controller/internal/shutdown"
)

// This file comes after shutdown.go in the alphabet, which is the order in
// which features are set up. It needs that one's list of servers.
func init() {
	feature(func(s *Server, h route) {
		if s.shutdown == nil {
			log.Print("patch: no server updates, because the shutdown feature isn't there")
			return
		}
		m := patch.New(s.Ctx, s.DB, s.Vault, s.Systems, s.Audit, s.shutdown, shutdown.SSH{})
		if s.Health != nil {
			m.Alerts = s.Health
		}
		s.shutdown.Busy = m.Busy
		go m.Watch()
		patchRoutes(s, h, m)
	})
}

func patchRoutes(s *Server, h route, m *patch.Manager) {
	h("GET /api/patch", member, func(http.ResponseWriter, *http.Request) (any, error) { return m.State() })
	h("POST /api/patch/runs", confirmed, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in patch.Order
		if err := read(r, &in); err != nil {
			return nil, err
		}
		return nil, m.Start(in, session(r).User.Name, s.clientIP(r))
	})
	h("POST /api/patch/stop", member, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		err := m.Stop()
		s.note(r, "", "Stop the updates", "", err, "")
		return nil, err
	})
	h("PUT /api/patch/schedule/{group}", confirmed, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			patch.Timing
			Zone string
		}
		if err := read(r, &in); err != nil {
			return nil, err
		}
		g := r.PathValue("group")
		err := m.SetTiming(g, in.Zone, in.Timing)
		word := "off"
		if in.On {
			word = "at " + in.Time
			if in.Restart {
				word += ", may restart servers"
			}
		}
		s.note(r, "", "Change update schedule", g, err, word)
		return nil, err
	})
	h("PUT /api/patch/access/{id}", confirmed, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ Address string }
		if err := read(r, &in); err != nil {
			return nil, err
		}
		name, err := m.Prepare(r.Context(), r.PathValue("id"), in.Address)
		s.note(r, "", "Make update key", name, err, in.Address)
		return nil, err
	})
	h("POST /api/patch/access/{id}/check", confirmed, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		name, err := m.Verify(r.Context(), r.PathValue("id"))
		s.note(r, "", "Check update access", name, err, "")
		return nil, err
	})
	h("DELETE /api/patch/access/{id}", confirmed, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		name, err := m.Forget(r.PathValue("id"))
		s.note(r, "", "Remove update key", name, err, "")
		return nil, err
	})
}
