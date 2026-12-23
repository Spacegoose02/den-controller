package plugin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Spacegoose02/den-controller/internal/undo"
)

func init() {
	switchKinds[OpenWrt.ID] = Switch{Read: wrtSwitch, Try: wrtTry, Keep: wrtKeep, Undo: wrtUndo}
}

var wrtChanges = Control{
	Does: "change which VLANs its ports are in",
	Setup: []string{
		"This needs OpenWrt 22.03 or newer, on a device that shows its ports on this page.",
		"Connect to the device as root with SSH.",
		"Paste the commands below. They put a small helper on the device that takes back a change when nobody keeps it in time, and add a login called den-control that can use only that helper. The last line is its password.",
		"Enter den-control and that password here. Running the commands again makes a new password.",
	},
	Script: undo.OpenWrtCommands(),
	Fields: []Field{
		{Name: "username", Label: "User name", Help: "den-control, if you used the commands"},
		{Name: "password", Label: "Password", Help: "The one the commands printed", Secret: true},
	},
	Check: wrtControl,
}

const wrtHelper = "den-switch" // its ubus object and the name of its access group

var wrtHelps = []string{"state", "try", "keep", "undo"}

// wrtControl accepts a login that can use the helper and nothing else.
func wrtControl(ctx context.Context, c *Client) error {
	acls, err := wrtLogin(ctx, c)
	if err != nil {
		return err
	}
	var extra []string
	helps := 0
	for scope, objects := range acls {
		for object, functions := range objects {
			for _, f := range functions {
				switch {
				case scope == "access-group" && object == wrtHelper:
				case scope == "ubus" && object == wrtHelper && slices.Contains(wrtHelps, f):
					helps++
				case scope == "ubus" && object == "session" && slices.Contains(wrtLook[object], f):
				default:
					extra = append(extra, object+" "+f)
				}
			}
		}
	}
	switch {
	case len(extra) > 0:
		slices.Sort(extra)
		return fmt.Errorf("%w (%s). Use the login that the commands make, not root", ErrTooMuch, few(extra))
	case helps < len(wrtHelps):
		return fmt.Errorf("%w: use the login den-control, which the commands on this page make", ErrReadOnly)
	}
	s, err := wrtSwitch(ctx, c)
	if err != nil {
		return err
	}
	if !s.Ready {
		return errors.New("the undo helper on the device isn't ready: paste its commands again")
	}
	return nil
}

// wrtHelp calls the helper.
func wrtHelp(ctx context.Context, c *Client, method string, args, out any) error {
	var raw json.RawMessage
	switch err := wrtGet(ctx, c, wrtHelper, method, args, &raw); {
	case errors.Is(err, errWrtNone):
		return errors.New("the undo helper isn't on the device: paste its commands again")
	case errors.Is(err, errWrtDenied):
		return fmt.Errorf("%w: paste the commands again, and enter the new password", ErrReadOnly)
	case err != nil:
		return err
	}
	var a struct{ Status, Message string }
	if json.Unmarshal(raw, &a) != nil || a.Status != "ok" {
		return fmt.Errorf("the undo helper on the device says: %s", cmp.Or(short(a.Message), "nothing"))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func wrtSwitch(ctx context.Context, c *Client) (*SwitchState, error) {
	x := struct {
		SwitchState
		Version int
		Old     bool // whether it has the kind of switch from before DSA
	}{}
	if err := wrtHelp(ctx, c, "state", struct{}{}, &x); err != nil {
		return nil, err
	}
	s := &x.SwitchState
	s.Ready = s.Ready && x.Version >= 1
	s.Notes = []string{}
	if s.Bridges == nil {
		s.Bridges = []Bridge{}
	}
	switch {
	case x.Old:
		s.Notes = append(s.Notes, "This device has a switch that OpenWrt sets up in its older way (swconfig). Its ports can't be changed from here.")
	case len(s.Bridges) == 0:
		s.Notes = append(s.Notes, "This device has no bridge, so there are no switch ports to change.")
	}
	return s, nil
}

const (
	wrtLoad = 30 * time.Second // how long a device may take to use a change
	wrtWait = 2 * time.Second
)

// wrtTry makes a change and waits until the device uses it. While its firewall
// loads the networks again, it can be out of reach for some seconds.
func wrtTry(ctx context.Context, c *Client, x *SwitchChange) error {
	var made struct{ ID string }
	in := map[string]any{"do": x.Do, "bridge": x.Bridge, "port": x.Port, "untagged": x.Untagged, "tagged": append([]int{}, x.Tagged...), "vlan": x.VLAN}
	if err := wrtHelp(ctx, c, "try", in, &made); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, wrtLoad)
	defer cancel()
	seen, good := false, 0
	for {
		select {
		case <-ctx.Done():
			if !seen {
				return nil // out of reach, as the caller finds out
			}
			undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			_ = wrtUndo(undo, c, made.ID) // if this gets lost, the timer does the same
			return errors.New("the device saved the change, but didn't start using it. It takes the change back")
		case <-time.After(wrtWait):
		}
		look, cancel := context.WithTimeout(ctx, 5*time.Second)
		c.HTTP.CloseIdleConnections()
		s, err := wrtSwitch(look, c)
		cancel()
		switch {
		case err != nil:
			seen, good = false, 0
		case s.Open == nil:
			return errors.New("the device already took the change back")
		case !x.Done(s):
			seen, good = true, 0
		case good > 0: // twice in a row, because the firewall loads a little later
			return nil
		default:
			seen, good = true, 1
		}
	}
}

func wrtKeep(ctx context.Context, c *Client, id string) error {
	return wrtHelp(ctx, c, "keep", map[string]string{"id": id}, nil)
}

func wrtUndo(ctx context.Context, c *Client, id string) error {
	return wrtHelp(ctx, c, "undo", map[string]string{"id": id}, nil)
}
