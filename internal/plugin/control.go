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
)

// Control describes how a kind of system starts and stops its guests. It uses
// a second credential, apart from the read-only one, that is kept in the
// vault's locked group.
type Control struct {
	// Does says what it is for, when that isn't to start, stop and restart.
	Does   string   `json:"does,omitempty"`
	Setup  []string `json:"setup"`
	Fields []Field  `json:"fields"`
	// Check accepts only a credential that can do little more than Act needs.
	Check func(context.Context, *Client) error `json:"-"`
	// Act runs an action on the guest with this ID and waits for the result. It
	// is nil for a system without guests.
	Act func(ctx context.Context, c *Client, id, action string) error `json:"-"`
	// Array is nil when the system has no array that can be stopped by itself.
	Array *ArrayControl `json:"-"`
}

// ArrayControl starts and stops a storage array.
type ArrayControl struct {
	// Check returns ErrNoArray when the control credential can't do it.
	Check func(context.Context, *Client) error
	// Act asks for Start or Stop. It returns ErrUnsure when no answer came, so
	// that the caller looks at the array instead of assuming that it failed.
	Act func(ctx context.Context, c *Client, action string) error
}

var (
	ErrTooMuch  = errors.New("this credential can do more than the controller needs")
	ErrReadOnly = errors.New("this credential can't change anything")
	ErrNoArray  = errors.New("the control credential may not stop the array")
	ErrUnsure   = errors.New("the system didn't answer")
)

// Self is the name the install steps give the controller's own container.
const Self = "den-controller"

// can lists the actions to offer for a guest. The controller never offers to
// stop itself, because then nothing could start it again from here.
func can(name string, actions ...string) []string {
	if strings.EqualFold(name, Self) {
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
