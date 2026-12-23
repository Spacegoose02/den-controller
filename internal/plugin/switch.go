package plugin

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Switch describes how a kind of device changes which VLANs its ports are in.
type Switch = Tries[*SwitchState, *SwitchChange]

var switchKinds = map[string]Switch{}

// SwitchOf returns how to change a kind of switch. ok is false for any other
// kind of system.
func SwitchOf(kind string) (k Switch, ok bool) {
	k, ok = switchKinds[kind]
	return
}

type SwitchState struct {
	Trial
	Bridges []Bridge `json:"bridges"`
	Notes   []string `json:"notes"`
}

// Bridge is a group of ports that work as one switch.
type Bridge struct {
	Name  string       `json:"name"`
	Ports []SwitchPort `json:"ports"`
	VLANs []VLAN       `json:"vlans"` // empty while the ports aren't divided
	Used  []string     `json:"used"`  // the networks on it
	Live  bool         `json:"live"`  // whether the device uses what is saved
}

type SwitchPort struct {
	Name     string `json:"name"`
	Untagged int    `json:"untagged"` // the VLAN of a plain device on this port, or 0
	Tagged   []int  `json:"tagged"`
	Odd      bool   `json:"odd"` // set up in a way that doesn't fit in here
	Up       bool   `json:"up"`
	Carrier  bool   `json:"carrier"` // whether something is connected
}

type VLAN struct {
	ID   int      `json:"id"`
	Used []string `json:"used"` // the device's own networks on it
}

const (
	SwitchPortSet = "port"   // put a port in these VLANs and no others
	SwitchAdd     = "add"    // make a VLAN
	SwitchRemove  = "remove" // remove one
	SwitchStart   = "start"  // divide a bridge that has no VLANs
)

type SwitchChange struct {
	Do       string `json:"do"`
	Bridge   string `json:"bridge"`
	Port     string `json:"port"`
	Untagged int    `json:"untagged"`
	Tagged   []int  `json:"tagged"`
	VLAN     int    `json:"vlan"`
	ready    bool   // Prepare accepted it
}

func (x SwitchChange) find(s *SwitchState) (b Bridge, p SwitchPort, err error) {
	at := slices.IndexFunc(s.Bridges, func(b Bridge) bool { return b.Name == x.Bridge })
	if at < 0 {
		return b, p, errors.New("this bridge isn't on the device any more")
	}
	b = s.Bridges[at]
	if x.Do == SwitchPortSet {
		at = slices.IndexFunc(b.Ports, func(p SwitchPort) bool { return p.Name == x.Port })
		if at < 0 {
			return b, p, errors.New("this port isn't on the device any more")
		}
		p = b.Ports[at]
	}
	return b, p, nil
}

func (b Bridge) vlan(id int) (v VLAN, ok bool) {
	at := slices.IndexFunc(b.VLANs, func(v VLAN) bool { return v.ID == id })
	if at < 0 {
		return v, false
	}
	return b.VLANs[at], true
}

// Prepare checks a change against what the device shows now.
func (x *SwitchChange) Prepare(s *SwitchState) error {
	switch {
	case !slices.Contains([]string{SwitchPortSet, SwitchAdd, SwitchRemove, SwitchStart}, x.Do):
		return errors.New("choose what to do")
	case !s.Ready:
		return errors.New("the undo helper on the device isn't ready, so nothing was changed: paste its commands again")
	case s.Open != nil:
		return errors.New("another change is still open: keep it or undo it first")
	}
	b, p, err := x.find(s)
	if err != nil {
		return err
	}
	v, there := b.vlan(x.VLAN)
	switch {
	case x.Do == SwitchStart:
		if len(b.VLANs) > 0 {
			return errors.New("this bridge has VLANs already")
		}
	case len(b.VLANs) == 0:
		return errors.New("set up VLANs on this bridge first")
	case x.Do == SwitchAdd:
		if x.VLAN < 1 || x.VLAN > 4094 {
			return errors.New("give a number from 1 to 4094")
		}
		if there {
			return fmt.Errorf("VLAN %d is already there", x.VLAN)
		}
	case x.Do == SwitchRemove:
		switch {
		case !there:
			return fmt.Errorf("VLAN %d isn't there any more", x.VLAN)
		case len(v.Used) > 0:
			return fmt.Errorf("the device's own network %s uses VLAN %d", strings.Join(v.Used, ", "), x.VLAN)
		case len(b.VLANs) == 1:
			return errors.New("this is the last VLAN, so it has to stay")
		}
	default:
		slices.Sort(x.Tagged)
		x.Tagged = slices.Compact(x.Tagged)
		if p.Odd {
			return fmt.Errorf("%s is set up in a way that can only be changed on the device itself", p.Name)
		}
		if slices.Contains(x.Tagged, x.Untagged) {
			return errors.New("a VLAN is either tagged or untagged on a port, not both")
		}
		for _, id := range append([]int{x.Untagged}, x.Tagged...) {
			if _, ok := b.vlan(id); !ok && (id != 0 || slices.Contains(x.Tagged, 0)) {
				return fmt.Errorf("there is no VLAN %d", id)
			}
		}
		if x.same(p) {
			return fmt.Errorf("%s is already set like this", p.Name)
		}
	}
	x.ready = true
	return nil
}

func (x SwitchChange) same(p SwitchPort) bool {
	t := slices.Clone(p.Tagged)
	slices.Sort(t)
	return p.Untagged == x.Untagged && slices.Equal(t, x.Tagged)
}

// Done reports whether the device shows the change and uses it.
func (x SwitchChange) Done(s *SwitchState) bool {
	b, p, err := x.find(s)
	if err != nil || !b.Live {
		return false
	}
	_, there := b.vlan(x.VLAN)
	switch x.Do {
	case SwitchAdd:
		return there
	case SwitchRemove:
		return !there
	case SwitchStart:
		return len(b.VLANs) > 0
	}
	return x.same(p)
}

// Say describes the change for the activity log.
func (x SwitchChange) Say() string {
	if !x.ready {
		return ""
	}
	switch x.Do {
	case SwitchAdd:
		return fmt.Sprintf("Add VLAN %d to %s", x.VLAN, x.Bridge)
	case SwitchRemove:
		return fmt.Sprintf("Remove VLAN %d from %s", x.VLAN, x.Bridge)
	case SwitchStart:
		return "Set up VLANs on " + x.Bridge
	}
	var in []string
	if x.Untagged > 0 {
		in = append(in, fmt.Sprintf("VLAN %d untagged", x.Untagged))
	}
	for _, id := range x.Tagged {
		in = append(in, fmt.Sprintf("VLAN %d tagged", id))
	}
	if len(in) == 0 {
		return fmt.Sprintf("Take %s out of every VLAN", x.Port)
	}
	return fmt.Sprintf("Set %s to %s", x.Port, strings.Join(in, ", "))
}
