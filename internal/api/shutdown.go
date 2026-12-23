package api

import (
	"log"
	"net/http"

	"github.com/Spacegoose02/den-controller/internal/shutdown"
)

func init() {
	feature(func(s *Server, h route) {
		m, err := shutdown.New(s.Ctx, s.DB, s.Vault, s.Systems, s.Audit, shutdown.SSH{})
		if err != nil {
			log.Printf("shutdown: %v", err)
		}
		if s.Health != nil { // set by the health feature, whose file comes first
			m.Alerts = s.Health
		} else {
			log.Print("shutdown: no alerts, because the health feature isn't there")
		}
		s.shutdown = m
		go m.Watch()
		shutdownRoutes(s, h, m)
	})
}

func shutdownRoutes(s *Server, h route, m *shutdown.Manager) {
	h("GET /api/shutdown", member, func(http.ResponseWriter, *http.Request) (any, error) { return m.State() })
	// Plan only looks. It says what a run would stop, and what stands in its way.
	h("POST /api/shutdown/plan", member, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ Kind, Target string }
		if err := read(r, &in); err != nil {
			return nil, err
		}
		return m.Plan(in.Kind, in.Target)
	})
	h("POST /api/shutdown/runs", confirmed, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ Kind, Target, Hash string }
		if err := read(r, &in); err != nil {
			return nil, err
		}
		return nil, m.Start(in.Kind, in.Target, in.Hash, session(r).User.Name, s.clientIP(r))
	})
	h("POST /api/shutdown/stop", member, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		err := m.Stop()
		s.note(r, "", "Stop the shutdown", "", err, "")
		return nil, err
	})
	h("PUT /api/shutdown/settings", confirmed, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in shutdown.Change
		if err := read(r, &in); err != nil {
			return nil, err
		}
		err := m.Save(in)
		s.note(r, "", "Change shutdown order", "", err, "")
		return nil, err
	})
	h("PUT /api/shutdown/auto", confirmed, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in shutdown.AutoSettings
		if err := read(r, &in); err != nil {
			return nil, err
		}
		word := "Turn off power cut shutdown"
		if in.On {
			word = "Turn on power cut shutdown"
		}
		err := m.SetAuto(r.Context(), in)
		s.note(r, "", word, "", err, "")
		return nil, err
	})
	type access struct{ Target, Address string }
	h("PUT /api/shutdown/access", confirmed, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in access
		if err := read(r, &in); err != nil {
			return nil, err
		}
		t, err := m.Prepare(r.Context(), in.Target, in.Address)
		s.note(r, "", "Make shutdown key", t.Name, err, t.Access.Address)
		return t, err
	})
	h("POST /api/shutdown/access/check", confirmed, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in access
		if err := read(r, &in); err != nil {
			return nil, err
		}
		t, err := m.Verify(r.Context(), in.Target)
		s.note(r, "", "Check shutdown access", t.Name, err, "")
		return nil, err
	})
	h("DELETE /api/shutdown/access", confirmed, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in access
		if err := read(r, &in); err != nil {
			return nil, err
		}
		t, err := m.Forget(in.Target)
		s.note(r, "", "Remove shutdown key", t.Name, err, "")
		return nil, err
	})
}
