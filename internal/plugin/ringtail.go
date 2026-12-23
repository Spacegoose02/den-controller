package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

func init() { Register(Ringtail) }

// Ringtail runs game servers. It is reached through its API for Stream Decks
// and scripts, with a personal access token.
var Ringtail = Kind{
	ID: "ringtail", Name: "Ringtail", Example: "http://192.168.1.30:8420",
	Setup: []string{
		"In Ringtail, make a separate account for this controller, with Operate access to the game servers it should see.",
		"Sign in as that account and open Settings → API tokens.",
		"Create a token and choose Read-only.",
		"Copy the token: Ringtail shows it once.",
	},
	Fields: []Field{{Name: "token", Label: "API token", Help: "Starts with rt_", Secret: true}},
	Control: &Control{
		Setup: []string{
			"In Ringtail, sign in as the controller's own account and open Settings → API tokens.",
			"Create a second token that can control servers. Limit it to the servers you want to start and stop from here.",
			"Such a token can also send console commands and make backups, because Ringtail has nothing narrower. The controller doesn't use that.",
			"Copy the token: Ringtail shows it once.",
		},
		Fields: []Field{{Name: "token", Label: "API token", Help: "Starts with rt_", Secret: true}},
		Check:  ringtailCheck,
		Act:    ringtailAct,
	},
	ReadOnly: ringtailReadOnly,
	Fetch:    ringtailFetch,
	Logs:     ringtailLogs,
	Updates: func(context.Context, *Client, bool) (*Updates, error) {
		u := &Updates{}
		u.note("Ringtail doesn't tell API tokens about updates, for itself or for its games. Look in Ringtail.")
		return u, nil
	},
}

type ringtailServer struct {
	ID, Name, Game, Status, Machine string
	Players                         *int
	PlayerNames                     []string `json:"player_names"`
	StartedAt                       *int64   `json:"started_at"`
	CanControl                      bool     `json:"can_control"`
}

func ringtail(ctx context.Context, c *Client, method, path string, out any) error {
	tok, err := c.Secret("token")
	if err != nil {
		return err
	}
	b, err := c.Do(ctx, method, "/api/v1"+path, http.Header{"Authorization": {"Bearer " + tok}}, nil)
	var no *StatusError
	if errors.As(err, &no) {
		var e struct{ Error string }
		if json.Unmarshal(no.Body, &e) == nil && e.Error != "" {
			return fmt.Errorf("Ringtail said: %s", short(e.Error))
		}
	}
	if err != nil {
		return err
	}
	if json.Unmarshal(b, out) != nil {
		return errors.New("this doesn't look like a Ringtail server, or its version has no API tokens")
	}
	return nil
}

func ringtailScope(ctx context.Context, c *Client) (string, error) {
	var me struct{ Scope string }
	err := ringtail(ctx, c, "GET", "/me", &me)
	return me.Scope, err
}

func ringtailReadOnly(ctx context.Context, c *Client) error {
	switch scope, err := ringtailScope(ctx, c); {
	case err != nil:
		return err
	case scope == "read":
		return nil
	case scope == "control":
		return fmt.Errorf("%w: it can control game servers. Make a read-only one", ErrTooPowerful)
	}
	return ErrUnverified
}

func ringtailCheck(ctx context.Context, c *Client) error {
	scope, err := ringtailScope(ctx, c)
	if err != nil {
		return err
	}
	if scope != "control" {
		return fmt.Errorf("%w: it is a read-only token. Make one that can control servers", ErrReadOnly)
	}
	var list []ringtailServer
	if err := ringtail(ctx, c, "GET", "/servers", &list); err != nil {
		return err
	}
	if !slices.ContainsFunc(list, func(s ringtailServer) bool { return s.CanControl }) {
		return fmt.Errorf("%w: give its Ringtail account Operate access to a game server", ErrReadOnly)
	}
	return nil
}

func ringtailFetch(ctx context.Context, c *Client) (*Snapshot, error) {
	var list []ringtailServer
	if err := ringtail(ctx, c, "GET", "/servers", &list); err != nil {
		return nil, err
	}
	s := &Snapshot{}
	const here = "Ringtail"
	many := slices.ContainsFunc(list, func(x ringtailServer) bool { return x.Machine != "" })
	node := func(name string, online bool) {
		at := slices.IndexFunc(s.Nodes, func(n Node) bool { return n.Name == name })
		if at < 0 {
			at = len(s.Nodes)
			s.Nodes = append(s.Nodes, Node{Name: name, Online: online, CPU: -1, Memory: -1})
			if !online {
				s.Bad("Ringtail can't reach the machine %s", name)
			}
		}
	}
	if many {
		node(here, true)
	}
	players := 0
	for _, x := range list {
		g := Guest{ID: x.ID, Name: x.Name, Kind: "game", State: "stopped", Detail: x.Game}
		if many {
			if g.Node = x.Machine; g.Node == "" {
				g.Node = here
			}
			node(g.Node, x.Status != "unreachable")
		}
		more := ""
		switch x.Status {
		case "running":
			g.State, g.Actions = "running", can(x.Name, Stop, Restart)
			if x.Players != nil && *x.Players > 0 {
				players += *x.Players
				more = fmt.Sprintf("%d playing", *x.Players)
				if len(x.PlayerNames) > 0 && len(x.PlayerNames) <= 6 {
					more += ": " + short(strings.Join(x.PlayerNames, ", "))
				}
			}
		case "starting":
			g.State, g.Actions, more = "running", can(x.Name, Stop, Restart), "starting"
		case "stopping":
			g.State, more = "running", "stopping"
		case "stopped":
			g.Actions = can(x.Name, Start)
		case "crashed":
			g.State, g.Actions, more = "problem", can(x.Name, Start), "crashed"
			s.Report(AboutGuest, "bad", "%s crashed", x.Name)
		case "not_installed":
			more = "not installed yet"
		case "installing":
			more = "installing"
		case "busy":
			more = "busy with a one-time task"
		case "unreachable":
			g.State, more = "problem", "its machine can't be reached"
		default:
			g.State, more = "problem", "unknown state "+short(x.Status)
		}
		if more != "" {
			g.Detail = strings.TrimPrefix(g.Detail+", "+more, ", ")
		}
		s.Guests = append(s.Guests, g)
	}
	s.Summary = s.count("game", "game servers")
	switch {
	case players == 1:
		s.Summary += ", 1 player online"
	case players > 1:
		s.Summary += fmt.Sprintf(", %d players online", players)
	}
	return s, nil
}

var (
	ringtailID   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	ringtailWait = 2 * time.Second
)

// ringtailAct asks Ringtail for the action and follows it to its end, because
// Ringtail answers at once and then saves the world before it stops a server.
func ringtailAct(ctx context.Context, c *Client, id, action string) error {
	if !ringtailID.MatchString(id) || !slices.Contains([]string{Start, Stop, Restart}, action) {
		return errors.New("unknown game server or action")
	}
	look := func() (x ringtailServer, err error) {
		err = ringtail(ctx, c, "GET", "/servers/"+id, &x)
		return x, err
	}
	before, err := look()
	if err == nil {
		err = ringtail(ctx, c, "POST", "/servers/"+id+"/"+action, new(any))
	}
	if errors.Is(err, ErrAuth) {
		return errors.New("Ringtail refused the control token: it may have expired, or its account may have lost Operate access")
	}
	if err != nil || action == Start {
		return err
	}
	began := func(x ringtailServer) int64 {
		if x.StartedAt == nil {
			return 0
		}
		return *x.StartedAt
	}
	for {
		select {
		case <-ctx.Done():
			return errors.New("Ringtail accepted this, but the game server is still busy with it")
		case <-time.After(ringtailWait):
		}
		x, err := look()
		if err != nil {
			continue // a short hiccup doesn't change what Ringtail is doing
		}
		up := x.Status == "running" || x.Status == "starting"
		switch {
		case action == Stop && (x.Status == "stopped" || x.Status == "crashed"):
			return nil
		case action == Restart && up && began(x) != began(before):
			return nil
		case action == Restart && x.Status == "crashed":
			return errors.New("the game server crashed while it was starting again")
		}
	}
}
