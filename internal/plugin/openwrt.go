package plugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

func init() { Register(OpenWrt) }

var OpenWrt = Kind{
	ID: "openwrt", Name: "OpenWrt", Example: "https://192.168.1.2",
	Setup: []string{
		"Add each OpenWrt switch, router or access point as a system of its own.",
		"Connect to the device as root with SSH.",
		"Paste the commands below. They add a login called den that can only read the status, and print its password.",
		"Enter den and that password on this page. Running the commands again makes a new password.",
		"If the device has no web interface, install the package uhttpd-mod-ubus first.",
	},
	Script: `f=/usr/share/rpcd/acl.d/den-controller.json
cat > $f <<'E'
{"den-controller":{"description":"Read-only status for Den Controller","read":{"ubus":{
"system":["board","info"],"network.interface":["dump"],"network.device":["status"],"iwinfo":["devices","info","assoclist"]}}}}
E
grep -qx $f /etc/sysupgrade.conf || echo $f >> /etc/sysupgrade.conf
p=$(head -c 32 /dev/urandom | sha256sum | cut -c1-40)
uci -q delete rpcd.den
uci set rpcd.den=login
uci set rpcd.den.username=den
uci set rpcd.den.password="$(uhttpd -m $p)"
uci add_list rpcd.den.read=den-controller
uci commit rpcd
service rpcd restart
echo "Password: $p"
`,
	Fields: []Field{
		{Name: "username", Label: "User name", Help: "den, if you used the commands"},
		{Name: "password", Label: "Password", Help: "The one the commands printed", Secret: true},
	},
	ReadOnly: wrtReadOnly,
	Fetch:    wrtFetch,
	Updates:  wrtUpdates,
}

var (
	errWrtDenied = errors.New("the login may not read this")
	errWrtNone   = errors.New("the device doesn't have this")
)

// wrtCall sends one ubus call in the given session.
func wrtCall(ctx context.Context, c *Client, session, object, method string, args, out any) error {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "call",
		"params": []any{session, object, method, args}})
	if err != nil {
		return err
	}
	b, err := c.Do(ctx, "POST", "/ubus", http.Header{"Content-Type": {"application/json"}}, bytes.NewReader(body))
	if err != nil {
		if strings.Contains(err.Error(), "HTTP 404") {
			return errors.New("this address has no ubus service: check that it is an OpenWrt device, and install the package uhttpd-mod-ubus")
		}
		return err
	}
	var res struct {
		Result []json.RawMessage
		Error  *struct {
			Code    int
			Message string
		}
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return errors.New("this doesn't look like an OpenWrt device")
	}
	if res.Error != nil {
		switch res.Error.Code {
		case -32002:
			return errWrtDenied
		case -32000:
			return errWrtNone
		}
		return fmt.Errorf("the device answered: %s", short(res.Error.Message))
	}
	var code int
	if len(res.Result) == 0 || json.Unmarshal(res.Result[0], &code) != nil {
		return errors.New("this doesn't look like an OpenWrt device")
	}
	switch code { // ubus status codes
	case 0:
	case 3, 4, 5: // no such method, not found, no data
		return errWrtNone
	case 6:
		return errWrtDenied
	default:
		return fmt.Errorf("the device answered with ubus error %d", code)
	}
	if len(res.Result) < 2 || out == nil {
		return nil
	}
	return json.Unmarshal(res.Result[1], out)
}

// wrtACLs is scope, object, functions.
type wrtACLs map[string]map[string][]string

func wrtLogin(ctx context.Context, c *Client) (wrtACLs, error) {
	user, err := c.Secret("username")
	if err != nil {
		return nil, err
	}
	password, err := c.Secret("password")
	if err != nil {
		return nil, err
	}
	var in struct {
		Session string `json:"ubus_rpc_session"`
		ACLs    wrtACLs
	}
	err = wrtCall(ctx, c, strings.Repeat("0", 32), "session", "login", map[string]any{"username": user, "password": password}, &in)
	if errors.Is(err, errWrtDenied) {
		return nil, ErrAuth
	}
	if err != nil {
		return nil, err
	}
	if in.Session == "" {
		return nil, ErrAuth
	}
	c.session = in.Session
	return in.ACLs, nil
}

// wrtGet calls ubus with the kept sign-in, which the device forgets after
// five quiet minutes. It words that the same as a missing right.
func wrtGet(ctx context.Context, c *Client, object, method string, args, out any) error {
	fresh := c.session == ""
	if fresh {
		if _, err := wrtLogin(ctx, c); err != nil {
			return err
		}
	}
	err := wrtCall(ctx, c, c.session, object, method, args, out)
	if fresh || !errors.Is(err, errWrtDenied) {
		return err
	}
	if _, err := wrtLogin(ctx, c); err != nil {
		return err
	}
	return wrtCall(ctx, c, c.session, object, method, args, out)
}

// wrtLook lists the ubus functions that can only read. The session ones come
// with every login.
var wrtLook = map[string][]string{
	"session":           {"access", "login"},
	"system":            {"board", "info"},
	"network.interface": {"dump", "status"},
	"network.device":    {"status"},
	"iwinfo":            {"devices", "info", "assoclist"},
}

func wrtReadOnly(ctx context.Context, c *Client) error {
	acls, err := wrtLogin(ctx, c)
	if err != nil {
		return err
	}
	if len(acls) == 0 {
		return ErrUnverified
	}
	var extra []string
	for scope, objects := range acls {
		for object, functions := range objects {
			for _, f := range functions {
				ok := false
				switch scope {
				case "access-group": // names of the groups, with read or write
					ok = f == "read"
				case "ubus":
					ok = slices.Contains(wrtLook[object], f)
				}
				if !ok {
					extra = append(extra, object+" "+f)
				}
			}
		}
	}
	if len(extra) > 0 {
		slices.Sort(extra)
		return fmt.Errorf("%w: it has more rights than the status needs (%s). Use the login that the commands make, not root", ErrTooPowerful, few(extra))
	}
	return nil
}

type wrtDevice struct {
	Type       string
	DevType    string
	Conduit    string // the processor's side of a switch port
	Up         bool
	Carrier    bool
	Speed      string
	Link       []string `json:"link-supported"`
	Statistics struct {
		In  float64 `json:"rx_bytes"`
		Out float64 `json:"tx_bytes"`
	}
}

type wrtAddress struct {
	Address string
	Mask    int
}

type wrtNetwork struct {
	Interface, Proto, Device string
	L3                       string `json:"l3_device"`
	Up                       bool
	Autostart                *bool
	IPv4                     []wrtAddress `json:"ipv4-address"`
	IPv6                     []wrtAddress `json:"ipv6-address"`
	Errors                   []struct{ Code string }
}

func wrtFetch(ctx context.Context, c *Client) (*Snapshot, error) {
	var board struct {
		Hostname, Model string
		Release         struct{ Version string }
	}
	if err := wrtGet(ctx, c, "system", "board", struct{}{}, &board); err != nil {
		if errors.Is(err, errWrtDenied) {
			return nil, errors.New("this login may not read the status: run the commands from the setup steps again")
		}
		return nil, err
	}
	s := &Snapshot{Version: board.Release.Version}
	var missing, summary []string
	if board.Model != "" {
		summary = append(summary, board.Model)
	}

	var info struct {
		Uptime int64
		Load   []float64
		Memory struct{ Total, Available, Free float64 }
		Root   struct{ Total, Used float64 } // KiB
	}
	n := Node{Name: board.Hostname, Online: true, CPU: -1, Memory: -1}
	if err := wrtGet(ctx, c, "system", "info", struct{}{}, &info); err != nil {
		missing = append(missing, "its memory and uptime")
	}
	n.Uptime = info.Uptime
	if m := info.Memory; m.Total > 0 {
		n.Memory = ratio(m.Total-cmp.Or(m.Available, m.Free), m.Total)
	}
	if info.Root.Total > 0 {
		st := Store{Name: "Settings and packages", Kind: "disk", State: "ok", Used: info.Root.Used * 1024, Total: info.Root.Total * 1024}
		s.Full("The space for settings and packages", st.Used, st.Total)
		s.Stores = append(s.Stores, st)
	}
	s.Nodes = []Node{n}

	devices := map[string]wrtDevice{}
	if err := wrtGet(ctx, c, "network.device", "status", struct{}{}, &devices); err != nil {
		missing = append(missing, "its ports")
	} else {
		summary = append(summary, s.wrtPorts(devices))
	}
	var nets struct{ Interface []wrtNetwork }
	if err := wrtGet(ctx, c, "network.interface", "dump", struct{}{}, &nets); err != nil {
		missing = append(missing, "its networks")
	}
	for _, i := range nets.Interface {
		if i.Interface != "loopback" {
			s.wrtNetwork(i, devices[cmp.Or(i.L3, i.Device)])
		}
	}
	// A switch without Wi-Fi has no iwinfo, so that is nothing to report.
	switch t, err := s.wrtWifi(ctx, c, devices); {
	case errors.Is(err, errWrtNone):
	case err != nil:
		missing = append(missing, "its Wi-Fi")
	case t != "":
		summary = append(summary, t)
	}
	sortLinks(s.Links)
	if len(info.Load) > 0 {
		summary = append(summary, fmt.Sprintf("load %.2f", info.Load[0]/65536))
	}
	if len(missing) > 0 {
		s.Warn("The device didn't share %s", strings.Join(missing, ", "))
	}
	s.Summary = upper(strings.Join(summary, ", "))
	return s, nil
}

func (s *Snapshot) wrtPorts(devices map[string]wrtDevice) string {
	conduits := map[string]bool{}
	for _, d := range devices {
		if d.Conduit != "" {
			conduits[d.Conduit] = true
		}
	}
	ports, connected := 0, 0
	for name, d := range devices {
		// Releases before devtype only tell ports apart by their link speeds.
		port := d.DevType == "dsa" || d.DevType == "ethernet" || d.DevType == "" && d.Type == "Network device" && len(d.Link) > 0
		if !port || conduits[name] || name == "lo" {
			continue
		}
		ports++
		l := Link{Name: name, Kind: "port", State: "down", In: d.Statistics.In, Out: d.Statistics.Out}
		switch {
		case !d.Up:
			l.State = "off"
		case d.Carrier:
			connected++
			l.State, l.Detail = "up", wrtSpeed(d.Speed)
		}
		s.Links = append(s.Links, l)
	}
	if ports == 0 { // such as a switch that still uses swconfig
		return "ports not shown"
	}
	return fmt.Sprintf("%d of %d ports connected", connected, ports)
}

func (s *Snapshot) wrtNetwork(i wrtNetwork, dev wrtDevice) {
	l := Link{Name: i.Interface, Kind: "network", State: "up", In: dev.Statistics.In, Out: dev.Statistics.Out}
	if dev.Type == "" { // no such device
		l.In, l.Out = -1, -1
	}
	wan := strings.HasPrefix(i.Interface, "wan")
	if wan {
		l.Kind = "wan"
	}
	var d []string
	addresses := i.IPv4
	if len(addresses) == 0 {
		addresses = i.IPv6
	}
	for _, a := range addresses {
		d = append(d, fmt.Sprintf("%s/%d", a.Address, a.Mask))
	}
	if i.Proto != "" && i.Proto != "static" && i.Proto != "none" {
		d = append(d, i.Proto)
	}
	if !i.Up {
		why := ""
		if len(i.Errors) > 0 {
			why = strings.ToLower(strings.ReplaceAll(i.Errors[0].Code, "_", " "))
			d = append(d, why)
			why = " (" + why + ")"
		}
		switch {
		case i.Autostart != nil && !*i.Autostart:
			l.State = "off"
		case i.Proto == "dhcpv6": // set up by default, whether or not the provider has IPv6
			l.State = "down"
		case wan:
			l.State = "bad"
			s.Bad("Internet connection %s is down%s", i.Interface, why)
		default:
			l.State = "warn"
			s.Warn("Network %s is down%s", i.Interface, why)
		}
	}
	l.Detail = strings.Join(d, ", ")
	s.Links = append(s.Links, l)
}

func (s *Snapshot) wrtWifi(ctx context.Context, c *Client, devices map[string]wrtDevice) (string, error) {
	var radios struct{ Devices []string }
	if err := wrtGet(ctx, c, "iwinfo", "devices", struct{}{}, &radios); err != nil || len(radios.Devices) == 0 {
		return "", err
	}
	clients := 0
	for _, dev := range radios.Devices {
		var w struct {
			SSID      string
			Channel   int
			Frequency float64
		}
		if err := wrtGet(ctx, c, "iwinfo", "info", map[string]string{"device": dev}, &w); err != nil {
			return "", err
		}
		l := Link{Name: cmp.Or(w.SSID, dev), Kind: "wifi", State: "up", In: -1, Out: -1}
		if x, ok := devices[dev]; ok {
			l.In, l.Out = x.Statistics.In, x.Statistics.Out
			if !x.Up {
				l.State = "off"
			}
		}
		var d []string
		if w.Frequency > 0 {
			d = append(d, wrtBand(w.Frequency))
		}
		if w.Channel > 0 {
			d = append(d, fmt.Sprintf("channel %d", w.Channel))
		}
		var a struct{ Results []json.RawMessage }
		if err := wrtGet(ctx, c, "iwinfo", "assoclist", map[string]string{"device": dev}, &a); err == nil {
			clients += len(a.Results)
			d = append(d, plural(len(a.Results), "device"))
		}
		l.Detail = strings.Join(d, ", ")
		s.Links = append(s.Links, l)
	}
	return plural(clients, "Wi-Fi device"), nil
}

// wrtSpeed words 1000F, which is 1000 Mbit/s with full duplex.
func wrtSpeed(s string) string {
	n := digits(s)
	if n == 0 {
		return ""
	}
	t := s[:n] + " Mbit/s"
	switch g, whole := strings.CutSuffix(s[:n], "000"); {
	case whole && g != "":
		t = g + " Gbit/s"
	case s[:n] == "2500":
		t = "2.5 Gbit/s"
	}
	if strings.HasSuffix(s, "H") {
		t += ", half duplex"
	}
	return t
}

func wrtBand(mhz float64) string {
	switch {
	case mhz < 3000:
		return "2.4 GHz"
	case mhz < 5930:
		return "5 GHz"
	case mhz < 7200:
		return "6 GHz"
	}
	return "60 GHz"
}

func plural(n int, word string) string {
	if n != 1 {
		word += "s"
	}
	return fmt.Sprintf("%d %s", n, word)
}

var linkOrder = []string{"wan", "device", "network", "port", "wifi"}

func sortLinks(l []Link) {
	slices.SortStableFunc(l, func(a, b Link) int {
		return cmp.Or(slices.Index(linkOrder, a.Kind)-slices.Index(linkOrder, b.Kind), natural(a.Node, b.Node), natural(a.Name, b.Name))
	})
}

var wrtReleases = "https://downloads.openwrt.org/.versions.json"

// wrtUpdates compares with OpenWrt's list of releases. Nothing about the
// device is sent.
func wrtUpdates(ctx context.Context, c *Client, _ bool) (*Updates, error) {
	var board struct {
		Release struct{ Distribution, Version string }
	}
	if err := wrtGet(ctx, c, "system", "board", struct{}{}, &board); err != nil {
		return nil, err
	}
	u := &Updates{}
	u.note("Newer versions of single packages aren't shown, because OpenWrt advises against upgrading them one by one.")
	have := board.Release.Version
	switch {
	case board.Release.Distribution != "" && board.Release.Distribution != "OpenWrt":
		u.note("This device runs %s, whose releases the controller doesn't know.", board.Release.Distribution)
		return u, nil
	case have == "" || strings.Contains(have, "SNAPSHOT"):
		u.note("This device runs a development version (%s), which can't be compared with the releases.", cmp.Or(have, "unknown"))
		return u, nil
	}
	latest, err := wrtLatest(ctx)
	if err != nil {
		u.note("OpenWrt's release server didn't answer, so a new version may be missing.")
		return u, nil
	}
	if newer(latest, have) {
		u.Items = append(u.Items, Update{ID: "os/openwrt", Kind: "os", Name: "OpenWrt", From: have, To: latest,
			Note: "Check that the new version supports your device before you install it."})
	}
	return u, nil
}

func wrtLatest(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "GET", wrtReleases, nil)
	if err != nil {
		return "", err
	}
	// Its own client: the device's certificate and credential play no part here.
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var out struct {
		Stable string `json:"stable_version"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil || res.StatusCode != 200 || out.Stable == "" {
		return "", errors.New("unexpected answer")
	}
	return out.Stable, nil
}
