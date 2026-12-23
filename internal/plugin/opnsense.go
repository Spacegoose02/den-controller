package plugin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

func init() { Register(OPNsense) }

var OPNsense = Kind{
	ID: "opnsense", Name: "OPNsense", Example: "https://192.168.1.1",
	Setup: []string{
		"In OPNsense, open System → Access → Users and add a user such as den, with a scrambled password. Don't put it in the admins group.",
		"Under Privileges, choose only these three: Lobby: Dashboard, Reporting: Traffic, and System: Status. Save.",
		"Press the ticket icon next to the user to create an API key. The browser downloads a file with the key and the secret.",
		"Optional: to also see whether each gateway is online, add System: Gateways and System: Deny config write. OPNsense has no look-only right for gateways, so the controller then asks you to confirm that this is what you want.",
	},
	Fields:   opnFields,
	ReadOnly: opnReadOnly,
	Fetch:    opnFetch,
	Updates:  opnUpdates,
	Control:  &opnChanges,
}

var opnFields = []Field{
	{Name: "key", Label: "API key", Help: "The part after key= in the file"},
	{Name: "secret", Label: "API secret", Help: "The part after secret= in the file", Secret: true},
}

func opnGet(ctx context.Context, c *Client, path string, out any) error {
	h, err := opnAuth(c)
	if err != nil {
		return err
	}
	b, err := c.Do(ctx, "GET", "/api/"+path, h, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, out); err != nil {
		return errors.New("this doesn't look like an OPNsense firewall")
	}
	return nil
}

// opnLook lists the pages whose privileges can only look, checked against
// OPNsense's own list of what each privilege opens. Status: Interfaces is not
// one of them: it can restart an interface.
var opnLook = []string{
	"/", "/index.php", "/index.php?logout", "/ui/core/dashboard", "/ui/core/license",
	"/ui/diagnostics/traffic", "/ui/diagnostics/interface/arp", "/ui/diagnostics/interface/ndp",
	"/ui/diagnostics/interface/netstat", "/ui/diagnostics/interface/routes",
	"/ui/diagnostics/activity", "/ui/diagnostics/system/memory",
}

const opnGateways = "/ui/routing/configuration"

type opnPage struct{ url, name string }

// opnPages reads the menu, which every user may read and which holds only the
// pages that this user may open.
func opnPages(ctx context.Context, c *Client) ([]opnPage, error) {
	var menu []struct {
		URL        string
		Name       string `json:"VisibleName"`
		Breadcrumb string
	}
	if err := opnGet(ctx, c, "core/menu/search", &menu); err != nil {
		return nil, err
	}
	var pages []opnPage
	for _, m := range menu {
		u, _, _ := strings.Cut(m.URL, "#")
		if len(u) > 1 {
			u = strings.TrimSuffix(u, "/")
		}
		if u != "" {
			pages = append(pages, opnPage{u, cmp.Or(m.Breadcrumb, m.Name, u)})
		}
	}
	return pages, nil
}

func opnReadOnly(ctx context.Context, c *Client) error {
	pages, err := opnPages(ctx, c)
	if err != nil {
		return err
	}
	var extra []string
	logout, gateways := false, false
	for _, p := range pages {
		switch {
		case p.url == "/index.php?logout":
			logout = true
		case p.url == opnGateways:
			gateways = true
		case !slices.Contains(opnLook, p.url):
			extra = append(extra, p.name)
		}
	}
	switch {
	case len(extra) > 0:
		return fmt.Errorf("%w: it can open %s. Give the user only the privileges listed in the steps", ErrTooPowerful, few(extra))
	case !logout: // always there, so this isn't the menu we know
		return ErrUnverified
	}
	var info struct{ Name string }
	if err := opnGet(ctx, c, "diagnostics/system/system_information", &info); err != nil {
		if errors.Is(err, ErrAuth) {
			return errors.New("the key works, but its user can't see the dashboard: add the privilege Lobby: Dashboard")
		}
		return err
	}
	if gateways {
		return ErrUnverified
	}
	return nil
}

type opnInfo struct {
	Name     string
	Versions []string
	Updates  string
}

// version returns 26.7.2 from "OPNsense 26.7.2-amd64".
func (i opnInfo) version() string {
	if len(i.Versions) == 0 {
		return ""
	}
	f := strings.Fields(i.Versions[0])
	if len(f) == 0 {
		return ""
	}
	v := f[len(f)-1]
	if at := strings.LastIndex(v, "-"); at > 0 {
		v = v[:at]
	}
	return v
}

var (
	opnUptime = regexp.MustCompile(`^(?:(\d+) \D+, )?(\d+):(\d+):(\d+)$`)
	tags      = regexp.MustCompile(`<[^>]*>`)
	opnSize   = regexp.MustCompile(`^([0-9.]+)\s*([BKMGTPE])?`)
)

// opnSeconds turns "3 days, 04:05:06" into seconds.
func opnSeconds(s string) int64 {
	m := opnUptime.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	n := func(i int) int64 { v, _ := strconv.ParseInt(m[i], 10, 64); return v }
	return n(1)*86400 + n(2)*3600 + n(3)*60 + n(4)
}

// opnBytes reads sizes such as 1.9G.
func opnBytes(s string) float64 {
	m := opnSize.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0
	}
	f, _ := strconv.ParseFloat(m[1], 64)
	for range max(0, strings.Index("BKMGTPE", m[2])) {
		f *= 1024
	}
	return f
}

func opnFetch(ctx context.Context, c *Client) (*Snapshot, error) {
	var info opnInfo
	if err := opnGet(ctx, c, "diagnostics/system/system_information", &info); err != nil {
		return nil, err
	}
	s := &Snapshot{Version: info.version()}
	n := Node{Name: strings.TrimSuffix(info.Name, "."), Online: true, CPU: -1, Memory: -1}
	var missing, summary []string

	var clock struct{ Uptime, LoadAvg string }
	if err := opnGet(ctx, c, "diagnostics/system/system_time", &clock); err != nil {
		missing = append(missing, "its uptime")
	}
	n.Uptime = opnSeconds(clock.Uptime)

	var res struct {
		Memory struct{ Total, Used num }
	}
	if err := opnGet(ctx, c, "diagnostics/system/system_resources", &res); err != nil {
		missing = append(missing, "its memory")
	} else {
		n.Memory = ratio(float64(res.Memory.Used), float64(res.Memory.Total))
	}
	// Only the processor's own sensors: the others have limits we don't know.
	var heat []struct {
		Type        string
		Temperature num
	}
	if err := opnGet(ctx, c, "diagnostics/system/system_temperature", &heat); err != nil {
		missing = append(missing, "its temperatures")
	}
	for _, x := range heat {
		if x.Type == "cpu" || x.Type == "amd" {
			n.Temp = max(n.Temp, int(x.Temperature))
		}
	}
	s.Hot("The processor", n.Temp, cpuWarm, cpuHot)
	if n.Temp == 0 {
		s.Notes = append(s.Notes, "OPNsense doesn't report the processor's temperature. Its sensor may need to be chosen under System → Settings → Miscellaneous.")
	}
	s.Nodes = []Node{n}

	var disk struct {
		Devices []struct {
			Type, Mountpoint, Blocks, Used string
			TotalBytes                     float64 `json:"total_bytes"` // since 27.1
			UsedBytes                      float64 `json:"used_bytes"`
		}
	}
	if err := opnGet(ctx, c, "diagnostics/system/system_disk", &disk); err != nil {
		missing = append(missing, "its disk")
	}
	for _, d := range disk.Devices {
		// ZFS lists every dataset with the same free space, so the root is enough.
		if d.Mountpoint != "/" {
			continue
		}
		st := Store{Name: "System disk", Kind: "disk", State: "ok", Detail: d.Type,
			Used: cmp.Or(d.UsedBytes, opnBytes(d.Used)), Total: cmp.Or(d.TotalBytes, opnBytes(d.Blocks))}
		s.Full("The system disk", st.Used, st.Total)
		s.Stores = append(s.Stores, st)
	}

	// Gateways come first, because they say whether the internet works.
	var gw struct {
		Items []struct{ Name, Address, Status, Loss, Delay, Monitor string }
	}
	switch err := opnGet(ctx, c, "routes/gateway/status", &gw); {
	case errors.Is(err, ErrAuth):
		s.Notes = append(s.Notes, "This key can't see whether the gateways are online. The setup steps say how to allow it.")
	case err != nil:
		missing = append(missing, "its gateways")
	default:
		up := 0
		for _, g := range gw.Items {
			l := Link{Name: g.Name, Kind: "wan", State: "up", In: -1, Out: -1}
			add := func(label, v string) {
				if v != "" && v != "~" {
					l.Detail += label + v + ", "
				}
			}
			add("", g.Address)
			add("delay ", g.Delay)
			add("loss ", g.Loss)
			l.Detail = strings.TrimSuffix(l.Detail, ", ")
			switch {
			case strings.Contains(g.Status, "force_down"):
				l.State = "off"
			case strings.Contains(g.Status, "down"):
				l.State = "bad"
				s.Report(AboutState, "bad", "Gateway %s is offline", g.Name)
			case strings.Contains(g.Status, "loss"), strings.Contains(g.Status, "delay"):
				up++
				l.State = "warn"
				s.Warn("Gateway %s is slow or losing packets", g.Name)
			case g.Status == "none": // no problem
				up++
			default:
				l.State = "warn"
				l.Detail = strings.TrimPrefix(l.Detail+", still being checked", ", ")
			}
			s.Links = append(s.Links, l)
		}
		summary = append(summary, fmt.Sprintf("%d of %d gateways online", up, len(gw.Items)))
	}

	var traffic struct{ Interfaces json.RawMessage }
	ifs := map[string]map[string]any{}
	if err := opnGet(ctx, c, "diagnostics/traffic/interface", &traffic); err != nil {
		missing = append(missing, "its interfaces (it needs the privilege Reporting: Traffic)")
	} else {
		_ = json.Unmarshal(traffic.Interfaces, &ifs) // PHP sends [] when there are none
	}
	up := 0
	for key, i := range ifs {
		text := func(k string) string {
			if v, ok := i[k]; ok && v != nil {
				return fmt.Sprint(v)
			}
			return ""
		}
		bytes := func(k string) float64 {
			if f, err := strconv.ParseFloat(text(k), 64); err == nil {
				return f
			}
			return -1
		}
		l := Link{Name: cmp.Or(text("name"), key), Kind: "network", State: "up", Detail: text("device"),
			In: bytes("bytes received"), Out: bytes("bytes transmitted")}
		// 0 is unknown, which tunnels report, 1 is down and 2 is up.
		if text("link state") == "1" {
			l.State = "down"
			s.Warn("Interface %s has no link", l.Name)
		} else {
			up++
		}
		s.Links = append(s.Links, l)
	}
	if len(ifs) > 0 {
		summary = append(summary, fmt.Sprintf("%d of %d interfaces up", up, len(ifs)))
	}
	sortLinks(s.Links)

	// OPNsense's own warnings, such as a crash report or a failed rule set.
	var status struct{ Subsystems json.RawMessage }
	if err := opnGet(ctx, c, "core/system/status", &status); err != nil {
		missing = append(missing, "its own warnings (they need the privilege System: Status)")
	} else {
		var subs map[string]struct {
			StatusCode     *int
			Title, Message string
		}
		_ = json.Unmarshal(status.Subsystems, &subs) // [] when there are none
		for _, k := range slices.Sorted(maps.Keys(subs)) {
			x := subs[k]
			if x.StatusCode == nil {
				continue
			}
			t := short(html.UnescapeString(tags.ReplaceAllString(html.UnescapeString(x.Message), "")))
			if x.Title != "" {
				t = x.Title + ": " + t
			}
			switch *x.StatusCode { // 1 is a notice, 2 is fine
			case -1:
				s.Bad("%s", t)
			case 0:
				s.Warn("%s", t)
			}
		}
	}
	if err := ctx.Err(); err != nil { // out of time, which says nothing about what the login may read
		return nil, Explain(err)
	}
	if len(missing) > 0 {
		s.Warn("OPNsense didn't share %s", strings.Join(missing, ", "))
	}
	if clock.LoadAvg != "" && clock.LoadAvg != "N/A" {
		first, _, _ := strings.Cut(clock.LoadAvg, ",")
		summary = append(summary, "load "+first)
	}
	s.Summary = upper(strings.Join(summary, ", "))
	return s, nil
}

// opnUpdates reads what OPNsense found when it last looked. Looking again, and
// the list of packages, need the right to install them.
func opnUpdates(ctx context.Context, c *Client, _ bool) (*Updates, error) {
	var info opnInfo
	if err := opnGet(ctx, c, "diagnostics/system/system_information", &info); err != nil {
		return nil, err
	}
	u := &Updates{}
	switch info.Updates {
	case "Click to view pending updates.":
		u.Items = append(u.Items, Update{ID: "os/opnsense", Kind: "os", Name: "OPNsense", From: info.version(),
			Note: "See System → Firmware in OPNsense for the new version."})
	case "Click to check for updates.":
	default: // the text follows the user's language
		u.note("Set the language of the key's user to English in OPNsense, so that its answer about updates can be read.")
	}
	u.note("OPNsense only says whether its last look for updates found any. It looks by itself when you add a firmware check under System → Settings → Cron.")
	return u, nil
}
