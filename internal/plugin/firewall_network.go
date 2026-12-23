package plugin

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

// Network is an interface of the firewall, and the VLAN under it if there is one.
type Network struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Device  string `json:"device"`
	Parent  string `json:"parent,omitempty"` // the device that carries the VLAN
	Tag     int    `json:"tag,omitempty"`    // the VLAN's number, or 0
	On      bool   `json:"on"`
	Address string `json:"address"` // such as 192.168.1.1/24, or empty
	// Fixed says where the address comes from when it can't be changed here.
	Fixed  string `json:"fixed,omitempty"`
	Locked bool   `json:"locked,omitempty"` // the owner protected it from being removed
	VLAN   string `json:"-"`                // the firewall's own ID of the VLAN
}

const (
	NetworkAdd     = "add-network"
	NetworkRemove  = "remove-network"
	NetworkAddress = "address"
)

// OfNetwork reports whether the change is about an interface or a VLAN.
func (x FirewallChange) OfNetwork() bool {
	return x.Network != "" || slices.Contains([]string{NetworkAdd, NetworkRemove, NetworkAddress}, x.Do)
}

var networkName = regexp.MustCompile(`^[A-Za-z0-9_]{1,30}$`)

func (x *FirewallChange) prepareNetwork(s *FirewallState) error {
	if s.Networks == nil {
		return errors.New("interfaces and VLANs can't be changed on this firewall yet: the notes above say why")
	}
	if x.Do == NetworkAdd {
		return x.prepareAdd(s)
	}
	at := slices.IndexFunc(s.Networks, func(n Network) bool { return n.ID == x.Network })
	if at < 0 {
		return errors.New("this network isn't on the firewall any more")
	}
	x.On = s.Networks[at]
	if x.On.Fixed != "" {
		return fmt.Errorf("%s gets its address from outside (%s), so change it on the firewall itself", x.On.Name, x.On.Fixed)
	}
	switch x.Do {
	case RuleOn, RuleOff:
		if x.On.On == (x.Do == RuleOn) {
			return fmt.Errorf("%s is already %s", x.On.Name, x.Do)
		}
	case NetworkRemove:
		if x.On.Tag == 0 {
			return errors.New("only a VLAN can be removed from here")
		}
		if x.On.Locked {
			return fmt.Errorf("%s is locked against removal: unlock it on the firewall first", x.On.Name)
		}
	case NetworkAddress:
		if err := x.checkAddress(s); err != nil {
			return err
		}
		if x.Address == x.On.Address {
			return fmt.Errorf("%s already has this address", x.On.Name)
		}
	default:
		return errors.New("choose what to do")
	}
	return nil
}

func (x *FirewallChange) prepareAdd(s *FirewallState) error {
	x.Name = strings.TrimSpace(x.Name)
	switch {
	case !slices.Contains(s.Parents, x.Parent):
		return errors.New("choose the port that carries the new network")
	case x.Tag < 1 || x.Tag > 4094:
		return errors.New("give a VLAN number from 1 to 4094")
	case !networkName.MatchString(x.Name):
		return errors.New("give a name of up to 30 letters, numbers and underscores, such as guests")
	}
	for _, n := range s.Networks {
		if strings.EqualFold(n.Name, x.Name) || strings.EqualFold(n.ID, x.Name) {
			return fmt.Errorf("there is already a network called %s", x.Name)
		}
	}
	for _, v := range s.vlans {
		if v.Parent == x.Parent && v.Tag == x.Tag {
			return fmt.Errorf("VLAN %d is already on %s", x.Tag, x.Parent)
		}
	}
	return x.checkAddress(s)
}

// checkAddress takes the address that the firewall gets on a network.
func (x *FirewallChange) checkAddress(s *FirewallState) error {
	p, err := netip.ParsePrefix(strings.TrimSpace(x.Address))
	if err != nil || !p.Addr().Is4() || p.Bits() < 8 || p.Bits() > 30 {
		return errors.New("give the firewall's address on this network with its size, such as 192.168.30.1/24")
	}
	a := p.Addr()
	last := a.As4()
	for i := p.Bits(); i < 32; i++ {
		last[i/8] |= 1 << (7 - i%8)
	}
	if a == p.Masked().Addr() || a == netip.AddrFrom4(last) {
		return fmt.Errorf("%s can't be the address of a device in that network: take another one, such as %s", a, p.Masked().Addr().Next())
	}
	if a.IsLoopback() || a.IsMulticast() || a.IsLinkLocalUnicast() || a.IsUnspecified() {
		return fmt.Errorf("%s has a special meaning and can't be used", a)
	}
	for _, n := range s.Networks {
		if o, err := netip.ParsePrefix(n.Address); err == nil && n.ID != x.Network && o.Overlaps(p) {
			return fmt.Errorf("this overlaps with %s (%s)", n.Name, n.Address)
		}
	}
	x.Address = p.String()
	return nil
}

func (x FirewallChange) networkDone(s *FirewallState) bool {
	at := slices.IndexFunc(s.Networks, func(n Network) bool {
		return n.ID == x.Network || x.Do == NetworkAdd && n.Name == x.Name
	})
	if at < 0 {
		return x.Do == NetworkRemove && s.Networks != nil && !slices.ContainsFunc(s.vlans, func(n Network) bool { return n.VLAN == x.On.VLAN })
	}
	n := s.Networks[at]
	switch x.Do {
	case NetworkAdd:
		return n.On && n.Parent == x.Parent && n.Tag == x.Tag && n.Address == x.Address
	case NetworkAddress:
		return n.Address == x.Address
	case NetworkRemove:
		return false
	}
	return n.On == (x.Do == RuleOn)
}

func (x FirewallChange) sayNetwork() string {
	switch x.Do {
	case NetworkAdd:
		return fmt.Sprintf("Add the network %s (%s, VLAN %d on %s)", x.Name, x.Address, x.Tag, x.Parent)
	case NetworkRemove:
		return fmt.Sprintf("Remove the network %s (%s, VLAN %d on %s)", x.On.Name, x.On.Address, x.On.Tag, x.On.Parent)
	case NetworkAddress:
		was := x.On.Address
		if was == "" {
			was = "no address"
		}
		return fmt.Sprintf("Change %s from %s to %s", x.On.Name, was, x.Address)
	}
	return fmt.Sprintf("Turn %s the network %s", x.Do, x.On.Name)
}
