package plugin

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// Firewall describes how a kind of firewall changes its address lists. All of
// it uses the control credential. A change that nobody keeps in time has to be
// taken back by the firewall itself, because the change may have cut the
// controller off.
type Firewall struct {
	Read func(context.Context, *Client) (*FirewallState, error)
	// Try makes a change and leaves it open for FirewallTry seconds. It was
	// already checked against a fresh Read. On an error, nothing is left open
	// that the firewall doesn't take back.
	Try func(context.Context, *Client, FirewallChange) error
	// Keep and Undo settle the open change with this ID. Undo returns before
	// the old settings are back.
	Keep func(ctx context.Context, c *Client, id string) error
	Undo func(ctx context.Context, c *Client, id string) error
}

// FirewallTry is how many seconds a change waits for somebody to keep it.
const FirewallTry = 90

var firewallKinds = map[string]Firewall{}

// FirewallOf returns how to change a kind of firewall. ok is false for any
// other kind of system.
func FirewallOf(kind string) (f Firewall, ok bool) {
	f, ok = firewallKinds[kind]
	return
}

type FirewallState struct {
	Ready bool          `json:"ready"` // whether a change could be taken back
	Open  *FirewallOpen `json:"open"`  // the change that waits, if any
	Last  *FirewallLast `json:"last"`  // how the change before it ended
	Lists []AddressList `json:"lists"`
}

type FirewallOpen struct {
	ID   string `json:"id"`
	Left int    `json:"left"` // seconds
	Text string `json:"text"` // empty when the controller doesn't know
}

type FirewallLast struct {
	ID     string `json:"id"`
	Result string `json:"result"` // kept, undone, expired, restarted or damaged
	At     int64  `json:"at"`
	Text   string `json:"text"`
}

// AddressList is a named list that firewall rules refer to.
type AddressList struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	About string   `json:"about"`
	Off   bool     `json:"off,omitempty"`
	Nets  bool     `json:"nets"` // whether it takes networks such as 192.0.2.0/24
	Items []string `json:"items"`
}

const (
	ListAdd    = "add"
	ListRemove = "remove"
)

// FirewallChange adds an address to a list or removes one.
type FirewallChange struct {
	Do      string      `json:"do"`
	List    string      `json:"list"` // AddressList.ID
	Address string      `json:"address"`
	To      AddressList `json:"-"` // the list as it was, from Prepare
}

// Prepare checks a change against what the firewall shows now.
func (x *FirewallChange) Prepare(s *FirewallState) error {
	x.Address = strings.TrimSpace(x.Address)
	at := slices.IndexFunc(s.Lists, func(l AddressList) bool { return l.ID == x.List })
	if at < 0 {
		return errors.New("this list isn't on the firewall any more")
	}
	x.To = s.Lists[at]
	switch {
	case x.Do != ListAdd && x.Do != ListRemove:
		return errors.New("choose what to do")
	case !s.Ready:
		return errors.New("the undo helper on the firewall isn't ready, so nothing was changed: paste its commands again")
	case s.Open != nil:
		return errors.New("another change is still open: keep it or undo it first")
	}
	there := slices.Contains(x.To.Items, x.Address)
	if x.Do == ListRemove { // whatever is there may go, also names and ranges
		if !there {
			return fmt.Errorf("%s isn't in %s any more", x.Address, x.To.Name)
		}
		return nil
	}
	if a, err := netip.ParseAddr(x.Address); err == nil && a.Zone() == "" {
		x.Address = a.String()
	} else if p, err := netip.ParsePrefix(x.Address); err == nil {
		if !x.To.Nets {
			return fmt.Errorf("%s holds single addresses, not networks", x.To.Name)
		}
		if p.Masked() != p {
			return fmt.Errorf("this network starts at %s", p.Masked())
		}
		x.Address = p.String()
	} else if x.To.Nets {
		return errors.New("give an address such as 192.0.2.7 or a network such as 192.0.2.0/24")
	} else {
		return errors.New("give an address such as 192.0.2.7")
	}
	if there || slices.Contains(x.To.Items, x.Address) {
		return fmt.Errorf("%s is already in %s", x.Address, x.To.Name)
	}
	return nil
}

// Items is what the list holds after the change.
func (x FirewallChange) Items() []string {
	if x.Do == ListAdd {
		return append(slices.Clone(x.To.Items), x.Address)
	}
	return slices.DeleteFunc(slices.Clone(x.To.Items), func(i string) bool { return i == x.Address })
}

// Done reports whether the firewall shows the change.
func (x FirewallChange) Done(s *FirewallState) bool {
	at := slices.IndexFunc(s.Lists, func(l AddressList) bool { return l.ID == x.List })
	return at >= 0 && slices.Contains(s.Lists[at].Items, x.Address) == (x.Do == ListAdd)
}

// Say describes the change for the activity log.
func (x FirewallChange) Say() string {
	if x.Do == ListAdd {
		return fmt.Sprintf("Add %s to %s", x.Address, x.To.Name)
	}
	return fmt.Sprintf("Remove %s from %s", x.Address, x.To.Name)
}
