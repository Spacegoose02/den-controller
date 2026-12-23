package assistant

import (
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/systems"
)

// Suggestion is an action an AI would like to run. The names come from the
// system itself; only Reason is the AI's own text.
type Suggestion struct {
	ID       string `json:"id"`
	System   string `json:"system"` // its name
	SystemID string `json:"systemId"`
	Guest    string `json:"guest"`
	Item     string `json:"item"` // the guest's name
	Kind     string `json:"kind"`
	Action   string `json:"action"`
	Reason   string `json:"reason"`
	By       string `json:"by"`
	At       int64  `json:"at"`
	State    string `json:"state"` // waiting, approved, dismissed or expired
}

const (
	suggestFor = 30 * time.Minute // an old suggestion may no longer make sense
	keepOld    = 12 * time.Hour
	maxWaiting = 10
)

var words = map[string]string{plugin.Start: "Start", plugin.Stop: "Stop", plugin.Restart: "Restart"}

var ErrGone = systems.InputError{Err: errors.New("this suggestion was already answered, or it is too old")}

// line makes a text from outside safe to show in one place.
func line(s string, n int) string {
	s = strings.Join(strings.Fields(strings.ToValidUTF8(s, "")), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n]) + "…"
	}
	return s
}

func (a *Assistant) suggest(by Caller, system, guest, action, reason string) (Suggestion, error) {
	if !by.Suggest {
		return Suggestion{}, errors.New("this connection may only look")
	}
	if words[action] == "" {
		return Suggestion{}, errors.New("the action has to be start, stop or restart")
	}
	s, g, err := a.Systems.Can(system, guest, action)
	if err != nil {
		return Suggestion{}, err
	}
	n := Suggestion{ID: rand.Text(), System: s.Name, SystemID: s.ID, Guest: g.ID, Item: g.Name, Kind: g.Kind, Action: action,
		Reason: line(reason, 400), By: by.Name, At: a.now().Unix(), State: "waiting"}
	if strings.EqualFold(g.Name, "den-controller") {
		return Suggestion{}, errors.New("the controller can't start or stop itself")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.expire()
	waiting := 0
	for _, x := range a.suggestions {
		if x.State != "waiting" {
			continue
		}
		if waiting++; x.SystemID == n.SystemID && x.Guest == n.Guest {
			return Suggestion{}, errors.New("a suggestion for this item is already waiting for the owner")
		}
	}
	if waiting >= maxWaiting {
		return Suggestion{}, errors.New("too many suggestions are waiting for the owner already")
	}
	a.suggestions = append(a.suggestions, &n)
	if by.made != nil {
		by.made(n)
	}
	return n, nil
}

// expire ages suggestions. The caller holds a.mu.
func (a *Assistant) expire() {
	now := a.now()
	for _, x := range a.suggestions {
		if x.State == "waiting" && now.Sub(time.Unix(x.At, 0)) > suggestFor {
			x.State = "expired"
		}
	}
	a.suggestions = slices.DeleteFunc(a.suggestions, func(x *Suggestion) bool { return now.Sub(time.Unix(x.At, 0)) > keepOld })
}

// Suggestions lists the recent ones, newest first.
func (a *Assistant) Suggestions() []Suggestion {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.expire()
	out := []Suggestion{}
	for _, x := range slices.Backward(a.suggestions) {
		out = append(out, *x)
	}
	return out
}

// Answer settles a waiting suggestion, so that it can be used only once.
func (a *Assistant) Answer(id string, approve bool) (Suggestion, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.expire()
	for _, x := range a.suggestions {
		if x.ID != id || x.State != "waiting" {
			continue
		}
		if approve {
			// The ID may by now belong to something else than what the owner saw.
			s, g, err := a.Systems.Can(x.SystemID, x.Guest, x.Action)
			if err != nil {
				return *x, err
			}
			if g.Name != x.Item || s.Name != x.System {
				return *x, systems.InputError{Err: errors.New("this isn't what it was when the suggestion was made")}
			}
		}
		x.State = map[bool]string{true: "approved", false: "dismissed"}[approve]
		return *x, nil
	}
	return Suggestion{}, ErrGone
}

// Reopen puts back a suggestion that was approved but couldn't be started, for
// example because the vault is locked.
func (a *Assistant) Reopen(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, x := range a.suggestions {
		if x.ID == id && x.State == "approved" {
			x.State = "waiting"
		}
	}
}
