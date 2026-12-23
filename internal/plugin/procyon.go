package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Procyon is reached through its endpoint for AI agents, the only one that
// takes access tokens today.
func init() { Register(Procyon) }

var Procyon = Kind{
	ID: "procyon", Name: "Procyon", Example: "https://192.168.1.30",
	Setup: []string{
		"In Procyon, open Settings → AI agents.",
		"Create a token named after this controller. Keep it read-only, and choose how long it lasts.",
		"Copy the token: Procyon shows it once.",
	},
	Fields: []Field{{Name: "token", Label: "Access token", Help: "Starts with procyon_", Secret: true}},
	Control: &Control{
		Does: "start, stop, restart and update things",
		Setup: []string{
			"In Procyon, open Settings → AI agents.",
			"Create a second token with the access \"Start, stop and update\". Choose \"Start and stop\" if you don't want to install updates from here.",
			"If neither is there, update Procyon first.",
			"Copy the token: Procyon shows it once.",
		},
		Fields: []Field{{Name: "token", Label: "Access token", Help: "Starts with procyon_", Secret: true}},
		Check:  procyonCheck,
		Act:    procyonAct,

		Install:  procyonInstall,
		Installs: []string{"app"},

		InstallNote: "Procyon checks that it works afterwards, and goes back to the old version if it doesn't.",
	},
	Server:   true,
	ReadOnly: procyonReadOnly,
	Fetch:    procyonFetch,
	Updates:  procyonUpdates,
	Logs:     procyonLogs,
}

func procyonRPC(ctx context.Context, c *Client, method string, params, out any) error {
	tok, err := c.Secret("token")
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	b, err := c.Do(ctx, "POST", "/api/mcp", http.Header{
		"Authorization": {"Bearer " + tok}, "Content-Type": {"application/json"}, "Accept": {"application/json, text/event-stream"},
	}, bytes.NewReader(body))
	if err != nil {
		return err
	}
	type answer struct {
		ID     json.RawMessage
		Result json.RawMessage
		Error  *struct{ Message string }
	}
	var r answer
	if json.Unmarshal(b, &r) != nil {
		// A slow answer comes as an event stream: progress first, the result last.
		found := false
		for _, line := range strings.Split(string(b), "\n") {
			d, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "data:")
			var x answer
			if ok && json.Unmarshal([]byte(d), &x) == nil && (x.Result != nil || x.Error != nil) {
				r, found = x, true
			}
		}
		if !found {
			return errors.New("this doesn't look like a Procyon server, or its version has no AI agents page")
		}
	}
	if r.Error != nil {
		return fmt.Errorf("Procyon said: %s", r.Error.Message)
	}
	return json.Unmarshal(r.Result, out)
}

func procyonCall(ctx context.Context, c *Client, name string, args map[string]any) (string, error) {
	var r struct {
		Content []struct{ Text string }
		IsError bool
	}
	if err := procyonRPC(ctx, c, "tools/call", map[string]any{"name": name, "arguments": args}, &r); err != nil {
		return "", err
	}
	if len(r.Content) == 0 {
		return "", errors.New("Procyon sent an empty answer")
	}
	if r.IsError {
		return "", fmt.Errorf("Procyon said: %s", short(r.Content[0].Text))
	}
	return r.Content[0].Text, nil
}

func procyonTool(ctx context.Context, c *Client, name string, out any) error {
	text, err := procyonCall(ctx, c, name, map[string]any{})
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(text), out)
}

// procyonActs maps our actions to the ones Procyon's tools take. It is also
// the most a control token may be allowed to do.
var procyonActs = map[string]map[string]string{
	"app_action": {Start: "start", Stop: "stop", Restart: "restart"},
	"vms_action": {Start: "start", Stop: "shutdown", Restart: "reboot"},
}

func procyonAct(ctx context.Context, c *Client, id, action string) error {
	kind, name, _ := strings.Cut(id, "/")
	tool := map[string]string{"app": "app_action", "vm": "vms_action"}[kind]
	verb := procyonActs[tool][action]
	if name == "" || verb == "" {
		return errors.New("unknown guest or action")
	}
	_, err := procyonCall(ctx, c, tool, map[string]any{"name": name, "action": verb})
	return err
}

const procyonUpdate = "updates_update"

// procyonInstall updates an app. Procyon checks the app's health afterwards
// and goes back to the old version by itself if that fails.
func procyonInstall(ctx context.Context, c *Client, id string) error {
	kind, name, _ := strings.Cut(id, "/")
	if kind != "app" || name == "" {
		return errors.New("unknown app")
	}
	var r procyonTools
	if err := procyonRPC(ctx, c, "tools/list", map[string]any{}, &r); err != nil {
		return err
	}
	if !slices.ContainsFunc(r.Tools, func(t procyonToolInfo) bool { return t.Name == procyonUpdate }) {
		return errors.New("this system's token can only start and stop things. Under Controls, replace it with one that has the access \"Start, stop and update\"")
	}
	text, err := procyonCall(ctx, c, procyonUpdate, map[string]any{"app": name})
	if err != nil {
		return err
	}
	var res struct{ Outcome, Text string }
	if json.Unmarshal([]byte(text), &res) != nil {
		return errors.New("Procyon sent an answer the controller doesn't understand")
	}
	if res.Outcome != "updated" && res.Outcome != "current" {
		return fmt.Errorf("Procyon said: %s", short(res.Text))
	}
	return nil
}

type procyonToolInfo struct {
	Name        string
	Annotations struct{ ReadOnlyHint *bool }
	InputSchema struct {
		Properties struct{ Action struct{ Enum []string } }
	}
}

type procyonTools struct {
	Tools []procyonToolInfo
}

func procyonCheck(ctx context.Context, c *Client) error {
	var r procyonTools
	if err := procyonRPC(ctx, c, "tools/list", map[string]any{}, &r); err != nil {
		return err
	}
	able := false
	for _, t := range r.Tools {
		if t.Annotations.ReadOnlyHint != nil && *t.Annotations.ReadOnlyHint {
			continue
		}
		if t.Name == procyonUpdate {
			continue // only useful next to app_action, which has to be there too
		}
		acts := t.InputSchema.Properties.Action.Enum
		for _, a := range acts {
			if !slices.Contains(slices.Collect(maps.Values(procyonActs[t.Name])), a) {
				acts = nil
				break
			}
		}
		if len(acts) == 0 {
			return fmt.Errorf("%w: it is a full-access token. Make one with the access \"Start, stop and update\"", ErrTooMuch)
		}
		able = true
	}
	if !able {
		return fmt.Errorf("%w: it is a read-only token. Make one with the access \"Start, stop and update\"", ErrReadOnly)
	}
	return nil
}

func procyonReadOnly(ctx context.Context, c *Client) error {
	var r procyonTools
	if err := procyonRPC(ctx, c, "tools/list", map[string]any{}, &r); err != nil {
		return err
	}
	if len(r.Tools) == 0 {
		return ErrUnverified
	}
	for _, t := range r.Tools {
		if t.Annotations.ReadOnlyHint == nil || !*t.Annotations.ReadOnlyHint {
			return fmt.Errorf("%w: it is not a read-only token. Make one with the access \"Read-only\"", ErrTooPowerful)
		}
	}
	return nil
}

var inParens = regexp.MustCompile(`\(([\d.]+)%\)`)

func percent(s string) float64 {
	if m := inParens.FindStringSubmatch(s); m != nil {
		s = m[1]
	}
	f, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
	if err != nil {
		return -1
	}
	return f
}

type procyonUsage struct{ Size, Used float64 }
type procyonMember struct {
	Name    string
	Missing bool
	Usage   *procyonUsage
	Health  *procyonHealth
}
type procyonHealth struct {
	Status   string
	Temp     int
	Warnings []string
}

func procyonFetch(ctx context.Context, c *Client) (*Snapshot, error) {
	s := &Snapshot{}
	var sys struct{ Hostname, DockerError string }
	if err := procyonTool(ctx, c, "system_info", &sys); err != nil {
		return nil, err
	}
	var hello struct{ ServerInfo struct{ Version string } }
	if procyonRPC(ctx, c, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "den-controller", "version": "1"}}, &hello) == nil {
		s.Version = hello.ServerInfo.Version
	}
	n := Node{Name: sys.Hostname, Online: true, CPU: -1, Memory: -1}
	var missing []string

	var now struct{ CPU, Memory string }
	if err := procyonTool(ctx, c, "monitor_now", &now); err != nil {
		missing = append(missing, "load")
	} else {
		n.CPU, n.Memory = percent(now.CPU), percent(now.Memory)
		n.Note = now.Memory
	}

	var apps []struct{ Name, Title, State, Status string }
	if err := procyonTool(ctx, c, "list_apps", &apps); err != nil {
		missing = append(missing, "apps")
	}
	for _, a := range apps {
		g := Guest{ID: "app/" + a.Name, Name: a.Title, Kind: "app", Detail: a.Status}
		if g.Name == "" {
			g.Name = a.Name
		}
		switch a.State {
		case "running":
			g.State, g.Actions = "running", can(a.Name, Stop, Restart)
		case "paused":
			g.State = "paused"
		case "partial", "restarting", "dead", "unhealthy":
			g.State, g.Actions = "problem", can(a.Name, Start, Stop, Restart)
		default:
			g.State, g.Actions = "stopped", can(a.Name, Start)
		}
		s.Guests = append(s.Guests, g)
	}

	var vms struct {
		VMs []struct{ Name, State string }
	}
	// Many servers have no VM support, so no answer here isn't a problem.
	if procyonTool(ctx, c, "vms_list", &vms) == nil {
		for _, v := range vms.VMs {
			g := Guest{ID: "vm/" + v.Name, Name: v.Name, Kind: "vm", State: "stopped", Detail: v.State}
			switch v.State {
			case "running", "idle":
				g.State, g.Actions = "running", can(v.Name, Stop, Restart)
			case "shut off", "not defined":
				g.Actions = can(v.Name, Start)
			case "crashed":
				g.State, g.Actions = "problem", can(v.Name, Start)
				s.Report(AboutGuest, "bad", "VM %s crashed", v.Name)
			case "paused", "pmsuspended":
				g.State = "paused"
			}
			s.Guests = append(s.Guests, g)
		}
	}

	var pool struct {
		Mounted      bool
		Usage        *procyonUsage
		Data, Parity []procyonMember
	}
	inPool := false
	if err := procyonTool(ctx, c, "storage_pool", &pool); err != nil {
		missing = append(missing, "the storage pool")
	} else if inPool = len(pool.Data) > 0; inPool {
		x := Store{Name: "Pool", Kind: "array", State: "ok"}
		if pool.Usage != nil {
			x.Used, x.Total = pool.Usage.Used, pool.Usage.Size
		}
		if !pool.Mounted {
			x.State, x.Detail = "bad", "not mounted"
		}
		s.Stores = append(s.Stores, x)
		add := func(kind string, ds []procyonMember) {
			for _, d := range ds {
				x := Store{Name: d.Name, Kind: kind, State: "ok"}
				if d.Usage != nil {
					x.Used, x.Total = d.Usage.Used, d.Usage.Size
				}
				health(&x, d.Health)
				if d.Missing {
					x.State, x.Detail = "bad", "missing"
				}
				s.Stores = append(s.Stores, x)
			}
		}
		add("parity", pool.Parity)
		add("disk", pool.Data)
	}
	if !inPool {
		var found struct {
			Disks []struct {
				Name, Kind string
				Partitions []struct{ Usage *procyonUsage }
				Smart      *procyonHealth
			}
		}
		if err := procyonTool(ctx, c, "storage_disks", &found); err != nil {
			missing = append(missing, "disks")
		}
		for _, d := range found.Disks {
			x := Store{Name: d.Name, Kind: "disk", State: "ok"}
			for _, p := range d.Partitions {
				if p.Usage != nil {
					x.Used += p.Usage.Used
					x.Total += p.Usage.Size
				}
			}
			health(&x, d.Smart)
			s.Stores = append(s.Stores, x)
		}
	}

	// Procyon's own Doctor already checks disks, space, backups and more, so
	// its findings are used instead of judging the same things twice.
	var doc struct {
		Results []struct{ ID, Title, Status, Summary, Dismissed string }
	}
	if err := procyonTool(ctx, c, "doctor_check", &doc); err != nil {
		missing = append(missing, "health checks")
		if sys.DockerError != "" {
			s.Bad("Docker isn't working on this server")
		}
	}
	for _, r := range doc.Results {
		text := r.Title
		if r.Summary != "" {
			text += ": " + r.Summary
		}
		i := Issue{Level: "warn", Text: text, About: procyonAbout(r.ID), Key: "doctor|" + r.ID + r.Title}
		if r.Status == "fail" {
			i.Level = "bad"
		}
		if r.Dismissed == "" && (r.Status == "fail" || r.Status == "warn") {
			s.Issues = append(s.Issues, i)
		}
	}

	var ups struct {
		Mode, Error, Model         string
		ChargePercent, LoadPercent *float64
		RuntimeSeconds             int64
		Flags                      []string
	}
	if procyonTool(ctx, c, "ups_status", &ups) == nil && ups.Mode != "" {
		u := UPS{ID: "ups/" + ups.Mode, Name: ups.Model, Charge: -1, Load: -1, Runtime: max(ups.RuntimeSeconds, 0), Detail: strings.Join(ups.Flags, " ")}
		if u.Name == "" {
			u.Name = "UPS"
		}
		if ups.ChargePercent != nil {
			u.Charge = *ups.ChargePercent
		}
		if ups.LoadPercent != nil {
			u.Load = *ups.LoadPercent
		}
		u.State = upsState(ups.Flags, u.Charge)
		if ups.Error != "" {
			// Procyon still shows its last reading, which may no longer be true.
			u.State, u.Detail, ups.Flags = UPSUnknown, short(ups.Error), nil
		}
		s.addUPS(u, ups.Flags)
	}
	if len(missing) > 0 {
		s.Warn("Procyon didn't return %s", strings.Join(missing, ", "))
	}
	s.Notes = append(s.Notes, "Procyon doesn't report the processor's temperature.")
	s.Nodes = []Node{n}
	s.Summary = s.count("app", "apps")
	return s, nil
}

// procyonAbout sorts the Doctor's findings by the start of their IDs.
func procyonAbout(id string) string {
	id, _, _ = strings.Cut(id, ":")
	switch id {
	case "smart", "pool", "pool-disks", "pool-rebuild", "parity":
		return AboutDisk
	case "disk-space":
		return AboutSpace
	case "ups":
		return AboutUPS
	case "app":
		return AboutGuest
	}
	return AboutOther
}

func health(x *Store, h *procyonHealth) {
	if h == nil {
		return
	}
	x.Temp = h.Temp
	switch h.Status {
	case "warning":
		x.State = "warn"
	case "failing":
		x.State = "bad"
	case "standby":
		x.State, x.Detail = "idle", "spun down"
	}
	if len(h.Warnings) > 0 {
		x.Detail = h.Warnings[0]
	}
}
