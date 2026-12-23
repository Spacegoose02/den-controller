package plugin

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// Firewall describes how a kind of firewall changes its address lists and
// switches its rules.
type Firewall = Tries[*FirewallState, *FirewallChange]

var firewallKinds = map[string]Firewall{}

// FirewallOf returns how to change a kind of firewall. ok is false for any
// other kind of system.
func FirewallOf(kind string) (f Firewall, ok bool) {
	f, ok = firewallKinds[kind]
	return
}

type FirewallState struct {
	Trial
	Lists []AddressList `json:"lists"`
	// Rules is nil when the credential may not switch rules. They are in the
	// order in which the firewall tries them.
	Rules []FirewallRule `json:"rules"`
	// Forwards are the port forwards, in the same way.
	Forwards []FirewallRule `json:"forwards"`
	// Networks are the interfaces, in the same way. Parents are the devices
	// that can carry a VLAN.
	Networks []Network `json:"networks"`
	Parents  []string  `json:"parents"`
	vlans    []Network // also the ones without an interface
	Notes    []string  `json:"notes"`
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

// FirewallChange adds an address to a list, removes one, switches a rule, or
// changes a network.
type FirewallChange struct {
	Do      string       `json:"do"`
	List    string       `json:"list"` // AddressList.ID
	Address string       `json:"address"`
	Rule    string       `json:"rule"`    // FirewallRule.ID
	Forward string       `json:"forward"` // the same, for a port forward
	Network string       `json:"network"` // Network.ID, or empty for a new one
	Name    string       `json:"name"`    // of a new network
	Parent  string       `json:"parent"`  // one of FirewallState.Parents
	Tag     int          `json:"tag"`
	On      Network      `json:"-"` // the network as it was, from Prepare
	To      AddressList  `json:"-"` // the list as it was, from Prepare
	Of      FirewallRule `json:"-"` // the rule as it was, from Prepare
}

// OfRule reports whether the change switches a rule or a port forward, and
// isn't about a list.
func (x FirewallChange) OfRule() bool {
	return !x.OfNetwork() && (x.Do == RuleOn || x.Do == RuleOff)
}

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

// mixed reports whether the change names more than what it is about. Then one
// thing could be checked and logged, and another one changed.
func (x FirewallChange) mixed() bool {
	switch {
	case x.OfNetwork():
		return x.List != "" || x.Rule != "" || x.Forward != ""
	case x.OfRule():
		return x.List != "" || x.Rule != "" && x.Forward != ""
	}
	return x.Rule != "" || x.Forward != ""
}

// Prepare checks a change against what the firewall shows now.
func (x *FirewallChange) Prepare(s *FirewallState) error {
	switch {
	case !slices.Contains([]string{ListAdd, ListRemove, RuleOn, RuleOff, NetworkAdd, NetworkRemove, NetworkAddress}, x.Do):
		return errors.New("choose what to do")
	case !s.Ready:
		return errors.New("the undo helper on the firewall isn't ready, so nothing was changed: paste its commands again")
	case s.Open != nil:
		return errors.New("another change is still open: keep it or undo it first")
	case x.mixed():
		return errors.New("a change can be about one thing only")
	}
	if x.OfNetwork() {
		return x.prepareNetwork(s)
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
	if x.OfNetwork() {
		return x.networkDone(s)
	}
	if x.OfRule() {
		r, ok := x.find(s)
		return ok && r.On == (x.Do == RuleOn)
	}
	at := slices.IndexFunc(s.Lists, func(l AddressList) bool { return l.ID == x.List })
	return at >= 0 && slices.Contains(s.Lists[at].Items, x.Address) == (x.Do == ListAdd)
}

// Say describes the change for the activity log.
func (x FirewallChange) Say() string {
	if x.OfNetwork() && (x.On.Name != "" || x.Do == NetworkAdd && x.Name != "") {
		return x.sayNetwork()
	}
	if x.To.Name == "" && x.Of.Name == "" { // it wasn't about anything that is there
		return ""
	}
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
