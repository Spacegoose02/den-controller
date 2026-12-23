package plugin

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// Firewall describes how a kind of firewall changes its address lists and
// switches its rules. All of it uses the control credential. A change that nobody keeps in time has to be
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
	// Rules is nil when the credential may not switch rules. They are in the
	// order in which the firewall tries them.
	Rules []FirewallRule `json:"rules"`
	// Forwards are the port forwards, in the same way.
	Forwards []FirewallRule `json:"forwards"`
	Notes    []string       `json:"notes"`
}

// FirewallRule is a rule or a port forward that the owner made.
type FirewallRule struct {
	ID     string `json:"id"`
	On     bool   `json:"on"`
	Action string `json:"action"` // pass, block or reject; for a port forward, forward or except
	Where  string `json:"where"`  // the interfaces
	Name   string `json:"name"`   // the owner's description, or else What
	What   string `json:"what"`   // the traffic it is about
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
	RuleOn     = "on"
	RuleOff    = "off"
)

// FirewallChange adds an address to a list, removes one, or switches a rule.
type FirewallChange struct {
	Do      string       `json:"do"`
	List    string       `json:"list"` // AddressList.ID
	Address string       `json:"address"`
	Rule    string       `json:"rule"`    // FirewallRule.ID
	Forward string       `json:"forward"` // the same, for a port forward
	To      AddressList  `json:"-"`       // the list as it was, from Prepare
	Of      FirewallRule `json:"-"`       // the rule as it was, from Prepare
}

// OfRule reports whether the change switches a rule or a port forward, and
// isn't about a list.
func (x FirewallChange) OfRule() bool { return x.Do == RuleOn || x.Do == RuleOff }

// find looks up the rule or port forward that the change is about.
func (x FirewallChange) find(s *FirewallState) (r FirewallRule, ok bool) {
	in, id := s.Rules, x.Rule
	if x.Forward != "" {
		in, id = s.Forwards, x.Forward
	}
	if at := slices.IndexFunc(in, func(r FirewallRule) bool { return r.ID == id }); at >= 0 {
		return in[at], true
	}
	return
}

// Prepare checks a change against what the firewall shows now.
func (x *FirewallChange) Prepare(s *FirewallState) error {
	switch {
	case !slices.Contains([]string{ListAdd, ListRemove, RuleOn, RuleOff}, x.Do):
		return errors.New("choose what to do")
	case !s.Ready:
		return errors.New("the undo helper on the firewall isn't ready, so nothing was changed: paste its commands again")
	case s.Open != nil:
		return errors.New("another change is still open: keep it or undo it first")
	}
	if x.OfRule() {
		var ok bool
		if x.Of, ok = x.find(s); !ok {
			return errors.New("this rule isn't on the firewall any more, or the control credential may not switch it")
		}
		if x.Of.On == (x.Do == RuleOn) {
			return fmt.Errorf("this is already %s", x.Do)
		}
		return nil
	}
	x.Address = strings.TrimSpace(x.Address)
	at := slices.IndexFunc(s.Lists, func(l AddressList) bool { return l.ID == x.List })
	if at < 0 {
		return errors.New("this list isn't on the firewall any more")
	}
	x.To = s.Lists[at]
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
	if x.OfRule() {
		r, ok := x.find(s)
		return ok && r.On == (x.Do == RuleOn)
	}
	at := slices.IndexFunc(s.Lists, func(l AddressList) bool { return l.ID == x.List })
	return at >= 0 && slices.Contains(s.Lists[at].Items, x.Address) == (x.Do == ListAdd)
}

// Say describes the change for the activity log.
func (x FirewallChange) Say() string {
	switch x.Do {
	case ListAdd:
		return fmt.Sprintf("Add %s to %s", x.Address, x.To.Name)
	case ListRemove:
		return fmt.Sprintf("Remove %s from %s", x.Address, x.To.Name)
	}
	if x.Forward != "" {
		return fmt.Sprintf("Turn %s the port forward “%s” (%s)", x.Do, x.Of.Name, x.Of.Where)
	}
	return fmt.Sprintf("Turn %s the rule “%s” (%s, %s)", x.Do, x.Of.Name, x.Of.Action, x.Of.Where)
}
