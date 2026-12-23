package plugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

func init() { Register(Omada) }

var Omada = Kind{
	ID: "omada", Name: "Omada", Example: "https://192.168.1.5:8043",
	Setup: []string{
		"In the Omada controller, choose Global View, then Settings → Platform Integration → Open API.",
		"Press Add New App. If it asks for a type, choose Client, not API key. As the mode, choose Client credentials.",
		"As the role, choose Viewer, not a role of your own. Give it all the sites you want to see, and save.",
		"Press the eye icon next to the app to see its client ID and client secret.",
		"The address is the controller's own, usually with port 8043, or 443 on a hardware controller.",
	},
	Fields:   omadaFields,
	ReadOnly: omadaReadOnly,
	Fetch:    omadaFetch,
	Updates:  omadaUpdates,
	Control:  &omadaChanges,
}

var omadaFields = []Field{
	{Name: "clientId", Label: "Client ID", Help: "From the app's details"},
	{Name: "clientSecret", Label: "Client secret", Help: "From the app's details", Secret: true},
}

type omadaError struct {
	Code int
	Msg  string
}

func (e *omadaError) Error() string {
	return fmt.Sprintf("the Omada controller answered: %s (%d)", short(e.Msg), e.Code)
}

func omadaCode(err error) int {
	var e *omadaError
	if errors.As(err, &e) {
		return e.Code
	}
	return 0
}

func omadaDo(ctx context.Context, c *Client, method, path, token string, in, out any) error {
	h := http.Header{}
	if token != "" {
		h.Set("Authorization", "AccessToken="+token)
	}
	var body bytes.Buffer
	if in != nil {
		h.Set("Content-Type", "application/json")
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			return err
		}
	}
	b, err := c.Do(ctx, method, path, h, &body)
	if err != nil {
		return err
	}
	var res struct {
		ErrorCode *int
		Msg       string
		Result    json.RawMessage
	}
	if json.Unmarshal(b, &res) != nil || res.ErrorCode == nil {
		return errors.New("this doesn't look like an Omada controller")
	}
	if *res.ErrorCode != 0 {
		return &omadaError{*res.ErrorCode, res.Msg}
	}
	if out == nil || len(res.Result) == 0 {
		return nil
	}
	return json.Unmarshal(res.Result, out)
}

// omadaLogin gets a token, which is good for two hours, and keeps it with the
// controller's ID.
func omadaLogin(ctx context.Context, c *Client) error {
	var info struct{ OmadacID string }
	if err := omadaDo(ctx, c, "GET", "/api/info", "", nil, &info); err != nil {
		return err
	}
	if info.OmadacID == "" {
		return errors.New("this doesn't look like an Omada controller")
	}
	id, err := c.Secret("clientId")
	if err != nil {
		return err
	}
	secret, err := c.Secret("clientSecret")
	if err != nil {
		return err
	}
	var token struct{ AccessToken string }
	err = omadaDo(ctx, c, "POST", "/openapi/authorize/token?grant_type=client_credentials", "",
		map[string]string{"omadacId": info.OmadacID, "client_id": id, "client_secret": secret}, &token)
	if omadaCode(err) == -44106 {
		return ErrAuth
	}
	if err != nil {
		return err
	}
	if token.AccessToken == "" {
		return ErrAuth
	}
	c.session = info.OmadacID + " " + token.AccessToken
	return nil
}

func omadaCall(ctx context.Context, c *Client, method, path string, in, out any) error {
	for fresh := false; ; {
		if c.session == "" {
			if err := omadaLogin(ctx, c); err != nil {
				return err
			}
			fresh = true
		}
		id, token, _ := strings.Cut(c.session, " ")
		err := omadaDo(ctx, c, method, "/openapi/v1/"+url.PathEscape(id)+path, token, in, out)
		// The token is no longer good, for example after a restart.
		if n := omadaCode(err); !fresh && (n == -44112 || n == -44113 || errors.Is(err, ErrAuth)) {
			c.session = ""
			continue
		}
		return err
	}
}

type omadaSite struct {
	ID   string `json:"siteId"`
	Name string
}

func omadaSites(ctx context.Context, c *Client) ([]omadaSite, error) {
	return omadaPages[omadaSite](ctx, c, "/sites", 100)
}

// omadaPages reads every page of a list.
func omadaPages[T any](ctx context.Context, c *Client, path string, size int) ([]T, error) {
	var all []T
	for page := 1; page <= 50; page++ {
		var out struct {
			TotalRows int
			Data      []T
		}
		if err := omadaCall(ctx, c, "GET", fmt.Sprintf("%s?page=%d&pageSize=%d", path, page, size), nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Data...)
		if len(out.Data) == 0 || len(all) >= out.TotalRows {
			break
		}
	}
	return all, nil
}

// omadaNobody is a device that can't exist: an address from the range for
// documentation (RFC 7042).
const omadaNobody = "00-00-5E-00-53-00"

// omadaMay asks for a change that can't happen, because it names nothing or a
// device that doesn't exist. The controller checks the role first, so an app
// without the right hears "no permission", and any other hears what is wrong
// with the request. An app can't read its own role.
func omadaMay(ctx context.Context, c *Client, path string) (bool, error) {
	err := omadaCall(ctx, c, "POST", path, struct{}{}, nil)
	switch n := omadaCode(err); {
	case n == -1007: // no permission
		return false, nil
	case err == nil, n == -1001, n == -39006, n == -41002: // bad request, no such device, no such client
		return true, nil
	case n == 0: // no answer, rather than an answer we don't know
		return false, err
	}
	return false, ErrUnverified
}

// omadaProbes covers each group of rights that can disturb the network, except
// the one for clients, because custom roles can have just one.
func omadaProbes(sites []omadaSite) []string {
	probes := []string{"/sites", "/users"}
	for _, x := range sites {
		s := "/sites/" + url.PathEscape(x.ID)
		probes = append(probes, s+"/lan-networks", s+"/wireless-network/wlans", s+"/devices/"+omadaNobody+"/reboot", s+"/hotspot/operators")
	}
	return probes
}

func omadaReadOnly(ctx context.Context, c *Client) error {
	sites, err := omadaSites(ctx, c)
	if err != nil {
		return err
	}
	if len(sites) == 0 {
		return errors.New("this app can't see any sites: give it at least one in the Omada controller")
	}
	probes := omadaProbes(sites)
	for _, x := range sites {
		probes = append(probes, omadaClient(x.ID, omadaNobody)+"/block")
	}
	unsure := false
	for _, p := range probes {
		switch may, err := omadaMay(ctx, c, p); {
		case errors.Is(err, ErrUnverified):
			unsure = true
		case err != nil:
			return err
		case may:
			return fmt.Errorf("%w: its role is more than Viewer. Make an app with the role Viewer", ErrTooPowerful)
		}
	}
	if unsure {
		return ErrUnverified
	}
	return nil
}

type omadaDevice struct {
	Name, MAC, Type, IP string
	Model               string
	ModelName           string
	Uptime              string
	Status              *int
	CPU                 *float64 `json:"cpuUtil"`
	Memory              *float64 `json:"memUtil"`
	Firmware            string   `json:"firmwareVersion"`
}

var (
	omadaUptime = regexp.MustCompile(`(\d+)\s*(day|h|m|s)`)
	omadaClock  = regexp.MustCompile(`(\d+):(\d+):(\d+)$`)
	omadaTypes  = map[string]string{"ap": "access point", "gateway": "gateway", "switch": "switch"}
)

// omadaSeconds reads "4day(s) 17h 26m 57s" and "4 days 17:26:57".
func omadaSeconds(s string) int64 {
	var t int64
	for _, m := range omadaUptime.FindAllStringSubmatch(s, -1) {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		t += n * map[string]int64{"day": 86400, "h": 3600, "m": 60, "s": 1}[m[2]]
	}
	if m := omadaClock.FindStringSubmatch(s); m != nil {
		for i, unit := range []int64{3600, 60, 1} {
			n, _ := strconv.ParseInt(m[i+1], 10, 64)
			t += n * unit
		}
	}
	return t
}

func omadaFetch(ctx context.Context, c *Client) (*Snapshot, error) {
	var info struct {
		Version string `json:"controllerVer"`
	}
	if err := omadaDo(ctx, c, "GET", "/api/info", "", nil, &info); err != nil {
		return nil, err
	}
	sites, err := omadaSites(ctx, c)
	if err != nil {
		return nil, err
	}
	s := &Snapshot{Version: info.Version, Notes: []string{"Omada doesn't report temperatures."}}
	var missing []string
	online, all, clients, wifi := 0, 0, 0, 0
	counted := true
	names := map[string]bool{}
	for _, site := range sites {
		base, where := "/sites/"+url.PathEscape(site.ID), ""
		if len(sites) > 1 {
			where = site.Name
		}
		var o struct {
			Total int `json:"totalClientNum"`
			Wifi  int `json:"wirelessClientNum"`
		}
		if err := omadaCall(ctx, c, "GET", base+"/dashboard/overview-diagram", nil, &o); err != nil {
			missing = append(missing, "the number of clients at "+site.Name)
			counted = false
		}
		clients, wifi = clients+o.Total, wifi+o.Wifi

		devices, err := omadaPages[omadaDevice](ctx, c, base+"/devices", 1000)
		if err != nil {
			missing = append(missing, "the devices at "+site.Name)
			continue
		}
		for _, d := range devices {
			all++
			name := cmp.Or(d.Name, d.MAC)
			if names[name] {
				name += " (" + d.MAC + ")"
			}
			names[name] = true
			n := Node{Name: name, CPU: -1, Memory: -1}
			l := Link{Name: name, Kind: "device", Node: where, State: "warn", In: -1, Out: -1}
			state := -1
			if d.Status != nil {
				state = *d.Status
			}
			var detail []string
			switch state {
			case 0:
				l.State = "bad"
				s.Report(AboutState, "bad", "%s is disconnected", name)
			case 1:
				l.State = "up"
			case 2:
				detail = append(detail, "waiting to be adopted")
			case 3:
				detail = append(detail, "not answering")
				s.Report(AboutState, "warn", "%s has stopped answering the controller", name)
			case 4:
				detail = append(detail, "isolated")
				s.Report(AboutState, "warn", "%s is isolated: it runs, but lost its connection to the network", name)
			default:
				detail = append(detail, "unknown state")
			}
			n.Online = state != 0
			if state == 1 {
				online++
				n.Uptime = omadaSeconds(d.Uptime)
				if d.CPU != nil {
					n.CPU = *d.CPU
				}
				if d.Memory != nil {
					n.Memory = *d.Memory
				}
			}
			for _, x := range []string{omadaTypes[d.Type], cmp.Or(d.ModelName, d.Model), d.IP} {
				if x != "" {
					detail = append(detail, x)
				}
			}
			if d.Firmware != "" {
				detail = append(detail, "firmware "+d.Firmware)
			}
			l.Detail = upper(strings.Join(detail, ", "))
			if state != 2 { // not one of this network's devices yet
				s.Nodes = append(s.Nodes, n)
			}
			s.Links = append(s.Links, l)
			if d.Type == "gateway" && state == 1 {
				if err := s.omadaWAN(ctx, c, base, name, d.MAC); err != nil {
					missing = append(missing, "the internet connections of "+name)
				}
			}
		}
	}
	sortLinks(s.Links)
	if err := ctx.Err(); err != nil { // out of time, which says nothing about what the login may read
		return nil, Explain(err)
	}
	if len(missing) > 0 {
		s.Warn("The Omada controller didn't share %s", few(missing))
	}
	s.Summary = fmt.Sprintf("%d of %d devices connected", online, all)
	if all == 0 {
		s.Summary = "No devices"
	}
	if counted {
		s.Summary += fmt.Sprintf(", %s (%d on Wi-Fi)", plural(clients, "client"), wifi)
	}
	return s, nil
}

func (s *Snapshot) omadaWAN(ctx context.Context, c *Client, base, gateway, mac string) error {
	var ports []struct {
		Name          string
		PortDesc      string
		Mode          *int
		Status        int
		InternetState int
		IP            string
		Latency       *float64
		Loss          *float64
		RX            *float64
		TX            *float64
		Speed         int
	}
	if err := omadaCall(ctx, c, "GET", base+"/gateways/"+url.PathEscape(mac)+"/wan-status", nil, &ports); err != nil {
		return err
	}
	wans, up := 0, 0
	for _, p := range ports {
		if p.Mode == nil || *p.Mode != 0 { // a LAN port
			continue
		}
		wans++
		l := Link{Name: cmp.Or(p.Name, p.PortDesc, "WAN"), Kind: "wan", Node: gateway, State: "down", In: -1, Out: -1}
		var d []string
		if p.RX != nil {
			l.In = *p.RX
		}
		if p.TX != nil {
			l.Out = *p.TX
		}
		if p.Status == 1 {
			if p.IP != "" {
				d = append(d, p.IP)
			}
			if p.InternetState == 1 {
				up++
				l.State = "up"
				if p.Latency != nil {
					d = append(d, fmt.Sprintf("delay %g ms", *p.Latency))
				}
				if p.Loss != nil {
					d = append(d, fmt.Sprintf("loss %g%%", *p.Loss))
				}
			} else {
				l.State = "warn"
				d = append(d, "no internet")
				s.Warn("%s on %s is connected, but has no internet", l.Name, gateway)
			}
		}
		l.Detail = strings.Join(d, ", ")
		s.Links = append(s.Links, l)
	}
	if wans > 0 && up == 0 {
		s.Report(AboutState, "bad", "%s has no working internet connection", gateway)
	}
	return nil
}

func omadaUpdates(ctx context.Context, c *Client, _ bool) (*Updates, error) {
	sites, err := omadaSites(ctx, c)
	if err != nil {
		return nil, err
	}
	u := &Updates{}
	u.note("New versions of the Omada controller itself aren't shown, because Open API doesn't tell.")
	var silent []string
	for _, site := range sites {
		base := "/sites/" + url.PathEscape(site.ID)
		devices, err := omadaPages[omadaDevice](ctx, c, base+"/devices", 1000)
		if err != nil {
			silent = append(silent, "the devices at "+site.Name)
			continue
		}
		for _, d := range devices {
			if d.Status != nil && *d.Status == 2 {
				continue
			}
			name := cmp.Or(d.Name, d.MAC)
			var f struct {
				Have string `json:"curFwVer"`
				Last string `json:"lastFwVer"`
			}
			if err := omadaCall(ctx, c, "GET", base+"/devices/"+url.PathEscape(d.MAC)+"/latest-firmware-info", nil, &f); err != nil {
				silent = append(silent, name)
				continue
			}
			if have := cmp.Or(f.Have, d.Firmware); f.Last != "" && f.Last != have {
				u.Items = append(u.Items, Update{ID: "firmware/" + d.MAC, Kind: "os", Name: name + " firmware", From: have, To: f.Last})
			}
		}
	}
	if len(silent) > 0 {
		u.note("The controller didn't say whether there is newer firmware for %s.", few(silent))
	}
	return u, nil
}
