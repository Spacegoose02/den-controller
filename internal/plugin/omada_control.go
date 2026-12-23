package plugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

func init() { blockKinds["omada"] = Blocker{List: omadaDevices, Set: omadaBlock} }

// Omada has a right of its own for clients. Turning a Wi-Fi network on or off
// needs the right to change every network setting, so that isn't here.
var omadaChanges = Control{
	Does: "block Wi-Fi devices and let them back in",
	Setup: []string{
		"In the Omada controller, choose Global View, then Account → Role, and press Add New Role.",
		"Call it den-control. Set Clients to Modify and everything else to View Only, or to Block where there is no View Only.",
		"Choose Settings → Platform Integration → Open API and press Add New App. If it asks for a type, choose Client, not API key. As the mode, choose Client credentials.",
		"As the role, choose den-control. Give it the same sites as the first app, and save.",
		"Press the eye icon next to the new app to see its client ID and client secret.",
	},
	Fields: omadaFields,
	Check:  omadaControl,
}

// omadaControl accepts an app that may change clients and nothing else.
func omadaControl(ctx context.Context, c *Client) error {
	sites, err := omadaSites(ctx, c)
	if omadaCode(err) == -1007 {
		return errors.New("this app can't see its sites: set the rest of its role to View Only")
	}
	if err != nil {
		return err
	}
	if len(sites) == 0 {
		return errors.New("this app can't see any sites: give it at least one in the Omada controller")
	}
	for _, p := range omadaProbes(sites) {
		if may, err := omadaMay(ctx, c, p); err != nil {
			return err
		} else if may {
			return fmt.Errorf("%w. In its role, set only Clients to Modify", ErrTooMuch)
		}
	}
	for _, x := range sites {
		if may, err := omadaMay(ctx, c, omadaClient(x.ID, omadaNobody)+"/block"); err != nil {
			return err
		} else if !may {
			return fmt.Errorf("%w. In its role, set Clients to Modify", ErrReadOnly)
		}
	}
	return nil
}

func omadaClient(site, mac string) string {
	return "/sites/" + url.PathEscape(site) + "/clients/" + url.PathEscape(mac)
}

// omadaRecent is how long a device stays on the list after it was last seen.
const omadaRecent = 30 * 24 * time.Hour

// omadaDevices lists the Wi-Fi devices. Omada could block wired ones too, but
// behind a cable are servers, and maybe the controller's own.
func omadaDevices(ctx context.Context, c *Client) ([]NetDevice, error) {
	sites, err := omadaSites(ctx, c)
	if err != nil {
		return nil, err
	}
	list := []NetDevice{}
	for _, site := range sites {
		base := "/sites/" + url.PathEscape(site.ID)
		type client struct {
			Name, HostName, MAC, IP, SSID string
			Wireless, BlockDisable        bool
			Block, Blocked                bool // the two lists use different names
			LastSeen                      int64
		}
		online, err := omadaPages[client](ctx, c, base+"/clients", 1000)
		if err != nil {
			return nil, fmt.Errorf("the devices at %s: %w", site.Name, err)
		}
		known, err := omadaPages[client](ctx, c, base+"/insight/clients", 1000)
		if err != nil {
			return nil, fmt.Errorf("the devices at %s: %w", site.Name, err)
		}
		at := map[string]int{} // in list, or -1 for a wired one
		for i, x := range append(online, known...) {
			mac := strings.ToUpper(x.MAC)
			blocked := x.Block || x.Blocked
			if j, ok := at[mac]; ok { // online too, which says more
				if j >= 0 {
					list[j].Blocked = list[j].Blocked || blocked
					if x.BlockDisable {
						list[j].Fixed = omadaFixed
					}
				}
				continue
			}
			at[mac] = -1
			on := i < len(online)
			seen := x.LastSeen / 1000
			if mac == "" || !blocked && (!x.Wireless || !on && time.Since(time.Unix(seen, 0)) > omadaRecent) {
				continue
			}
			d := NetDevice{ID: site.ID + "/" + mac, Name: cmp.Or(x.Name, x.HostName, mac), IP: x.IP, Network: x.SSID, Online: on, Seen: seen, Blocked: blocked}
			if len(sites) > 1 {
				d.Site = site.Name
			}
			if x.BlockDisable {
				d.Fixed = omadaFixed
			}
			at[mac] = len(list)
			list = append(list, d)
		}
	}
	slices.SortStableFunc(list, func(a, b NetDevice) int {
		return cmp.Or(yes(b.Blocked)-yes(a.Blocked), yes(b.Online)-yes(a.Online), cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)))
	})
	return list, nil
}

const omadaFixed = "Omada doesn't allow it"

func yes(b bool) int {
	if b {
		return 1
	}
	return 0
}

func omadaBlock(ctx context.Context, c *Client, id string, blocked bool) error {
	site, mac, _ := strings.Cut(id, "/")
	path, do := omadaClient(site, mac), "/unblock"
	if blocked {
		do = "/block"
	}
	err := omadaCall(ctx, c, "POST", path+do, nil, nil)
	if omadaCode(err) == -1007 {
		return fmt.Errorf("%w: its role may no longer change clients", ErrReadOnly)
	}
	if err != nil {
		return err
	}
	var now struct{ Blocked *bool }
	if err := omadaCall(ctx, c, "GET", path, nil, &now); err != nil {
		return fmt.Errorf("the Omada controller accepted it, but the controller couldn't look again: %w", err)
	}
	if now.Blocked == nil || *now.Blocked != blocked {
		return errors.New("the Omada controller accepted it, but it doesn't show")
	}
	return nil
}
