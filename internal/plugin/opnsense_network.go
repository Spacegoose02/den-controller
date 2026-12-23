package plugin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// opnNetworksSince is the first OPNsense whose way of changing interfaces is
// the one that was tested. Before 26.7.6 it couldn't set addresses at all.
const opnNetworksSince = "26.7.10"

// opnRelease finds 26.7.11 in versions such as 26.7.11p3 and 26.7.11_2.
var opnRelease = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*`)

// opnReadNetworks reads the interfaces and VLANs, if they can be changed.
func opnReadNetworks(ctx context.Context, c *Client, s *FirewallState, h opnUndoState) error {
	var vlans, all struct{ Rows []opnRow }
	err := opnGet(ctx, c, "interfaces/vlan_settings/searchItem", &vlans)
	if err == nil {
		err = opnGet(ctx, c, "interfaces/assignment/searchItem", &all)
	}
	switch {
	case errors.Is(err, ErrAuth):
		s.Notes = append(s.Notes, "This key can't change interfaces and VLANs. The steps under Controls say how to allow it.")
		return nil
	case err != nil:
		return err
	case h.Version < 3: // it would leave a new interface running after an undo
		s.Notes = append(s.Notes, "To change interfaces and VLANs, paste the commands under Controls on the firewall again. Its undo helper is from an older version.")
		return nil
	case h.System == "" || newer(opnNetworksSince, opnRelease.FindString(h.System)):
		s.Notes = append(s.Notes, "Changing interfaces and VLANs needs OPNsense "+opnNetworksSince+" or newer.")
		return nil
	}
	var blank struct {
		VLAN struct{ If map[string]json.RawMessage }
	}
	if err := opnGet(ctx, c, "interfaces/vlan_settings/getItem", &blank); err != nil {
		return err
	}
	for device := range blank.VLAN.If {
		if device != "" && !strings.Contains(device, "vlan") { // no VLANs inside VLANs
			s.Parents = append(s.Parents, device)
		}
	}
	slices.SortFunc(s.Parents, natural)
	for _, r := range vlans.Rows {
		device, _, _ := strings.Cut(r.text("vlanif"), " ") // the name of its interface can follow
		tag, _ := strconv.Atoi(r.text("tag"))
		s.vlans = append(s.vlans, Network{Device: device, Parent: r.text("if"), Tag: tag, VLAN: r.text("uuid")})
	}
	s.Networks = []Network{}
	for _, r := range all.Rows {
		n := Network{ID: r.text("identifier"), Device: r.text("if"), On: r.is("enable"), Locked: r.is("lock"), Address: r.text("ipaddr")}
		n.Name = cmp.Or(r.text("descr"), strings.ToUpper(n.ID))
		if v, six := r.text("type4"), r.text("type6"); v != "" && v != "staticv4" {
			n.Fixed = r.name("type4")
		} else if slices.Contains([]string{"dhcp6", "slaac", "6rd", "_6to4", "6to4", "pppoev6"}, six) {
			n.Fixed = r.name("type6")
		}
		if at := slices.IndexFunc(s.vlans, func(v Network) bool { return v.Device == n.Device }); at >= 0 {
			n.Parent, n.Tag, n.VLAN = s.vlans[at].Parent, s.vlans[at].Tag, s.vlans[at].VLAN
		}
		s.Networks = append(s.Networks, n)
	}
	slices.SortFunc(s.Networks, func(a, b Network) int { return natural(a.Name, b.Name) })
	return nil
}

var opnInterface = regexp.MustCompile(`^[a-z0-9_]{1,15}$`)

// opnNetworkFit refuses what would certainly cut the controller off, or what
// isn't an ID that OPNsense gave.
func opnNetworkFit(c *Client, x *FirewallChange) error {
	if x.Do == NetworkAdd {
		return nil
	}
	if !opnInterface.MatchString(x.Network) || x.Do == NetworkRemove && !opnUUID.MatchString(x.On.VLAN) {
		return errors.New("this can't be changed from here")
	}
	u, err := url.Parse(c.Base)
	if err != nil {
		return err
	}
	if here, err := netip.ParsePrefix(x.On.Address); err == nil && here.Addr().String() == u.Hostname() && x.Do != RuleOn {
		return fmt.Errorf("the controller reaches the firewall at %s, so this would cut it off. Change it in OPNsense, and then the address of this system here", here.Addr())
	}
	return nil
}

// opnNetwork changes interfaces and VLANs. refused means that OPNsense left
// everything as it was.
func opnNetwork(ctx context.Context, c *Client, x FirewallChange) (refused bool, err error) {
	switch x.Do {
	case NetworkAdd:
		id, err := opnSave(ctx, c, "interfaces/vlan_settings/addItem", map[string]any{"vlan": map[string]string{
			"if": x.Parent, "tag": strconv.Itoa(x.Tag), "pcp": "0", "proto": "", "vlanif": "", "descr": x.Name}})
		if err != nil {
			return errors.As(err, new(opnRefusal)), err
		}
		if err := opnUse(ctx, c, "vlan_settings"); err != nil {
			return false, err
		}
		var made struct{ VLAN struct{ VLANIf string } }
		if !opnUUID.MatchString(id) {
			return false, errors.New("OPNsense didn't say which VLAN it made")
		}
		if err := opnGet(ctx, c, "interfaces/vlan_settings/getItem/"+id, &made); err != nil {
			return false, err
		}
		_, err = opnSave(ctx, c, "interfaces/assignment/addItem", map[string]any{"interface": map[string]string{
			"if": made.VLAN.VLANIf, "descr": x.Name, "enable": "1", "lock": "0", "type4": "staticv4", "ipaddr": x.Address}})
		if err != nil {
			return false, err // the VLAN is there already
		}
	case NetworkRemove:
		if err := opnDelete(ctx, c, "interfaces/assignment/delItem/"+x.Network); err != nil {
			return false, err
		}
		if err := opnUse(ctx, c, "assignment"); err != nil {
			return false, err
		}
		if err := opnDelete(ctx, c, "interfaces/vlan_settings/delItem/"+x.On.VLAN); err != nil {
			return false, err
		}
		return false, opnUse(ctx, c, "vlan_settings")
	default:
		set := map[string]string{"type4": "staticv4", "ipaddr": x.Address}
		if x.Do != NetworkAddress {
			set = map[string]string{"enable": map[bool]string{true: "1", false: "0"}[x.Do == RuleOn]}
		}
		if _, err := opnSave(ctx, c, "interfaces/assignment/setItem/"+x.Network, map[string]any{"interface": set}); err != nil {
			return errors.As(err, new(opnRefusal)), err
		}
	}
	return false, opnUse(ctx, c, "assignment")
}

// opnRefusal is OPNsense's reason for not saving something.
type opnRefusal string

func (r opnRefusal) Error() string {
	if r == "" {
		return "OPNsense refused the change"
	}
	return "OPNsense refused the change: " + string(r)
}

// opnSave saves an item and returns its ID.
func opnSave(ctx context.Context, c *Client, path string, body any) (id string, err error) {
	var a struct {
		Result, UUID string
		Validations  json.RawMessage
	}
	if err := opnPost(ctx, c, path, body, &a); err != nil {
		return "", err
	}
	if a.Result == "saved" {
		return a.UUID, nil
	}
	var why map[string]any
	_ = json.Unmarshal(a.Validations, &why)
	for field, v := range why {
		return "", opnRefusal(short(fmt.Sprintf("%v (%s)", v, field)))
	}
	return "", opnRefusal("")
}

func opnDelete(ctx context.Context, c *Client, path string) error {
	var a struct{ Result string }
	if err := opnPost(ctx, c, path, struct{}{}, &a); err != nil {
		return err
	}
	if a.Result != "deleted" {
		return opnRefusal("")
	}
	return nil
}

// opnUse puts to use what was saved on a page about interfaces.
func opnUse(ctx context.Context, c *Client, page string) error {
	var a struct{ Status string }
	if err := opnPost(ctx, c, "interfaces/"+page+"/reconfigure", struct{}{}, &a); err != nil {
		return err
	}
	if a.Status != "ok" {
		return errUnused
	}
	return nil
}
