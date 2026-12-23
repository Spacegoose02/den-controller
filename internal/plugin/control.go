package plugin

import (
	"context"
	"errors"
	"strings"
)

// The only things a control credential is ever used for.
const (
	Start   = "start"
	Stop    = "stop" // for a VM, a clean shutdown
	Restart = "restart"
	// For printers. Start and Stop resume and pause one.
	Cancel   = "cancel"   // a print job
	Identify = "identify" // blink or beep
)

// Control describes how a kind of system starts and stops its guests. It uses
// a second credential, apart from the read-only one, that is kept in the
// vault's locked group.
type Control struct {
	// Can says what it is for, unless that is to start, stop and restart.
	Can    string   `json:"can,omitempty"`
	Setup  []string `json:"setup"`
	Fields []Field  `json:"fields"`
	// Check accepts only a credential that can do little more than Act needs.
	Check func(context.Context, *Client) error `json:"-"`
	// Act runs an action on the guest with this ID and waits for the result.
	Act func(ctx context.Context, c *Client, id, action string) error `json:"-"`
}

var (
	ErrTooMuch  = errors.New("this credential can do more than start and stop things")
	ErrReadOnly = errors.New("this credential can't start or stop anything")
)

// self is the name the install steps give the controller's own container.
const self = "den-controller"

// can lists the actions to offer for a guest. The controller never offers to
// stop itself, because then nothing could start it again from here.
func can(name string, actions ...string) []string {
	if strings.EqualFold(name, self) {
		return nil
	}
	return actions
}

// short cuts a system's own error text to something that fits on the page.
func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "…"
	}
	return s
}
