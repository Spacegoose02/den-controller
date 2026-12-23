package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

func init() { Register(Proxmox) }

var Proxmox = Kind{
	ID: "proxmox", Name: "Proxmox VE", Example: "https://192.168.1.20:8006",
	Setup: []string{
		"In Proxmox, open Datacenter → Permissions → Users and add a user such as den@pve.",
		"Under API Tokens, add a token for that user. Leave Privilege Separation on, and copy the secret: it is shown once.",
		"Under Permissions, add the role PVEAuditor on path / twice: once for the user and once for the token.",
		"To also read the nodes' system logs, create a role with only Sys.Syslog and add it on path / in the same way, beside PVEAuditor.",
	},
	Fields: []Field{
		{Name: "tokenId", Label: "Token ID", Help: "Looks like den@pve!controller"},
		{Name: "token", Label: "Token secret", Secret: true},
	},
	Control: &Control{
		Setup: []string{
			"In Proxmox, open Datacenter → Permissions → Roles and create a role such as DenPower with only VM.PowerMgmt and VM.Audit.",
			"Under API Tokens, add a second token for the user you already made, such as den@pve!power. Leave Privilege Separation on, and copy the secret.",
			"Under Permissions, add the DenPower role on path /vms twice: once for the user and once for the new token.",
		},
		Fields: []Field{
			{Name: "tokenId", Label: "Token ID", Help: "Looks like den@pve!power"},
			{Name: "token", Label: "Token secret", Secret: true},
		},
		Check: proxmoxCheck,
		Act:   proxmoxAct,
	},
	Server:   true,
	ReadOnly: proxmoxReadOnly,
	Fetch:    proxmoxFetch,
	Disks:    proxmoxDisks,
	Updates:  proxmoxUpdates,
	Logs:     proxmoxLogs,
}

var proxmoxID = regexp.MustCompile(`^[^\s!=@]+@[^\s!=@]+![A-Za-z0-9._-]+$`)

func pveGet(ctx context.Context, c *Client, path string, out any) error {
	return pve(ctx, c, "GET", path, out)
}

func pve(ctx context.Context, c *Client, method, path string, out any) error {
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
	b, err := c.Do(ctx, method, "/api2/json"+path, http.Header{"Authorization": {"PVEAPIToken=" + id + "=" + tok}}, nil)
	if err != nil {
		return err
	}
	w := struct{ Data any }{out}
	if err := json.Unmarshal(b, &w); err != nil {
		return fmt.Errorf("this doesn't look like a Proxmox server")
	}
	return nil
}

// pvePrivs reports whether the token can look and which privileges it has
// beyond that. Every PVEAuditor privilege ends in Audit. Anything else changes
// something or opens a console.
func pvePrivs(ctx context.Context, c *Client) (audit bool, extra []string, err error) {
	var perms map[string]map[string]any
	if err := pveGet(ctx, c, "/access/permissions", &perms); err != nil {
		return false, nil, err
	}
	for _, privs := range perms {
		for p := range privs {
			if strings.HasSuffix(p, ".Audit") {
				audit = true
			} else if !slices.Contains(extra, p) {
				extra = append(extra, p)
			}
		}
	}
	slices.Sort(extra)
	return audit, extra, nil
}

func few(names []string) string {
	if len(names) > 4 {
		names = append(slices.Clone(names[:4]), fmt.Sprintf("%d more", len(names)-4))
	}
	return strings.Join(names, ", ")
}

const powerPriv = "VM.PowerMgmt"

func proxmoxCheck(ctx context.Context, c *Client) error {
	_, extra, err := pvePrivs(ctx, c)
	if err != nil {
		return err
	}
	if !slices.Contains(extra, powerPriv) {
		return fmt.Errorf("%w: it needs %s on path /vms, for both the user and the token", ErrReadOnly, powerPriv)
	}
	if extra = slices.DeleteFunc(extra, func(p string) bool { return p == powerPriv }); len(extra) > 0 {
		return fmt.Errorf("%w: it also has %s. Give the token only %s and VM.Audit", ErrTooMuch, few(extra), powerPriv)
	}
	return nil
}

var (
	pveGuest = regexp.MustCompile(`^([A-Za-z0-9-]+)/(qemu|lxc)/([0-9]+)$`)
	pveTask  = regexp.MustCompile(`^UPID:[A-Za-z0-9:@!._-]+$`)
)

// pveWait is the time between looks at a running task.
var pveWait = time.Second

func proxmoxAct(ctx context.Context, c *Client, id, action string) error {
	m := pveGuest.FindStringSubmatch(id)
	verb := map[string]string{Start: "start", Stop: "shutdown", Restart: "reboot"}[action]
	if m == nil || verb == "" {
		return errors.New("unknown guest or action")
	}
	var task string
	if err := pve(ctx, c, "POST", "/nodes/"+m[1]+"/"+m[2]+"/"+m[3]+"/status/"+verb, &task); err != nil {
		return err
	}
	if !pveTask.MatchString(task) {
		return errors.New("Proxmox didn't say whether it worked")
	}
	for {
		var st struct{ Status, ExitStatus string }
		if err := pveGet(ctx, c, "/nodes/"+m[1]+"/tasks/"+url.PathEscape(task)+"/status", &st); err != nil {
			return err
		}
		if st.Status == "stopped" {
			if st.ExitStatus != "OK" && !strings.HasPrefix(st.ExitStatus, "WARNINGS") {
				return fmt.Errorf("Proxmox said: %s", short(st.ExitStatus))
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("it is still running in Proxmox: check its task log")
		case <-time.After(pveWait):
		}
	}
}

func proxmoxReadOnly(ctx context.Context, c *Client) error {
	audit, extra, err := pvePrivs(ctx, c)
	if err != nil {
		return err
	}
	// Reading a node's system log is the one other thing that only looks.
	if extra = slices.DeleteFunc(extra, func(p string) bool { return p == syslogPriv }); len(extra) > 0 {
		return fmt.Errorf("%w: it has %s. Give the token only the PVEAuditor role", ErrTooPowerful, few(extra))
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
		CPU                                           *float64
		Mem, MaxMem, Disk, MaxDisk                    float64
		Uptime                                        int64
		Shared, Template                              int
	}
	if err := pveGet(ctx, c, "/cluster/resources", &res); err != nil {
		return nil, err
	}
	s := &Snapshot{Version: ver.Version}
	shared := map[string]bool{}
	running, guests := 0, 0
	var blind []string
	var noLoad error
	for _, r := range res {
		switch r.Type {
		case "node":
			n := Node{Name: r.Node, Online: r.Status == "online", CPU: -1, Memory: ratio(r.Mem, r.MaxMem), Uptime: r.Uptime}
			if r.CPU != nil && r.MaxMem > 0 {
				n.CPU = *r.CPU * 100
			}
			if !n.Online {
				n.CPU, n.Memory = -1, -1
				s.Report(AboutState, "bad", "Node %s is offline", r.Node)
			} else if n.Memory < 0 {
				// The cluster's list leaves the load out for some tokens and when
				// a node's statistics service is stuck. The node itself knows.
				if err := pveLoad(ctx, c, &n); err != nil {
					blind = append(blind, r.Node)
					noLoad = err
				}
			}
			s.Nodes = append(s.Nodes, n)
		case "qemu", "lxc":
			if r.Template == 1 {
				continue
			}
			g := Guest{ID: fmt.Sprintf("%s/%s/%d", r.Node, r.Type, r.VMID), Name: r.Name, Kind: "vm", Node: r.Node, State: "stopped", Detail: fmt.Sprintf("ID %d", r.VMID)}
			if r.Type == "lxc" {
				g.Kind = "lxc"
			}
			guests++
			switch r.Status {
			case "running":
				g.State = "running"
				running++
				g.Actions = can(r.Name, Stop, Restart)
			case "stopped":
				g.Actions = can(r.Name, Start)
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
				s.Report(AboutDisk, "bad", "%s is %s", label, r.Status)
			}
			s.Full(label, r.Disk, r.MaxDisk)
			s.Stores = append(s.Stores, st)
		}
	}
	if len(s.Nodes) == 0 {
		return nil, fmt.Errorf("the token can't see any nodes: add the PVEAuditor role on path / for both the user and the token")
	}
	if len(blind) > 0 {
		slices.Sort(blind)
		why := "They said: " + short(noLoad.Error()) + "."
		if errors.Is(noLoad, ErrAuth) {
			why = "The token needs Sys.Audit on path /nodes. In Proxmox, open Datacenter → Permissions and add the role PVEAuditor on path / with Propagate on, once for the user and once for the token."
		}
		s.Notes = append(s.Notes, "Couldn't read the CPU and memory of "+few(blind)+". "+why)
	}
	noZFS := ""
	for _, n := range s.Nodes {
		if !n.Online {
			continue
		}
		var pools []struct {
			Name, Health string
			Size, Alloc  float64
		}
		if err := pveGet(ctx, c, "/nodes/"+url.PathEscape(n.Name)+"/disks/zfs", &pools); err != nil {
			noZFS = err.Error()
			continue
		}
		for _, p := range pools {
			x := Store{Name: p.Name, Kind: "array", Node: n.Name, Used: p.Alloc, Total: p.Size, State: "ok", Detail: "ZFS pool"}
			if p.Health != "ONLINE" {
				x.State, x.Detail = "bad", "ZFS pool, "+strings.ToLower(p.Health)
				s.Report(AboutDisk, "bad", "ZFS pool %s on %s is %s", p.Name, n.Name, strings.ToLower(p.Health))
			}
			s.Stores = append(s.Stores, x)
		}
	}
	if noZFS != "" {
		s.Notes = append(s.Notes, "Couldn't read the health of ZFS pools: "+noZFS+".")
	}
	s.Notes = append(s.Notes, "Proxmox doesn't report temperatures.")
	s.Summary = fmt.Sprintf("%d of %d guests running", running, guests)
	return s, nil
}

// pveLoad asks a node for its own load.
func pveLoad(ctx context.Context, c *Client, n *Node) error {
	var st struct {
		CPU    *float64
		Memory struct{ Used, Total float64 }
		Uptime int64
	}
	if err := pveGet(ctx, c, "/nodes/"+url.PathEscape(n.Name)+"/status", &st); err != nil {
		return err
	}
	if st.CPU == nil || st.Memory.Total <= 0 {
		return errors.New("no load in the answer")
	}
	n.CPU, n.Memory, n.Uptime = *st.CPU*100, ratio(st.Memory.Used, st.Memory.Total), st.Uptime
	return nil
}

// proxmoxDisks reads each disk's SMART result. Proxmox runs smartctl for this,
// which wakes a sleeping disk.
func proxmoxDisks(ctx context.Context, c *Client, now *Snapshot) (*Snapshot, error) {
	s := &Snapshot{}
	for _, n := range now.Nodes {
		if !n.Online {
			continue
		}
		var disks []struct {
			DevPath, Model, Health string
			Size                   float64
			Wearout                any // percent of life left, or "N/A"
		}
		if err := pveGet(ctx, c, "/nodes/"+url.PathEscape(n.Name)+"/disks/list", &disks); err != nil {
			return nil, err
		}
		for _, d := range disks {
			x := Store{Name: strings.TrimPrefix(d.DevPath, "/dev/"), Kind: "disk", Node: n.Name, State: "ok", Detail: strings.TrimSpace(d.Model)}
			name := x.Name + " on " + n.Name
			switch h := strings.ToUpper(d.Health); {
			case strings.Contains(h, "FAIL"):
				x.State = "bad"
				s.Report(AboutDisk, "bad", "Disk %s is failing, says SMART. Back up what's on it and replace it", name)
			case h != "PASSED" && h != "OK":
				x.State = "idle"
				x.Detail = strings.TrimPrefix(x.Detail+", no SMART result", ", ")
			}
			if left, ok := d.Wearout.(float64); ok {
				x.Detail = strings.TrimPrefix(fmt.Sprintf("%s, %.0f%% of its life left", x.Detail, left), ", ")
				if left <= 10 {
					if x.State != "bad" {
						x.State = "warn"
					}
					s.Report(AboutDisk, "warn", "Disk %s has %.0f%% of its write life left", name, left)
				}
			}
			s.Stores = append(s.Stores, x)
		}
	}
	return s, nil
}
