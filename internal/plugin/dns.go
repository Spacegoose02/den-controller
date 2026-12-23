package plugin

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// DNS describes how a kind of system shows and changes its names and blocking.
// Both functions use the control credential. Neither ever touches upstream
// servers, DHCP or other settings that could cut the whole home off.
type DNS struct {
	Read func(context.Context, *Client) (*DNSState, error)
	// Do makes one change. It was already checked against a fresh Read.
	Do func(context.Context, *Client, DNSChange) error
}

// What a DNSChange can do, and what DNSState.Can lists.
const (
	DNSPause   = "pause" // always for a limited time
	DNSResume  = "resume"
	DNSFlush   = "flush"
	DNSAdd     = "add"
	DNSEdit    = "edit"
	DNSRemove  = "remove"
	DNSBlock   = "block"
	DNSUnblock = "unblock"
	DNSAllow   = "allow"
	DNSUnallow = "unallow"
)

var dnsKinds = map[string]DNS{}

// DNSOf returns how to manage a kind of DNS server. ok is false for any other
// kind of system.
func DNSOf(kind string) (d DNS, ok bool) {
	d, ok = dnsKinds[kind]
	return
}

type DNSState struct {
	Version  string    `json:"version,omitempty"`
	Can      []string  `json:"can"`
	Blocking string    `json:"blocking"`        // on, paused, off or unknown
	Until    int64     `json:"until,omitempty"` // when a pause ends
	Queries  int64     `json:"queries"`         // in the last day or so, -1 unknown
	Stopped  int64     `json:"stopped"`         // how many of those were blocked
	Zones    []string  `json:"zones"`           // where names can be added; empty means anywhere
	Names    []DNSName `json:"names"`
	Blocked  []string  `json:"blocked"`
	Allowed  []string  `json:"allowed"`
	Notes    []string  `json:"notes"`
}

type DNSName struct {
	Name    string `json:"name"`
	Type    string `json:"type"` // A, AAAA or CNAME
	Value   string `json:"value"`
	Zone    string `json:"zone,omitempty"`
	Off     bool   `json:"off,omitempty"`   // there, but switched off
	Fixed   bool   `json:"fixed,omitempty"` // can't be changed from here
	TTL     int    `json:"-"`
	Comment string `json:"-"`
}

// DNSChange is one change. Name is a domain for the block and allow actions.
type DNSChange struct {
	Do      string  `json:"do"`
	Minutes int     `json:"minutes,omitempty"`
	Name    string  `json:"name,omitempty"`
	Type    string  `json:"type,omitempty"`
	Value   string  `json:"value,omitempty"`
	New     string  `json:"new,omitempty"` // the new value, for edit
	Record  DNSName `json:"-"`             // the record that is added, edited or removed
}

func (s *DNSState) note(f string, a ...any) { s.Notes = append(s.Notes, fmt.Sprintf(f, a...)) }

func (s *DNSState) find(name, typ, value string) int {
	return slices.IndexFunc(s.Names, func(n DNSName) bool {
		return n.Name == name && n.Type == typ && n.Value == value
	})
}

// Done reports whether the state already shows what the change asks for. Only
// a flush leaves nothing to see.
func (c DNSChange) Done(s *DNSState) bool {
	switch c.Do {
	case DNSPause:
		return s.Blocking == "paused"
	case DNSResume:
		return s.Blocking == "on"
	case DNSAdd:
		return s.find(c.Name, c.Type, c.Value) >= 0
	case DNSRemove:
		return s.find(c.Name, c.Type, c.Value) < 0
	case DNSEdit:
		return s.find(c.Name, c.Type, c.Value) < 0 && s.find(c.Name, c.Type, c.New) >= 0
	case DNSBlock, DNSUnblock:
		return slices.Contains(s.Blocked, c.Name) == (c.Do == DNSBlock)
	case DNSAllow, DNSUnallow:
		return slices.Contains(s.Allowed, c.Name) == (c.Do == DNSAllow)
	}
	return false
}

// Undo is the change that takes this one back, if there is one.
func (c DNSChange) Undo() (DNSChange, bool) {
	back := map[string]string{DNSPause: DNSResume, DNSAdd: DNSRemove, DNSRemove: DNSAdd, DNSEdit: DNSEdit,
		DNSBlock: DNSUnblock, DNSUnblock: DNSBlock, DNSAllow: DNSUnallow, DNSUnallow: DNSAllow}[c.Do]
	if back == "" {
		return DNSChange{}, false
	}
	u := c
	u.Do, u.Minutes = back, 0
	if c.Do == DNSEdit {
		u.Value, u.New = c.New, c.Value
	}
	return u, true
}

// Say describes the change for the activity log and the list of changes.
func (c DNSChange) Say() string {
	switch c.Do {
	case DNSPause:
		return fmt.Sprintf("Pause blocking for %d minutes", c.Minutes)
	case DNSResume:
		return "Turn blocking back on"
	case DNSFlush:
		return "Clear the DNS cache"
	case DNSAdd:
		return fmt.Sprintf("Add %s %s to %s", c.Name, c.Type, c.Value)
	case DNSRemove:
		return fmt.Sprintf("Remove %s %s to %s", c.Name, c.Type, c.Value)
	case DNSEdit:
		return fmt.Sprintf("Change %s %s from %s to %s", c.Name, c.Type, c.Value, c.New)
	case DNSBlock:
		return "Block " + c.Name
	case DNSUnblock:
		return "Stop blocking " + c.Name
	case DNSAllow:
		return "Always allow " + c.Name
	case DNSUnallow:
		return "Stop always allowing " + c.Name
	}
	return c.Do
}

// Prepare checks a change against the current state and fills in Record. own
// is the name the controller is opened with, or "".
func (c *DNSChange) Prepare(s *DNSState, own string) error {
	c.Name, c.Value, c.New = domain(c.Name), domain(c.Value), domain(c.New)
	if !slices.Contains(s.Can, c.Do) {
		return errors.New("the control credential doesn't allow this")
	}
	switch c.Do {
	case DNSFlush:
		return nil
	case DNSPause:
		if c.Minutes < 1 || c.Minutes > 24*60 {
			return errors.New("choose a pause of up to 24 hours")
		}
		if s.Blocking != "on" {
			return errors.New("blocking isn't on, so there is nothing to pause")
		}
		return nil
	case DNSResume:
		if s.Blocking == "on" {
			return errors.New("blocking is already on")
		}
		return nil
	case DNSBlock, DNSUnblock, DNSAllow, DNSUnallow:
		if !hostname(c.Name, false) || !strings.Contains(c.Name, ".") {
			return errors.New("enter a domain such as ads.example.com")
		}
		if c.Do == DNSBlock && (c.Name == own || strings.HasSuffix(own, "."+c.Name)) {
			return fmt.Errorf("this would block %s, the name you open this controller with", own)
		}
		if c.Done(s) {
			return errors.New("it is already that way")
		}
		return nil
	}

	c.Type = strings.ToUpper(c.Type)
	if !hostname(c.Name, true) {
		return errors.New("enter a name such as nas.home.arpa, with only letters, digits, dots and dashes")
	}
	if touches(c.Name, own) {
		return fmt.Errorf("this could change where %s points, the name you open this controller with. Change it in the DNS server itself", own)
	}
	if c.Do == DNSAdd {
		return c.prepareAdd(s)
	}
	at := s.find(c.Name, c.Type, c.Value)
	if at < 0 {
		return errors.New("this name has changed on the server: look again")
	}
	c.Record = s.Names[at]
	if c.Record.Fixed || c.Record.Off {
		return errors.New("this name can't be changed from here")
	}
	if c.Do == DNSEdit {
		if err := value(c.Type, c.New); err != nil {
			return err
		}
		if s.find(c.Name, c.Type, c.New) >= 0 {
			return errors.New("it already points there")
		}
	}
	return nil
}

func (c *DNSChange) prepareAdd(s *DNSState) error {
	if err := value(c.Type, c.Value); err != nil {
		return err
	}
	if c.Type == "CNAME" && c.Value == c.Name {
		return errors.New("a name can't point to itself")
	}
	for _, n := range s.Names {
		switch {
		case n.Name != c.Name:
		case n.Type == c.Type && n.Value == c.Value:
			return errors.New("this name already points there")
		case n.Type == "CNAME" || c.Type == "CNAME":
			return errors.New("this name already exists, and a CNAME can't share its name with anything else")
		}
	}
	// The longest zone that holds the name is the one that answers for it.
	zone := ""
	for _, z := range s.Zones {
		if (c.Name == z || strings.HasSuffix(c.Name, "."+z)) && len(z) > len(zone) {
			zone = z
		}
	}
	if len(s.Zones) > 0 && zone == "" {
		return fmt.Errorf("the name must end in one of: %s", strings.Join(s.Zones, ", "))
	}
	if zone == c.Name && c.Type == "CNAME" {
		return errors.New("the zone's own name can't be a CNAME")
	}
	// An undo brings its record along, with the original lifetime and comment.
	c.Record.Name, c.Record.Type, c.Record.Value, c.Record.Zone = c.Name, c.Type, c.Value, zone
	return nil
}

func domain(s string) string { return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".") }

func hostname(s string, wildcard bool) bool {
	if wildcard {
		s = strings.TrimPrefix(s, "*.")
	}
	if s == "" || len(s) > 253 {
		return false
	}
	for _, l := range strings.Split(s, ".") {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for _, r := range l {
			if r != '-' && r != '_' && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
				return false
			}
		}
	}
	_, err := netip.ParseAddr(s)
	return err != nil
}

func value(typ, v string) error {
	a, err := netip.ParseAddr(v)
	switch {
	case typ == "A" && (err != nil || !a.Is4()):
		return errors.New("enter an IPv4 address such as 192.168.1.10")
	case typ == "AAAA" && (err != nil || !a.Is6() || a.Is4In6() || a.Zone() != ""):
		return errors.New("enter an IPv6 address such as fd00::10")
	case typ == "CNAME" && !hostname(v, false):
		return errors.New("enter the name it should point to, such as nas.home.arpa")
	case typ != "A" && typ != "AAAA" && typ != "CNAME":
		return errors.New("choose A, AAAA or CNAME")
	}
	return nil
}

// touches reports whether a record at name could change the answer for own. A
// name below own counts, because it stops a wildcard from answering for own.
func touches(name, own string) bool {
	if own == "" {
		return false
	}
	if base, ok := strings.CutPrefix(name, "*."); ok {
		return base == own || strings.HasSuffix(own, "."+base) || strings.HasSuffix(base, "."+own)
	}
	return name == own || strings.HasSuffix(name, "."+own)
}

func until(ms int64) int64 { return time.Now().Add(time.Duration(ms) * time.Millisecond).Unix() }

func share(part, all int64) string {
	if all <= 0 {
		return "No questions in the last 24 hours"
	}
	if all == 1 {
		return "1 question in 24 hours"
	}
	return fmt.Sprintf("%d questions in 24 hours, %.0f%% blocked", all, float64(part)/float64(all)*100)
}
