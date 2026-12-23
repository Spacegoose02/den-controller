package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func link(s *Snapshot, name string) Link {
	for _, l := range s.Links {
		if l.Name == name {
			return l
		}
	}
	return Link{}
}

// ---------- OPNsense ----------

func opnsense(t *testing.T, answers map[string]string) *Client {
	return client(t, func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "secret" || p != "secret" {
			w.WriteHeader(401)
			return
		}
		a, ok := answers[strings.TrimPrefix(r.URL.Path, "/api/")]
		if !ok {
			w.WriteHeader(403)
			return
		}
		_, _ = io.WriteString(w, a)
	})
}

const opnMenu = `{"Url":"","VisibleName":"Lobby"},{"Url":"/ui/core/dashboard","VisibleName":"Dashboard"},
	{"Url":"/ui/core/license#x","VisibleName":"License"},{"Url":"/index.php?logout","VisibleName":"Logout"},
	{"Url":"/ui/diagnostics/traffic","VisibleName":"Traffic"}`

const opnSystem = `{"name":"fw.example.com","versions":["OPNsense 26.7.1-amd64","FreeBSD 14.3"],"updates":"Click to view pending updates."}`

func TestOPNsenseReadOnly(t *testing.T) {
	for name, x := range map[string]struct {
		menu string
		want error
	}{
		"status only": {opnMenu, nil},
		"gateways":    {opnMenu + `,{"Url":"/ui/routing/configuration","VisibleName":"Configuration"}`, ErrUnverified},
		"firewall":    {opnMenu + `,{"Url":"/ui/firewall/filter/","VisibleName":"Rules","breadcrumb":"Firewall / Rules"}`, ErrTooPowerful},
		"interfaces":  {opnMenu + `,{"Url":"/ui/interfaces/overview","VisibleName":"Overview"}`, ErrTooPowerful},
		"other menu":  {`{"Url":"/ui/core/dashboard"}`, ErrUnverified},
	} {
		c := opnsense(t, map[string]string{"core/menu/search": "[" + x.menu + "]", "diagnostics/system/system_information": opnSystem})
		if err := OPNsense.ReadOnly(context.Background(), c); !errors.Is(err, x.want) {
			t.Errorf("%s: %v, want %v", name, err, x.want)
		}
	}
	c := opnsense(t, map[string]string{"core/menu/search": "[" + opnMenu + "]"})
	if err := OPNsense.ReadOnly(context.Background(), c); err == nil || !strings.Contains(err.Error(), "Lobby: Dashboard") {
		t.Errorf("without the dashboard: %v", err)
	}
}

func TestOPNsense(t *testing.T) {
	answers := map[string]string{
		"diagnostics/system/system_information": opnSystem,
		"diagnostics/system/system_time":        `{"uptime":"2 days, 03:04:05","loadavg":"0.31, 0.25, 0.20"}`,
		"diagnostics/system/system_resources":   `{"memory":{"total":"4000","used":1000}}`,
		"diagnostics/system/system_temperature": `[{"type":"zone","temperature":"99"},{"type":"cpu","temperature":"51.0"},{"type":"cpu","temperature":"88.0"}]`,
		"diagnostics/system/system_disk":        `{"devices":[{"type":"zfs","blocks":"100G","used":"95G","mountpoint":"/"},{"type":"zfs","blocks":"5G","used":"5G","mountpoint":"/tmp"}]}`,
		"diagnostics/traffic/interface": `{"interfaces":{"lan":{"device":"igb1","name":"LAN","link state":"2","bytes received":"1000","bytes transmitted":"2000"},
			"opt1":{"device":"igb2","name":"Guests","link state":"1","bytes received":"0","bytes transmitted":"0"}},"time":1.5}`,
		"core/system/status": `{"subsystems":{"crashreporter":{"title":"Crash Reporter","statusCode":-1,"message":"A &lt;b&gt;problem&lt;/b&gt; was detected."},
			"firewall":{"title":"Firewall","statusCode":2,"message":"ok"}}}`,
	}
	s, err := OPNsense.Fetch(context.Background(), opnsense(t, answers))
	if err != nil {
		t.Fatal(err)
	}
	if n := s.Nodes[0]; n.Name != "fw.example.com" || n.Memory != 25 || n.Temp != 88 || n.CPU != -1 || n.Uptime != 2*86400+3*3600+4*60+5 || s.Version != "26.7.1" {
		t.Errorf("node %+v version %q", n, s.Version)
	}
	if s.Summary != "1 of 2 interfaces up, load 0.31" {
		t.Errorf("summary %q", s.Summary)
	}
	if len(s.Stores) != 1 || s.Stores[0].Total != 100<<30 || !has(s, "bad", "system disk is 95% full") {
		t.Errorf("stores %+v", s.Stores)
	}
	if l := link(s, "LAN"); l.State != "up" || l.In != 1000 || l.Out != 2000 {
		t.Errorf("LAN %+v", l)
	}
	if !has(s, "warn", "Guests has no link") || !has(s, "bad", "Crash Reporter: A problem was detected.") || !has(s, "warn", "processor is at 88") || len(s.Issues) != 4 || len(s.Notes) != 1 {
		t.Errorf("issues %+v", s.Issues)
	}

	answers["routes/gateway/status"] = `{"items":[{"name":"WAN2","address":"192.0.2.9","status":"down","loss":"100.0 %","delay":"~"},
		{"name":"WAN1","address":"192.0.2.1","status":"none","loss":"0.0 %","delay":"9.1 ms"},{"name":"OFF","address":"~","status":"force_down"}]}`
	answers["core/system/status"] = `{"subsystems":[]}` // PHP's empty map
	delete(answers, "diagnostics/traffic/interface")
	if s, err = OPNsense.Fetch(context.Background(), opnsense(t, answers)); err != nil {
		t.Fatal(err)
	}
	if l := link(s, "WAN1"); l.State != "up" || l.Detail != "192.0.2.1, delay 9.1 ms, loss 0.0 %" {
		t.Errorf("WAN1 %+v", l)
	}
	if link(s, "OFF").State != "off" || !has(s, "bad", "WAN2 is offline") || !has(s, "warn", "Reporting: Traffic") {
		t.Errorf("links %+v issues %+v", s.Links, s.Issues)
	}
}

func TestOPNsenseUpdates(t *testing.T) {
	for text, want := range map[string][2]int{ // items, notes
		"Click to view pending updates.": {1, 1},
		"Click to check for updates.":    {0, 1},
		"Etwas anderes":                  {0, 2},
	} {
		c := opnsense(t, map[string]string{"diagnostics/system/system_information": `{"versions":["OPNsense 26.7-amd64"],"updates":"` + text + `"}`})
		u, err := OPNsense.Updates(context.Background(), c, false)
		if err != nil || len(u.Items) != want[0] || len(u.Notes) != want[1] {
			t.Errorf("%s: %+v %v", text, u, err)
		}
	}
}

// ---------- OpenWrt ----------

// openwrt answers like uhttpd's /ubus. Sessions are s1, s2 and so on, and only the newest works.
func openwrt(t *testing.T, acls string, answers map[string]string) (*Client, *int) {
	logins := 0
	return client(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Params []json.RawMessage }
		_ = json.NewDecoder(r.Body).Decode(&in)
		var session, object, method string
		_ = json.Unmarshal(in.Params[0], &session)
		_ = json.Unmarshal(in.Params[1], &object)
		_ = json.Unmarshal(in.Params[2], &method)
		result := func(s string) { _, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":`+s+`}`) }
		fail := func(s string) {
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"error":{"code":`+s+`,"message":"x"}}`)
		}
		if object == "session" && method == "login" {
			var a struct{ Username, Password string }
			_ = json.Unmarshal(in.Params[3], &a)
			if a.Password != "secret" || session != strings.Repeat("0", 32) {
				result("[6]")
				return
			}
			logins++
			result(`[0,{"ubus_rpc_session":"s` + string(rune('0'+logins)) + `","acls":` + acls + `}]`)
			return
		}
		a, ok := answers[object+" "+method]
		switch {
		case session != "s"+string(rune('0'+logins)):
			fail("-32002")
		case !ok:
			fail("-32000")
		default:
			result("[0," + a + "]")
		}
	}), &logins
}

const wrtRights = `{"access-group":{"den-controller":["read"]},"ubus":{"session":["access","login"],"system":["board","info"],
	"network.interface":["dump"],"network.device":["status"],"iwinfo":["devices","info","assoclist"]}}`

func TestOpenWrtReadOnly(t *testing.T) {
	for name, x := range map[string]struct {
		acls string
		want error
	}{
		"status only": {wrtRights, nil},
		"root":        {`{"access-group":{"superuser":["read","write"]},"ubus":{"*":["*"]}}`, ErrTooPowerful},
		"write group": {`{"access-group":{"x":["write"]},"ubus":{}}`, ErrTooPowerful},
		"reboot":      {`{"ubus":{"system":["board","reboot"]}}`, ErrTooPowerful},
		"files":       {`{"ubus":{"system":["board"]},"file":{"/etc/shadow":["read"]}}`, ErrTooPowerful},
		"silent":      {`{}`, ErrUnverified},
	} {
		c, _ := openwrt(t, x.acls, nil)
		if err := OpenWrt.ReadOnly(context.Background(), c); !errors.Is(err, x.want) {
			t.Errorf("%s: %v, want %v", name, err, x.want)
		}
	}
	c, _ := openwrt(t, wrtRights, nil)
	c.Secret = func(string) (string, error) { return "wrong", nil }
	if err := OpenWrt.ReadOnly(context.Background(), c); !errors.Is(err, ErrAuth) {
		t.Errorf("wrong password: %v", err)
	}
}

func TestOpenWrt(t *testing.T) {
	c, logins := openwrt(t, wrtRights, map[string]string{
		"system board": `{"hostname":"switch","model":"Example Switch 8","release":{"distribution":"OpenWrt","version":"24.10.0"}}`,
		"system info":  `{"uptime":90,"load":[32768,0,0],"memory":{"total":100,"free":10,"available":40},"root":{"total":1000,"used":950}}`,
		"network.device status": `{"eth0":{"type":"Network device","devtype":"ethernet","up":true,"carrier":true},
			"lan10":{"type":"Network device","devtype":"dsa","conduit":"eth0","up":true,"carrier":false},
			"lan2":{"type":"Network device","devtype":"dsa","conduit":"eth0","up":true,"carrier":true,"speed":"2500F","statistics":{"rx_bytes":5,"tx_bytes":6}},
			"lan3":{"type":"Network device","devtype":"dsa","conduit":"eth0","up":false},
			"br-lan":{"type":"bridge","devtype":"bridge","up":true,"statistics":{"rx_bytes":7,"tx_bytes":8}},
			"phy0-ap0":{"type":"Network device","devtype":"wlan","up":true}}`,
		"network.interface dump": `{"interface":[{"interface":"loopback","up":true},
			{"interface":"lan","up":true,"proto":"static","l3_device":"br-lan","ipv4-address":[{"address":"192.168.1.2","mask":24}]},
			{"interface":"wan","up":false,"autostart":true,"proto":"pppoe","errors":[{"code":"AUTH_FAILED"}]},
			{"interface":"wan6","up":false,"autostart":true,"proto":"dhcpv6"},{"interface":"spare","up":false,"autostart":false,"proto":"none"}]}`,
		"iwinfo devices":   `{"devices":["phy0-ap0"]}`,
		"iwinfo info":      `{"ssid":"Home","channel":36,"frequency":5180}`,
		"iwinfo assoclist": `{"results":[{},{}]}`,
	})
	for range 2 {
		s, err := OpenWrt.Fetch(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		if s.Summary != "Example Switch 8, 1 of 3 ports connected, 2 Wi-Fi devices, load 0.50" || s.Nodes[0].Memory != 60 || s.Nodes[0].Uptime != 90 {
			t.Errorf("summary %q node %+v", s.Summary, s.Nodes[0])
		}
		var names []string
		for _, l := range s.Links {
			names = append(names, l.Name+" "+l.State)
		}
		if want := []string{"wan bad", "wan6 down", "lan up", "spare off", "lan2 up", "lan3 off", "lan10 down", "Home up"}; !slices.Equal(names, want) {
			t.Errorf("links %q", names)
		}
		if l := link(s, "lan2"); l.Detail != "2.5 Gbit/s" || l.In != 5 {
			t.Errorf("lan2 %+v", l)
		}
		if link(s, "lan").In != 7 || link(s, "wan").In != -1 || link(s, "Home").Detail != "5 GHz, channel 36, 2 devices" {
			t.Errorf("links %+v", s.Links)
		}
		if !has(s, "bad", "wan is down (auth failed)") || !has(s, "bad", "95% full") || len(s.Issues) != 2 {
			t.Errorf("issues %+v", s.Issues)
		}
	}
	if *logins != 1 {
		t.Errorf("signed in %d times, want once", *logins)
	}
	c.session = "expired"
	if _, err := OpenWrt.Fetch(context.Background(), c); err != nil || *logins != 2 {
		t.Errorf("after the session expired: %v, %d sign-ins", err, *logins)
	}
}

func TestOpenWrtUpdates(t *testing.T) {
	old := wrtReleases
	defer func() { wrtReleases = old }()
	releases := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"stable_version":"24.10.2","oldstable_version":"23.05.5"}`)
	}))
	defer releases.Close()
	check := func(version string, items, notes int) {
		t.Helper()
		c, _ := openwrt(t, wrtRights, map[string]string{"system board": `{"release":{"distribution":"OpenWrt","version":"` + version + `"}}`})
		u, err := OpenWrt.Updates(context.Background(), c, false)
		if err != nil || len(u.Items) != items || len(u.Notes) != notes {
			t.Errorf("%s: %+v %v", version, u, err)
		}
	}
	wrtReleases = releases.URL
	check("24.10.0", 1, 1)
	check("24.10.2", 0, 1)
	check("SNAPSHOT", 0, 2)
	wrtReleases = "http://127.0.0.1:1"
	check("24.10.0", 0, 2)
}

// ---------- Omada ----------

// omada answers changes with the error code in refuse, and reads from answers.
func omada(t *testing.T, refuse string, answers map[string]string) (*Client, *int) {
	logins := 0
	return client(t, func(w http.ResponseWriter, r *http.Request) {
		say := func(code, result string) {
			_, _ = io.WriteString(w, `{"errorCode":`+code+`,"msg":"x","result":`+result+`}`)
		}
		switch {
		case r.URL.Path == "/api/info":
			say("0", `{"controllerVer":"6.4.0","omadacId":"abc"}`)
		case r.URL.Path == "/openapi/authorize/token":
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in["client_secret"] != "secret" || in["omadacId"] != "abc" {
				say("-44106", "null")
				return
			}
			logins++
			say("0", `{"accessToken":"good"}`)
		case r.Header.Get("Authorization") != "AccessToken=good":
			say("-44112", "null")
		case r.Method != "GET":
			say(refuse, "null")
		default:
			if a, ok := answers[strings.TrimPrefix(r.URL.Path, "/openapi/v1/abc")]; ok {
				say("0", a)
			} else {
				say("-1", "null")
			}
		}
	}), &logins
}

const omadaLab = `{"totalRows":1,"data":[{"siteId":"s1","name":"Home"}]}`

func TestOmadaReadOnly(t *testing.T) {
	for code, want := range map[string]error{
		"-1007": nil, "-1001": ErrTooPowerful, "-39006": ErrTooPowerful, "0": ErrTooPowerful, "-99": ErrUnverified,
	} {
		c, _ := omada(t, code, map[string]string{"/sites": omadaLab})
		if err := Omada.ReadOnly(context.Background(), c); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", code, err, want)
		}
	}
	c, _ := omada(t, "-1007", map[string]string{"/sites": `{"totalRows":0,"data":[]}`})
	if err := Omada.ReadOnly(context.Background(), c); err == nil {
		t.Error("accepted an app without sites, which can't be checked")
	}
	c.session, c.Secret = "", func(string) (string, error) { return "wrong", nil }
	if err := Omada.ReadOnly(context.Background(), c); !errors.Is(err, ErrAuth) {
		t.Errorf("wrong secret: %v", err)
	}
}

func TestOmada(t *testing.T) {
	c, logins := omada(t, "-1007", map[string]string{
		"/sites": omadaLab,
		"/sites/s1/devices": `{"totalRows":4,"data":[
			{"name":"Router","mac":"00-00-5E-00-53-01","type":"gateway","modelName":"ER1","ip":"192.168.1.1","status":1,"uptime":"4day(s) 1h 0m 5s","cpuUtil":7,"memUtil":40,"firmwareVersion":"1.0.0"},
			{"name":"Attic","mac":"00-00-5E-00-53-02","type":"ap","status":0},
			{"name":"Attic","mac":"00-00-5E-00-53-03","type":"ap","status":1,"uptime":"0 days 00:44:09"},
			{"name":"New","mac":"00-00-5E-00-53-04","type":"switch","status":2}]}`,
		"/sites/s1/dashboard/overview-diagram": `{"totalClientNum":12,"wirelessClientNum":9}`,
		"/sites/s1/gateways/00-00-5E-00-53-01/wan-status": `[{"name":"WAN1","mode":0,"status":1,"internetState":0,"ip":"192.0.2.5","rx":10,"tx":20},
			{"name":"WAN2","mode":0,"status":0},{"name":"LAN1","mode":1,"status":1}]`,
		"/sites/s1/devices/00-00-5E-00-53-01/latest-firmware-info": `{"curFwVer":"1.0.0","lastFwVer":"1.1.0"}`,
		"/sites/s1/devices/00-00-5E-00-53-02/latest-firmware-info": `{"curFwVer":"2.0.0","lastFwVer":"2.0.0"}`,
	})
	c.session = "abc expired"
	s, err := Omada.Fetch(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if *logins != 1 {
		t.Errorf("signed in %d times, want once", *logins)
	}
	if s.Version != "6.4.0" || s.Summary != "2 of 4 devices connected, 12 clients (9 on Wi-Fi)" || len(s.Nodes) != 3 {
		t.Errorf("version %q summary %q nodes %+v", s.Version, s.Summary, s.Nodes)
	}
	if n := s.Nodes[0]; n.CPU != 7 || n.Memory != 40 || n.Uptime != 4*86400+3605 {
		t.Errorf("router %+v", n)
	}
	if n := s.Nodes[2]; n.Name != "Attic (00-00-5E-00-53-03)" || n.CPU != -1 || n.Uptime != 44*60+9 {
		t.Errorf("second access point %+v", n)
	}
	if l := link(s, "Router"); l.Detail != "Gateway, ER1, 192.168.1.1, firmware 1.0.0" || l.State != "up" {
		t.Errorf("router %+v", l)
	}
	if link(s, "WAN1").State != "warn" || link(s, "WAN2").State != "down" || link(s, "LAN1").Name != "" {
		t.Errorf("links %+v", s.Links)
	}
	if !has(s, "bad", "Attic is disconnected") || !has(s, "bad", "no working internet") || !has(s, "warn", "no internet") {
		t.Errorf("issues %+v", s.Issues)
	}

	u, err := Omada.Updates(context.Background(), c, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Items) != 1 || u.Items[0].To != "1.1.0" || len(u.Notes) != 2 || !strings.Contains(u.Notes[1], "Attic") {
		t.Errorf("updates %+v", u)
	}
}

func TestNatural(t *testing.T) {
	l := []string{"lan10", "lan2", "wan", "lan", "lan02b"}
	slices.SortFunc(l, natural)
	if want := []string{"lan", "lan2", "lan02b", "lan10", "wan"}; !slices.Equal(l, want) {
		t.Errorf("%q", l)
	}
}

func TestOmadaControl(t *testing.T) {
	const denied, bad, nobody = "-1007", "-1001", "-41002"
	for _, x := range []struct {
		name            string
		clients, others string
		want            error
	}{
		{"the role from the page", nobody, denied, nil},
		{"a viewer", denied, denied, ErrReadOnly},
		{"an admin", nobody, bad, ErrTooMuch},
		{"another right only", denied, bad, ErrTooMuch},
		{"an unknown answer", nobody, "-99", ErrUnverified},
		{"an unknown answer about clients", "-99", denied, ErrUnverified},
	} {
		c := client(t, omadaRole(func(path string) string {
			if strings.Contains(path, "/clients/") {
				return x.clients
			}
			return x.others
		}))
		if err := omadaControl(context.Background(), c); !errors.Is(err, x.want) {
			t.Errorf("%s: %v, want %v", x.name, err, x.want)
		}
	}
	// Each of the other rights alone is too much.
	for _, p := range omadaProbes([]omadaSite{{ID: "s1"}}) {
		c := client(t, omadaRole(func(path string) string {
			switch {
			case strings.Contains(path, "/clients/"):
				return nobody
			case strings.HasSuffix(path, p):
				return bad
			}
			return denied
		}))
		if err := omadaControl(context.Background(), c); !errors.Is(err, ErrTooMuch) {
			t.Errorf("accepted a role that may change %s: %v", p, err)
		}
	}
}

// omadaRole is a controller with one site that answers each change with a code.
func omadaRole(code func(path string) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		n, result := "0", omadaLab
		switch {
		case r.URL.Path == "/api/info":
			result = `{"omadacId":"abc"}`
		case r.URL.Path == "/openapi/authorize/token":
			result = `{"accessToken":"good"}`
		case r.Method == "POST":
			n, result = code(r.URL.Path), "null"
		}
		_, _ = io.WriteString(w, `{"errorCode":`+n+`,"msg":"x","result":`+result+`}`)
	}
}

func TestOmadaDevices(t *testing.T) {
	now := time.Now().UnixMilli()
	old := now - 40*24*3600*1000
	c, _ := omada(t, "-1007", map[string]string{
		"/sites": omadaLab,
		"/sites/s1/clients": `{"totalRows":3,"data":[
			{"mac":"AA-1","name":"Phone","ip":"192.168.1.20","ssid":"Home","wireless":true},
			{"mac":"AA-2","hostName":"camera","wireless":true,"blockDisable":true},
			{"mac":"AA-3","name":"Server","wireless":false}]}`,
		"/sites/s1/insight/clients": fmt.Sprintf(`{"totalRows":7,"data":[
			{"mac":"aa-1","name":"Phone","wireless":true,"lastSeen":%[1]d},
			{"mac":"AA-3","name":"Server","wireless":false,"lastSeen":%[1]d},
			{"mac":"AA-4","name":"Tablet","wireless":true,"lastSeen":%[1]d},
			{"mac":"AA-5","name":"Old phone","wireless":true,"lastSeen":%[2]d},
			{"mac":"AA-6","name":"Old and blocked","wireless":true,"block":true,"lastSeen":%[2]d},
			{"mac":"AA-7","name":"Wired and blocked","wireless":false,"block":true,"lastSeen":%[1]d},
			{"mac":"AA-8","wireless":true,"lastSeen":%[1]d}]}`, now, old),
	})
	list, err := omadaDevices(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range list {
		got = append(got, fmt.Sprint(d.ID, " ", d.Name, " ", d.Online, " ", d.Blocked, " ", d.Fixed != ""))
	}
	want := []string{
		"s1/AA-6 Old and blocked false true false", "s1/AA-7 Wired and blocked false true false",
		"s1/AA-2 camera true false true", "s1/AA-1 Phone true false false", "s1/AA-8 AA-8 false false false", "s1/AA-4 Tablet false false false",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s", strings.Join(got, "\n"))
	}
	if d := list[3]; d.IP != "192.168.1.20" || d.Network != "Home" || d.Site != "" {
		t.Errorf("%+v", d)
	}
}
