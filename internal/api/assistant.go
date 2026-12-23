package api

import (
	"errors"
	"net/http"

	"github.com/Spacegoose02/den-controller/internal/assistant"
	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

func init() { feature((*Server).assistantRoutes) }

func (s *Server) assistantRoutes(h route) {
	h("GET /api/assistant", member, func(http.ResponseWriter, *http.Request) (any, error) {
		return map[string]any{"model": s.AI.Config(), "apps": s.AI.Tokens()}, nil
	})
	h("PUT /api/assistant/model", confirmed, s.setModel)
	h("DELETE /api/assistant/model", confirmed, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		err := s.AI.Off()
		s.note(r, "", "Turn off the chat", "", err, "")
		return nil, err
	})
	h("POST /api/assistant/models", confirmed, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in assistant.Input
		if err := read(r, &in); err != nil {
			return nil, err
		}
		return s.AI.Models(r.Context(), in)
	})

	h("GET /api/assistant/chat", member, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		v := s.AI.Chat(session(r).ID)
		return map[string]any{"items": v.Items, "busy": v.Busy, "suggestions": s.AI.Suggestions()}, nil
	})
	h("POST /api/assistant/chat", member, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ Text string }
		if err := read(r, &in); err != nil {
			return nil, err
		}
		return nil, s.AI.Say(session(r).ID, in.Text)
	})
	h("POST /api/assistant/chat/stop", member, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		s.AI.Stop(session(r).ID)
		return nil, nil
	})
	h("DELETE /api/assistant/chat", member, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		s.AI.Forget(session(r).ID)
		return nil, nil
	})

	// Approving takes the same path as the buttons on a system's page.
	h("POST /api/assistant/suggestions/{id}/approve", member, s.approve)
	h("POST /api/assistant/suggestions/{id}/dismiss", member, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		_, err := s.AI.Answer(r.PathValue("id"), false)
		return nil, err
	})

	h("POST /api/assistant/apps", confirmed, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Name    string
			Suggest bool
		}
		if err := read(r, &in); err != nil {
			return nil, err
		}
		t, secret, err := s.AI.NewToken(in.Name, in.Suggest)
		if err != nil {
			return nil, err
		}
		detail := "may look"
		if t.Suggest {
			detail = "may look and suggest actions"
		}
		s.note(r, "", "Connect AI app", t.Name, nil, detail)
		return map[string]any{"app": t, "token": secret}, nil
	})
	// Taking access away is always easy.
	h("DELETE /api/assistant/apps/{id}", member, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		t, err := s.AI.DropToken(r.PathValue("id"))
		if !errors.Is(err, systems.ErrNotFound) {
			s.note(r, "", "Disconnect AI app", t.Name, err, "")
		}
		return nil, err
	})
}

func (s *Server) setModel(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in assistant.Input
	if err := read(r, &in); err != nil {
		return nil, err
	}
	if err := s.AI.SetConfig(r.Context(), in); err != nil {
		return nil, err
	}
	c := s.AI.Config()
	s.note(r, "", "Choose the chat's model", c.Model, nil, c.URL)
	return c, nil
}

func (s *Server) approve(_ http.ResponseWriter, r *http.Request) (any, error) {
	x, err := s.AI.Answer(r.PathValue("id"), true)
	if err != nil {
		return nil, err
	}
	if err = s.start(r, x.SystemID, x.Guest, x.Action, "suggested by "+x.By); err != nil {
		s.AI.Reopen(x.ID) // such as when the vault is locked
	}
	return nil, err
}

var actionWords = map[string]string{plugin.Start: "Start", plugin.Stop: "Stop", plugin.Restart: "Restart", plugin.Install: "Update",
	plugin.Cancel: "Cancel", plugin.Identify: "Identify"}

// start runs an action in the background and records its result.
func (s *Server) start(r *http.Request, system, guest, action, detail string) error {
	word := actionWords[action]
	if word == "" {
		return fail(422, "input", "unknown action")
	}
	var target string
	named := make(chan struct{})
	sys, g, err := s.Systems.Act(system, guest, action, func(err error) {
		<-named
		if err != nil && detail != "" {
			err = errors.New(detail + ": " + err.Error())
		}
		s.note(r, "", word, target, err, detail)
	})
	target = g.Name + " on " + sys.Name
	if err != nil && g.Name != "" && !errors.Is(err, vault.ErrLocked) && !errors.Is(err, vault.ErrNoPassphrase) {
		s.note(r, "", word, target, err, "")
	}
	close(named)
	return err
}
