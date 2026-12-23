package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

func init() { Register(Unraid) }

var Unraid = Kind{
	ID: "unraid", Name: "Unraid", Example: "https://192.168.1.10",
	Setup: []string{
		"You need Unraid 7.2 or newer, or the Unraid Connect plugin on an older version.",
		"In Unraid, open Settings → Management Access → API Keys and create a key.",
		"Give it the Viewer role and no other permissions, then copy the key.",
	},
	Fields: []Field{{Name: "key", Label: "API key", Secret: true}},
	Control: &Control{
		Does: "start, stop, restart and update things",
		Setup: []string{
			"In Unraid, open Settings → Management Access → API Keys and create a second key.",
			"Give it the Viewer role. Under permissions, add only Update for Docker and for VMs. Add Update for Array too if the controller may start and stop the array.",
			"Unraid can't limit a key further, so this one could also pause containers, or start a parity check. The controller never does.",
		},
		Fields: []Field{{Name: "key", Label: "API key", Secret: true}},
		Check:  unraidCheck,
		Act:    unraidAct,
		Array:  &ArrayControl{Check: unraidArrayCheck, Act: unraidArray},

		Install:  unraidInstall,
		Installs: []string{"container"},

		InstallNote: "Unraid can't go back to the old version by itself, so have a backup of anything important.",
	},
	Server:   true,
	ReadOnly: unraidReadOnly,
	Fetch:    unraidFetch,
	Updates:  unraidUpdates,
	Logs:     unraidLogs,
}

// num reads numbers that Unraid sends as either JSON numbers or strings.
type num float64

func (n *num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "null" || s == "" {
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	*n = num(f)
	return err
}

func unraidQuery(ctx context.Context, c *Client, q string, out any) error {
	return unraidCall(ctx, c, q, nil, out)
}

func unraidCall(ctx context.Context, c *Client, q string, vars map[string]any, out any) error {
	key, err := c.Secret("key")
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{"query": q, "variables": vars})
	b, err := c.Do(ctx, "POST", "/graphql", http.Header{"X-Api-Key": {key}, "Content-Type": {"application/json"}}, bytes.NewReader(body))
	if err != nil {
		return err
	}
	var r struct {
		Data   json.RawMessage
		Errors []struct {
			Message    string
			Extensions struct{ Code string }
		}
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return errors.New("this doesn't look like an Unraid server with the API turned on")
	}
	if len(r.Errors) > 0 {
		m := r.Errors[0].Message
		if strings.HasPrefix(r.Errors[0].Extensions.Code, "UNAUTH") || strings.Contains(strings.ToLower(m), "api key") {
			return ErrAuth
		}
		if len(m) > 200 {
			m = m[:200]
		}
		return fmt.Errorf("Unraid said: %s", m)
	}
	return json.Unmarshal(r.Data, out)
}

type unraidRights struct {
	Me struct {
		Roles       []string
		Permissions []struct {
			Resource string
			Actions  []string
		}
	}
}

const unraidMe = `{me{roles permissions{resource actions}}}`

func unraidCheck(ctx context.Context, c *Client) error {
	var r unraidRights
	if err := unraidQuery(ctx, c, unraidMe, &r); err != nil {
		return err
	}
	for _, x := range r.Me.Roles {
		if x != "VIEWER" && x != "GUEST" {
			return fmt.Errorf("%w: it has the %s role. Use only the Viewer role, with Update for Docker, VMs and Array", ErrTooMuch, strings.ToLower(x))
		}
	}
	able := false
	for _, p := range r.Me.Permissions {
		for _, a := range p.Actions {
			a = strings.ToUpper(a)
			switch {
			case strings.HasPrefix(a, "READ"):
			case strings.HasPrefix(a, "UPDATE") && (p.Resource == "DOCKER" || p.Resource == "VMS"):
				able = true
			case strings.HasPrefix(a, "UPDATE") && p.Resource == "ARRAY":
			default:
				return fmt.Errorf("%w: it may also %s %s. Allow only Update for Docker, VMs and Array", ErrTooMuch,
					strings.ToLower(strings.ReplaceAll(a, "_", " ")), strings.ToLower(p.Resource))
			}
		}
	}
	if !able {
		return fmt.Errorf("%w: allow Update for Docker and VMs", ErrReadOnly)
	}
	return nil
}

func unraidAct(ctx context.Context, c *Client, id, action string) error {
	kind, id, _ := strings.Cut(id, "/")
	if id == "" || action != Start && action != Stop && action != Restart {
		return errors.New("unknown guest or action")
	}
	run := func(q string) error {
		var r struct{ VM map[string]bool }
		if err := unraidCall(ctx, c, "mutation($id:PrefixedID!){"+q+"}", map[string]any{"id": id}, &r); err != nil {
			return err
		}
		for _, ok := range r.VM {
			if !ok {
				return errors.New("Unraid said it didn't work")
			}
		}
		return nil
	}
	switch kind {
	case "vm":
		if action == Restart {
			action = "reboot"
		}
		return run("vm{" + action + "(id:$id)}")
	case "container":
		err := run("docker{" + action + "(id:$id){id}}")
		// Older versions can't restart a container in one step.
		if action == Restart && err != nil && strings.Contains(err.Error(), "Cannot query field") {
			if err = run("docker{stop(id:$id){id}}"); err == nil {
				err = run("docker{start(id:$id){id}}")
			}
		}
		return err
	}
	return errors.New("unknown guest")
}

func unraidArrayCheck(ctx context.Context, c *Client) error {
	var r unraidRights
	if err := unraidQuery(ctx, c, unraidMe, &r); err != nil {
		return err
	}
	for _, p := range r.Me.Permissions {
		for _, a := range p.Actions {
			if p.Resource == "ARRAY" && strings.HasPrefix(strings.ToUpper(a), "UPDATE") {
				return nil
			}
		}
	}
	return ErrNoArray
}

func unraidArray(ctx context.Context, c *Client, action string) error {
	want := map[string]string{Start: "START", Stop: "STOP"}[action]
	if want == "" {
		return errors.New("unknown action")
	}
	var r any
	err := unraidCall(ctx, c, "mutation{array{setState(input:{desiredState:"+want+"}){state}}}", nil, &r)
	if err == nil || errors.Is(err, ErrAuth) || strings.HasPrefix(err.Error(), "Unraid said") {
		return err
	}
	// Stopping can take longer than Unraid's web server waits for its own API.
	return fmt.Errorf("%w (%v)", ErrUnsure, err)
}

// How long to look for the new container after Unraid's answer was lost, for
// example because a download outlasted a proxy's patience.
var unraidLook, unraidGap = 15 * time.Minute, 5 * time.Second

// unraidInstall updates a container the way Unraid's own Docker page does.
func unraidInstall(ctx context.Context, c *Client, id string) error {
	kind, id, _ := strings.Cut(id, "/")
	if kind != "container" || id == "" {
		return errors.New("unknown container")
	}
	list := func() (map[string]string, error) { // IDs by name
		var r struct {
			Docker struct {
				Containers []struct {
					ID    string
					Names []string
				}
			}
		}
		if err := unraidQuery(ctx, c, `{docker{containers{id names}}}`, &r); err != nil {
			return nil, err
		}
		out := map[string]string{}
		for _, x := range r.Docker.Containers {
			if len(x.Names) > 0 {
				out[x.Names[0]] = x.ID
			}
		}
		return out, nil
	}
	have, err := list()
	if err != nil {
		return err
	}
	name := ""
	for n, x := range have {
		if x == id {
			name = n
		}
	}
	if name == "" {
		return errors.New("this container isn't there any more. Check for updates again")
	}
	var r struct {
		Docker struct{ UpdateContainer struct{ ID string } }
	}
	err = unraidCall(ctx, c, "mutation($id:PrefixedID!){docker{updateContainer(id:$id){id}}}", map[string]any{"id": id}, &r)
	switch {
	case err == nil && r.Docker.UpdateContainer.ID != id:
		return nil
	case err == nil:
		// Unraid's script reports success even when a download fails, but an
		// update always makes a new container.
		return errors.New("Unraid kept the old container, so the update wasn't installed. Try it on Unraid's Docker page to see why")
	case strings.Contains(err.Error(), "Cannot query field"):
		return errors.New("this version of Unraid can't update containers from outside. Update Unraid first")
	case errors.Is(err, ErrAuth) || strings.HasPrefix(err.Error(), "Unraid said"):
		return err
	}
	for end := time.Now().Add(unraidLook); time.Now().Before(end); {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(unraidGap):
		}
		if now, e := list(); e == nil && now[name] != "" && now[name] != id {
			return nil
		}
	}
	return fmt.Errorf("the controller lost track of this update (%w). Look at it on Unraid's Docker page", err)
}

func unraidReadOnly(ctx context.Context, c *Client) error {
	var r unraidRights
	if err := unraidQuery(ctx, c, unraidMe, &r); err != nil {
		if errors.Is(err, ErrAuth) {
			return err
		}
		return ErrUnverified
	}
	for _, x := range r.Me.Roles {
		if x != "VIEWER" && x != "GUEST" {
			return fmt.Errorf("%w: it has the %s role. Make a key with only the Viewer role", ErrTooPowerful, strings.ToLower(x))
		}
	}
	for _, p := range r.Me.Permissions {
		for _, a := range p.Actions {
			if !strings.HasPrefix(strings.ToUpper(a), "READ") {
				return fmt.Errorf("%w: it may %s %s. Make a key with only the Viewer role", ErrTooPowerful,
					strings.ToLower(strings.ReplaceAll(a, "_", " ")), strings.ToLower(p.Resource))
			}
		}
	}
	if len(r.Me.Roles) == 0 && len(r.Me.Permissions) == 0 {
		return ErrUnverified
	}
	return nil
}

type unraidDisk struct {
	Name, Status, Color string
	Temp, Warning       int
	Critical            int
	NumErrors           num
	FsSize, FsUsed      num
	Size                num
	IsSpinning          *bool
}

type unraidAlert struct{ Title, Subject, Description string }

// smart adds an issue for each of Unraid's own SMART notices.
func (s *Snapshot) smart(list []unraidAlert, level string) {
	for _, n := range list {
		if !strings.Contains(strings.ToUpper(n.Title+" "+n.Subject), "SMART") {
			continue
		}
		// Such as "Unraid Disk 1 SMART health [197]" and "Warning [TOWER] - current pending sector is 2".
		text := n.Subject
		if _, after, ok := strings.Cut(text, "] - "); ok {
			text = after
		}
		text = short(strings.TrimPrefix(n.Title, "Unraid ") + ": " + text)
		i := Issue{Level: level, About: AboutDisk, Key: "smart|" + n.Title, Text: text}
		if !slices.ContainsFunc(s.Issues, func(x Issue) bool { return x.Key == i.Key }) {
			s.Issues = append(s.Issues, i)
		}
	}
}

type unraidSensor struct {
	Name, Type string
	Current    struct {
		Value float64
		Unit  string
	}
}

// unraidCPU picks the processor's temperature in °C, or 0. Unraid labels only
// Intel's package sensor, so AMD's is found by its name.
func unraidCPU(list []unraidSensor) int {
	pick := func(is func(unraidSensor) bool) (top float64) {
		for _, x := range list {
			v := x.Current.Value
			switch x.Current.Unit {
			case "FAHRENHEIT":
				v = (v - 32) / 1.8
			case "KELVIN":
				v -= 273.15
			case "RANKINE":
				v = v/1.8 - 273.15
			}
			// Unconnected sensors show nonsense such as 127 or -40.
			if is(x) && v < 125 {
				top = max(top, v)
			}
		}
		return top
	}
	for _, is := range []func(unraidSensor) bool{
		func(x unraidSensor) bool { return x.Type == "CPU_PACKAGE" },
		func(x unraidSensor) bool { return strings.Contains(x.Name, "Tctl") || strings.Contains(x.Name, "Tdie") },
		func(x unraidSensor) bool { return x.Type == "CPU_CORE" },
	} {
		if t := pick(is); t > 0 {
			return int(math.Round(t))
		}
	}
	return 0
}

// apiAtLeast compares a version such as 4.37.6 or 4.38.0+abc.
func apiAtLeast(v string, want ...int) bool {
	parts := strings.FieldsFunc(v, func(r rune) bool { return r == '.' || r == '+' || r == '-' })
	for i, w := range want {
		if i >= len(parts) {
			return false
		}
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < w {
			return false
		} else if n > w {
			return true
		}
	}
	return true
}

// unraidUPS splits a status into apcupsd's words. Unraid passes on what apcupsd
// says, but its API describes "On Battery" and the like, so both are read. On
// its own, "Low Battery" doesn't say that the power is out.
func unraidUPS(status string) []string {
	return strings.Fields(strings.NewReplacer(",", " ", "ON BATTERY", "ONBATT", "LOW BATTERY", "LOWBATT", "REPLACE BATTERY", "REPLACEBATT").Replace(strings.ToUpper(status)))
}

func unraidFetch(ctx context.Context, c *Client) (*Snapshot, error) {
	s := &Snapshot{}
	var info struct {
		Info struct {
			OS       struct{ Hostname, Uptime string }
			Versions struct{ Core struct{ Unraid, API string } }
		}
	}
	// This one has to work. The rest are asked separately, so a feature that is
	// off or unknown to this version doesn't hide everything else.
	if err := unraidQuery(ctx, c, `{info{os{hostname uptime} versions{core{unraid api}}}}`, &info); err != nil {
		return nil, err
	}
	s.Version = info.Info.Versions.Core.Unraid
	n := Node{Name: info.Info.OS.Hostname, Online: true, CPU: -1, Memory: -1}
	if t, err := time.Parse(time.RFC3339, info.Info.OS.Uptime); err == nil {
		n.Uptime = int64(time.Since(t).Seconds())
	}
	var missing []string

	var met struct {
		Metrics struct {
			CPU, Memory *struct{ PercentTotal float64 }
		}
	}
	if err := unraidQuery(ctx, c, `{metrics{cpu{percentTotal} memory{percentTotal}}}`, &met); err != nil {
		missing = append(missing, "load")
	} else {
		if met.Metrics.CPU != nil {
			n.CPU = met.Metrics.CPU.PercentTotal
		}
		if met.Metrics.Memory != nil {
			n.Memory = met.Metrics.Memory.PercentTotal
		}
	}

	if apiAtLeast(info.Info.Versions.Core.API, 4, 37, 6) {
		var heat struct {
			Metrics struct {
				Temperature *struct{ Sensors []unraidSensor }
			}
		}
		if unraidQuery(ctx, c, `{metrics{temperature{sensors{name type current{value unit}}}}}`, &heat) == nil && heat.Metrics.Temperature != nil {
			n.Temp = unraidCPU(heat.Metrics.Temperature.Sensors)
			s.Hot("The processor", n.Temp, cpuWarm, cpuHot)
		}
	} else {
		s.Notes = append(s.Notes, "The processor's temperature needs Unraid API 4.37.6 or newer. Reading it from an older one can keep disks from sleeping.")
	}

	var arr struct {
		Array struct {
			State                   string
			Capacity                struct{ Kilobytes struct{ Used, Total num } }
			Parities, Disks, Caches []unraidDisk
			ParityCheckStatus       struct {
				Running  bool
				Progress int
			}
		}
	}
	const disk = `{name status color temp warning critical numErrors fsSize fsUsed size isSpinning}`
	state := ""
	if err := unraidQuery(ctx, c, `{array{state capacity{kilobytes{used total}} parityCheckStatus{running progress} parities`+disk+` disks`+disk+` caches`+disk+`}}`, &arr); err != nil {
		missing = append(missing, "the array")
	} else {
		a := arr.Array
		state = "Array " + strings.ToLower(strings.ReplaceAll(a.State, "_", " "))
		as := "ok"
		s.Array = &Array{State: "other"}
		switch a.State {
		case "STARTED":
			s.Array.State = "started"
		case "STOPPED":
			s.Array.State = "stopped"
			as = "idle"
			s.Warn("The array is stopped")
		default:
			as = "bad"
			s.Report(AboutDisk, "bad", "The array reports: %s", strings.ToLower(strings.ReplaceAll(a.State, "_", " ")))
		}
		if a.ParityCheckStatus.Running {
			state += fmt.Sprintf(", parity check %d%%", a.ParityCheckStatus.Progress)
			s.Array.Busy = fmt.Sprintf("a parity check or disk rebuild (%d%%)", a.ParityCheckStatus.Progress)
		}
		used, total := float64(a.Capacity.Kilobytes.Used)*1024, float64(a.Capacity.Kilobytes.Total)*1024
		s.Stores = append(s.Stores, Store{Name: "Array", Kind: "array", Used: used, Total: total, State: as})
		s.Full("The array", used, total)
		add := func(kind string, ds []unraidDisk) {
			for _, d := range ds {
				if d.Status == "DISK_NP" { // an empty slot
					continue
				}
				x := Store{Name: d.Name, Kind: kind, Used: float64(d.FsUsed) * 1024, Total: float64(d.FsSize) * 1024, Temp: d.Temp, State: "ok"}
				if d.IsSpinning != nil && !*d.IsSpinning {
					x.State, x.Detail = "idle", "spun down"
				}
				hot, crit := d.Warning, d.Critical
				if hot <= 0 {
					hot = 50
				}
				if crit <= 0 {
					crit = 60
				}
				if l := s.Hot("Disk "+d.Name, d.Temp, hot, crit); l != "" {
					x.State = l
				}
				if d.NumErrors > 0 {
					x.State, x.Detail = "bad", fmt.Sprintf("%.0f errors", float64(d.NumErrors))
					s.Report(AboutDisk, "bad", "Disk %s has %.0f errors", d.Name, float64(d.NumErrors))
				}
				if d.Status != "" && d.Status != "DISK_OK" {
					x.State, x.Detail = "bad", strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(d.Status, "DISK_"), "_", " "))
					s.Report(AboutDisk, "bad", "Disk %s has a problem (%s)", d.Name, x.Detail)
				}
				s.Stores = append(s.Stores, x)
			}
		}
		add("parity", a.Parities)
		add("disk", a.Disks)
		add("cache", a.Caches)
	}

	var dk struct {
		Docker struct {
			Containers []struct {
				ID                string
				Names             []string
				State, Status     string
				IsUpdateAvailable *bool
			}
		}
	}
	err := unraidQuery(ctx, c, `{docker{containers{id names state status isUpdateAvailable}}}`, &dk)
	if err != nil {
		err = unraidQuery(ctx, c, `{docker{containers{id names state status}}}`, &dk)
	}
	if err != nil {
		missing = append(missing, "containers")
	}
	for _, x := range dk.Docker.Containers {
		g := Guest{Kind: "container", State: "stopped", Detail: x.Status, Update: x.IsUpdateAvailable != nil && *x.IsUpdateAvailable}
		if len(x.Names) > 0 {
			g.Name = strings.TrimPrefix(x.Names[0], "/")
		}
		g.ID, g.Actions = "container/"+x.ID, can(g.Name, Start)
		switch x.State {
		case "RUNNING":
			g.State, g.Actions = "running", can(g.Name, Stop, Restart)
			if strings.Contains(x.Status, "(unhealthy)") {
				g.State = "problem"
				s.Report(AboutGuest, "warn", "Container %s is unhealthy", g.Name)
			}
		case "PAUSED":
			g.State, g.Actions = "paused", nil
		}
		s.Guests = append(s.Guests, g)
	}

	var vms struct {
		VMs struct {
			Domain []struct{ ID, Name, State string }
		}
	}
	// VMs are often turned off in Unraid, so no answer here isn't a problem.
	if unraidQuery(ctx, c, `{vms{domain{id name state}}}`, &vms) == nil {
		for _, v := range vms.VMs.Domain {
			g := Guest{ID: "vm/" + v.ID, Name: v.Name, Kind: "vm", State: "stopped", Actions: can(v.Name, Start)}
			switch v.State {
			case "RUNNING", "IDLE":
				g.State, g.Actions = "running", can(v.Name, Stop, Restart)
			case "PAUSED", "PMSUSPENDED":
				g.State, g.Actions = "paused", nil
			case "CRASHED":
				g.State = "problem"
				s.Report(AboutGuest, "bad", "VM %s crashed", v.Name)
			}
			s.Guests = append(s.Guests, g)
		}
	}

	// Unraid checks SMART itself, without waking disks, and leaves a notice when
	// a value gets worse. Archiving the notice in Unraid clears the issue here.
	var notices struct {
		Notifications struct{ List []unraidAlert }
	}
	for _, level := range []string{"ALERT", "WARNING"} {
		if err := unraidQuery(ctx, c, `{notifications{list(filter:{type:UNREAD,importance:`+level+`,offset:0,limit:100}){title subject description}}}`, &notices); err != nil {
			s.Notes = append(s.Notes, "Unraid didn't return its notifications, so SMART warnings from its own disk checks aren't shown.")
			break
		}
		s.smart(notices.Notifications.List, map[string]string{"ALERT": "bad", "WARNING": "warn"}[level])
	}

	var ups struct {
		UPSDevices []struct {
			ID, Name, Status string
			Battery          struct{ ChargeLevel, EstimatedRuntime num }
			Power            struct{ LoadPercentage num }
		}
	}
	// Most servers have no UPS, and older versions can't say, so no answer isn't a problem.
	if unraidQuery(ctx, c, `{upsDevices{id name status battery{chargeLevel estimatedRuntime} power{loadPercentage}}}`, &ups) == nil {
		for _, u := range ups.UPSDevices {
			words := unraidUPS(u.Status)
			charge := float64(u.Battery.ChargeLevel)
			s.addUPS(UPS{ID: "ups/" + u.ID, Name: u.Name, State: upsState(words, charge), Charge: charge,
				Runtime: int64(u.Battery.EstimatedRuntime), Load: float64(u.Power.LoadPercentage), Detail: u.Status}, words)
		}
	}
	if len(missing) > 0 {
		s.Warn("Unraid didn't return %s: check the key's permissions", strings.Join(missing, ", "))
	}
	s.Nodes = []Node{n}
	s.Summary = strings.TrimPrefix(state+", "+s.count("container", "containers"), ", ")
	return s, nil
}
