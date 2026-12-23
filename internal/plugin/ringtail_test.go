package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRingtail(t *testing.T) {
	ringtailWait = time.Millisecond
	scope, list := "read", `[
		{"id":"a1","name":"Survival","game":"Minecraft","status":"running","players":2,"player_names":["alex","sam"],"started_at":1,"can_control":true},
		{"id":"a2","name":"Creative","game":"Minecraft","status":"stopped","players":0,"player_names":[]},
		{"id":"a3","name":"Vikings","game":"Valheim","status":"crashed","players":0},
		{"id":"a4","name":"New","game":"Rust","status":"not_installed"}]`
	after := []string{}
	var sent []string
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		p, ok := strings.CutPrefix(r.URL.Path, "/api/v1")
		switch {
		case !ok || r.Header.Get("Authorization") != "Bearer secret":
			w.WriteHeader(401)
		case p == "/me":
			fmt.Fprintf(w, `{"username":"den","role":"user","token":"x","scope":%q}`, scope)
		case p == "/servers":
			_, _ = io.WriteString(w, list)
		case r.Method == "POST":
			sent = append(sent, p)
			if strings.HasPrefix(p, "/servers/busy/") {
				w.WriteHeader(409)
				_, _ = io.WriteString(w, `{"error":"can't restart while installing"}`)
				return
			}
			w.WriteHeader(202)
			_, _ = io.WriteString(w, `{"ok":true}`)
		default: // one server: each look sees the next state
			x := `"running","started_at":1`
			if len(sent) > 0 && len(after) > 0 {
				x, after = after[0], after[1:]
			}
			_, _ = io.WriteString(w, `{"id":"a1","status":`+x+`}`)
		}
	})
	ctx := context.Background()
	s, err := Ringtail.Fetch(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if s.Summary != "1 of 4 game servers running, 1 with a problem, 2 players online" || !has(s, "bad", "Vikings crashed") || len(s.Nodes) != 0 {
		t.Errorf("%+v", s)
	}
	if g := s.Guests[0]; g.Detail != "Minecraft, 2 playing: alex, sam" || !slices.Equal(g.Actions, []string{Stop, Restart}) || s.Guests[3].Actions != nil {
		t.Errorf("%+v", s.Guests)
	}

	for sc, want := range map[string]error{"read": nil, "control": ErrTooPowerful, "": ErrUnverified} {
		if scope = sc; !errors.Is(Ringtail.ReadOnly(ctx, c), want) {
			t.Errorf("scope %q", sc)
		}
	}
	scope = "read"
	if !errors.Is(Ringtail.Control.Check(ctx, c), ErrReadOnly) {
		t.Error("a read-only token can control")
	}
	scope = "control"
	if err := Ringtail.Control.Check(ctx, c); err != nil {
		t.Error(err)
	}

	act := func(id, a string) error { return Ringtail.Control.Act(ctx, c, id, a) }
	after = []string{`"running","started_at":1`, `"stopping"`, `"stopped"`}
	if err := act("a1", Stop); err != nil || len(after) != 0 {
		t.Errorf("stop: %v, %v left", err, after)
	}
	sent = nil
	after = []string{`"stopping","started_at":1`, `"stopped"`, `"starting","started_at":9`}
	if err := act("a1", Restart); err != nil || len(after) != 0 {
		t.Errorf("restart: %v, %v left", err, after)
	}
	if err := act("busy", Restart); err == nil || !strings.Contains(err.Error(), "while installing") {
		t.Errorf("busy: %v", err)
	}
	n := len(sent)
	if act("../me", Stop) == nil || act("a1", "command") == nil || act("a1", "toggle") == nil || len(sent) != n {
		t.Error("an odd server or action was accepted")
	}

	// Servers on other machines, one of which is off.
	scope, list = "read", `[{"id":"a","name":"Here","status":"stopped"},{"id":"b","name":"There","status":"unreachable","machine":"attic","players":null},{"id":"c","name":"There 2","status":"unreachable","machine":"attic"}]`
	s, err = Ringtail.Fetch(ctx, c)
	if err != nil || len(s.Nodes) != 2 || s.Nodes[1].Online || len(s.Issues) != 1 || s.Guests[0].Node != "Ringtail" || s.Guests[1].State != "problem" {
		t.Errorf("machines: %v %+v", err, s)
	}
}
