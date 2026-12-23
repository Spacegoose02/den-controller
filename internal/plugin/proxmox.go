package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

var Proxmox = Kind{
	ID: "proxmox", Name: "Proxmox VE", Example: "https://192.168.1.20:8006",
	Setup: []string{
		"In Proxmox, open Datacenter → Permissions → Users and add a user such as den@pve.",
		"Under API Tokens, add a token for that user. Leave Privilege Separation on, and copy the secret: it is shown once.",
		"Under Permissions, add the role PVEAuditor on path / twice: once for the user and once for the token.",
	},
	Fields: []Field{
		{Name: "tokenId", Label: "Token ID", Help: "Looks like den@pve!controller"},
		{Name: "token", Label: "Token secret", Secret: true},
	},
	ReadOnly: proxmoxReadOnly,
	Fetch:    proxmoxFetch,
}

var proxmoxID = regexp.MustCompile(`^[^\s!=@]+@[^\s!=@]+![A-Za-z0-9._-]+$`)

func pveGet(ctx context.Context, c *Client, path string, out any) error {
	id, err := c.Secret("tokenId")
	if err != nil {
		return err
	}
	tok, err := c.Secret("token")
	if err != nil {
		return err
	}
	if !proxmoxID.MatchString(id) {
		return fmt.Errorf("the token ID should look like den@pve!controller")
	}
	b, err := c.Do(ctx, "GET", "/api2/json"+path, http.Header{"Authorization": {"PVEAPIToken=" + id + "=" + tok}}, nil)
	if err != nil {
		return err
	}
	w := struct{ Data any }{out}
	if err := json.Unmarshal(b, &w); err != nil {
		return fmt.Errorf("this doesn't look like a Proxmox server")
	}
	return nil
}

func proxmoxReadOnly(ctx context.Context, c *Client) error {
	var perms map[string]map[string]any
	if err := pveGet(ctx, c, "/access/permissions", &perms); err != nil {
		return err
	}
	extra := map[string]bool{}
	audit := false
	for _, privs := range perms {
		for p := range privs {
			// Every PVEAuditor privilege ends in Audit. Anything else changes something
			// or opens a console.
			if strings.HasSuffix(p, ".Audit") {
				audit = true
			} else {
				extra[p] = true
			}
		}
	}
	if len(extra) > 0 {
		var names []string
		for p := range extra {
			names = append(names, p)
		}
		sort.Strings(names)
		if len(names) > 4 {
			names = append(names[:4], fmt.Sprintf("%d more", len(names)-4))
		}
		return fmt.Errorf("%w: it has %s. Give the token only the PVEAuditor role", ErrTooPowerful, strings.Join(names, ", "))
	}
	if !audit {
		return fmt.Errorf("the token has no permissions yet: add the PVEAuditor role on path / for both the user and the token")
	}
	return nil
}

func ratio(used, total float64) float64 {
	if total <= 0 {
		return -1
	}
	return used / total * 100
}

func proxmoxFetch(ctx context.Context, c *Client) (*Snapshot, error) {
	var ver struct{ Version string }
	if err := pveGet(ctx, c, "/version", &ver); err != nil {
		return nil, err
	}
	var res []struct {
		Type, Name, Node, Status, Storage, PluginType string
		VMID                                          int
		CPU, MaxCPU, Mem, MaxMem, Disk, MaxDisk       float64
		Uptime                                        int64
		Shared, Template                              int
	}
	if err := pveGet(ctx, c, "/cluster/resources", &res); err != nil {
		return nil, err
	}
	s := &Snapshot{Version: ver.Version}
	shared := map[string]bool{}
	running, guests := 0, 0
	for _, r := range res {
		switch r.Type {
		case "node":
			n := Node{Name: r.Node, Online: r.Status == "online", CPU: r.CPU * 100, Memory: ratio(r.Mem, r.MaxMem), Uptime: r.Uptime}
			if !n.Online {
				n.CPU, n.Memory = -1, -1
				s.Bad("Node %s is offline", r.Node)
			}
			s.Nodes = append(s.Nodes, n)
		case "qemu", "lxc":
			if r.Template == 1 {
				continue
			}
			g := Guest{Name: r.Name, Kind: "vm", Node: r.Node, State: "stopped", Detail: fmt.Sprintf("ID %d", r.VMID)}
			if r.Type == "lxc" {
				g.Kind = "lxc"
			}
			guests++
			switch r.Status {
			case "running":
				g.State = "running"
				running++
			case "stopped":
			case "paused", "suspended":
				g.State = "paused"
			default:
				g.State, g.Detail = "problem", g.Detail+", "+r.Status
			}
			s.Guests = append(s.Guests, g)
		case "storage":
			if r.Shared == 1 {
				if shared[r.Storage] {
					continue
				}
				shared[r.Storage] = true
				r.Node = ""
			}
			st := Store{Name: r.Storage, Kind: "storage", Node: r.Node, Used: r.Disk, Total: r.MaxDisk, State: "ok", Detail: r.PluginType}
			label := "Storage " + r.Storage
			if r.Node != "" {
				label += " on " + r.Node
			}
			if r.Status != "" && r.Status != "available" {
				st.State = "bad"
				s.Bad("%s is %s", label, r.Status)
			}
			s.Full(label, r.Disk, r.MaxDisk)
			s.Stores = append(s.Stores, st)
		}
	}
	if len(s.Nodes) == 0 {
		return nil, fmt.Errorf("the token can't see any nodes: add the PVEAuditor role on path / for both the user and the token")
	}
	s.Summary = fmt.Sprintf("%d of %d guests running", running, guests)
	return s, nil
}
