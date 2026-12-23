package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func client(t *testing.T, h http.HandlerFunc) *Client {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return &Client{Base: s.URL, Secret: func(string) (string, error) { return "secret", nil }, HTTP: NewHTTP("")}
}

// procyon answers like Procyon's /api/mcp: each tool's result is JSON in a text block.
func procyon(t *testing.T, tools string, results map[string]string, stream bool) *Client {
	return client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(401)
			return
		}
		var in struct {
			Method string
			Params struct{ Name string }
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		var out string
		switch in.Method {
		case "tools/list":
			out = `{"jsonrpc":"2.0","id":1,"result":{"tools":` + tools + `}}`
		case "initialize":
			out = `{"jsonrpc":"2.0","id":1,"result":{"serverInfo":{"name":"procyon","version":"1.2.3"}}}`
		default:
			res, ok := results[in.Params.Name]
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{
				"content": []any{map[string]any{"type": "text", "text": res}}, "isError": !ok}})
			out = string(b)
		}
		if stream {
			out = "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\nevent: message\ndata: " + out + "\n\n"
		}
		_, _ = io.WriteString(w, out)
	})
}

func has(s *Snapshot, level, part string) bool {
	for _, i := range s.Issues {
		if i.Level == level && strings.Contains(i.Text, part) {
			return true
		}
	}
	return false
}

func TestProcyon(t *testing.T) {
	results := map[string]string{
		"system_info":  `{"hostname":"nas"}`,
		"monitor_now":  `{"cpu":"12.5%","memory":"4.0 GB of 16.0 GB (25.0%)"}`,
		"list_apps":    `[{"name":"jellyfin","title":"Jellyfin","state":"running","status":"Up 2 days"},{"name":"x","state":"exited"},{"name":"y","state":"unhealthy"}]`,
		"storage_pool": `{"mounted":false,"data":[],"parity":[]}`,
		"storage_disks": `{"disks":[{"name":"sda","kind":"hdd","partitions":[{"usage":{"size":1000,"used":400}}],
			"smart":{"status":"failing","temp":41,"warnings":["5 bad sectors"]}}]}`,
		"doctor_check": `{"results":[{"title":"Backups","status":"warn","summary":"None set up"},{"title":"Old","status":"fail","dismissed":"2026-01-01"},{"title":"Fine","status":"ok"}]}`,
		"ups_status":   `{"mode":"usb","model":"Back-UPS 1500","chargePercent":62,"runtimeSeconds":900,"loadPercent":31,"flags":["OB","DISCHRG"]}`,
	}
	for _, stream := range []bool{false, true} {
		s, err := Procyon.Fetch(context.Background(), procyon(t, "[]", results, stream))
		if err != nil {
			t.Fatal(err)
		}
		if n := s.Nodes[0]; n.Name != "nas" || n.CPU != 12.5 || n.Memory != 25 || s.Version != "1.2.3" {
			t.Errorf("node %+v version %q", n, s.Version)
		}
		if s.Summary != "1 of 3 apps running, 1 with a problem" {
			t.Errorf("summary %q", s.Summary)
		}
		if len(s.Stores) != 1 || s.Stores[0].State != "bad" || s.Stores[0].Used != 400 || s.Stores[0].Temp != 41 {
			t.Errorf("stores %+v", s.Stores)
		}
		if len(s.UPS) != 1 || s.UPS[0] != (UPS{ID: "ups/usb", Name: "Back-UPS 1500", State: UPSBattery, Charge: 62, Runtime: 900, Load: 31, Detail: "OB DISCHRG"}) {
			t.Errorf("ups %+v", s.UPS)
		}
		if !has(s, "warn", "Backups") || has(s, "bad", "Old") || !has(s, "bad", "62%") || has(s, "warn", "didn't return") {
			t.Errorf("issues %+v", s.Issues)
		}
	}
	// An old reading must not look like a power cut that is happening now.
	results["ups_status"] = `{"mode":"nut","error":"no answer","chargePercent":62,"flags":["OB"]}`
	if s, err := Procyon.Fetch(context.Background(), procyon(t, "[]", results, false)); err != nil || len(s.UPS) != 1 || s.UPS[0].State != UPSUnknown || has(s, "bad", "battery") {
		t.Errorf("stale ups: %v %+v", err, s)
	}
	results["ups_status"] = `{"mode":"","note":"No UPS is set up."}`
	if s, err := Procyon.Fetch(context.Background(), procyon(t, "[]", results, false)); err != nil || len(s.UPS) != 0 {
		t.Errorf("no ups: %v %+v", err, s)
	}
	delete(results, "storage_disks")
	s, err := Procyon.Fetch(context.Background(), procyon(t, "[]", results, false))
	if err != nil || !has(s, "warn", "didn't return disks") {
		t.Errorf("a missing tool wasn't reported: %v %+v", err, s)
	}
}

func TestProcyonReadOnly(t *testing.T) {
	for tools, want := range map[string]error{
		`[{"name":"a","annotations":{"readOnlyHint":true}}]`:                                                   nil,
		`[{"name":"a","annotations":{"readOnlyHint":true}},{"name":"b","annotations":{"readOnlyHint":false}}]`: ErrTooPowerful,
		`[{"name":"a"}]`: ErrTooPowerful,
		`[]`:             ErrUnverified,
	} {
		if err := Procyon.ReadOnly(context.Background(), procyon(t, tools, nil, false)); !errors.Is(err, want) {
			t.Errorf("%s: %v", tools, err)
		}
	}
}

func unraid(t *testing.T, answers map[string]string) *Client {
	return client(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		for k, v := range answers {
			if strings.HasPrefix(in.Query, "{"+k+"{") {
				_, _ = io.WriteString(w, `{"data":`+v+`}`)
				return
			}
		}
		_, _ = io.WriteString(w, `{"errors":[{"message":"Forbidden resource","extensions":{"code":"FORBIDDEN"}}]}`)
	})
}

func TestUnraid(t *testing.T) {
	s, err := Unraid.Fetch(context.Background(), unraid(t, map[string]string{
		"info": `{"info":{"os":{"hostname":"tower","uptime":"2026-01-01T00:00:00Z"},"versions":{"core":{"unraid":"7.3.1","api":"4.37.16+ab12"}}}}`,
		"metrics": `{"metrics":{"cpu":{"percentTotal":34.2},"memory":{"percentTotal":58},"temperature":{"sensors":[
			{"name":"k10temp-pci-00c3 Tctl","type":"CUSTOM","current":{"value":87.6,"unit":"CELSIUS"}},{"name":"nct6798 AUXTIN","type":"CUSTOM","current":{"value":127,"unit":"CELSIUS"}}]}}}`,
		"notifications": `{"notifications":{"list":[{"title":"Unraid Disk 1 SMART health [197]","subject":"Warning [TOWER] - current pending sector is 2","description":"X (sdb)"},
			{"title":"Docker update","subject":"Notice","description":""}]}}`,
		"array": `{"array":{"state":"STARTED","capacity":{"kilobytes":{"used":"92","total":"100"}},"parityCheckStatus":{"running":true,"progress":40},
			"parities":[{"name":"parity2","status":"DISK_NP"}],
			"disks":[{"name":"disk1","status":"DISK_OK","temp":47,"warning":45,"critical":55,"numErrors":"0","fsSize":10,"fsUsed":"5","isSpinning":true},
				{"name":"disk2","status":"DISK_DSBL","temp":null,"numErrors":3}],"caches":[]}}`,
		"docker":     `{"docker":{"containers":[{"names":["/web"],"state":"RUNNING","status":"Up 3 hours (unhealthy)"},{"names":["/db"],"state":"RUNNING","status":"Up"}]}}`,
		"upsDevices": `{"upsDevices":[{"id":"Back-UPS","name":"Back-UPS","status":"ONLINE REPLACEBATT","battery":{"chargeLevel":100,"estimatedRuntime":2400},"power":{"loadPercentage":18}}]}`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if n := s.Nodes[0]; n.Name != "tower" || n.CPU != 34.2 || n.Memory != 58 || n.Uptime <= 0 {
		t.Errorf("node %+v", n)
	}
	if s.Summary != "Array started, parity check 40%, 1 of 2 containers running, 1 with a problem" {
		t.Errorf("summary %q", s.Summary)
	}
	if s.Nodes[0].Temp != 88 || !has(s, "warn", "processor is at 88") || !has(s, "bad", "Disk 1 SMART health [197]: current pending sector is 2") || has(s, "bad", "Notice") {
		t.Errorf("temp %d, issues %+v", s.Nodes[0].Temp, s.Issues)
	}
	if len(s.UPS) != 1 || s.UPS[0].State != UPSOnline || s.UPS[0].Runtime != 2400 || s.UPS[0].Load != 18 || !has(s, "warn", "new battery") {
		t.Errorf("ups %+v, issues %+v", s.UPS, s.Issues)
	}
	if len(s.Stores) != 3 || s.Stores[0].Used != 92*1024 {
		t.Errorf("an empty slot was listed, or sizes are off: %+v", s.Stores)
	}
	if !has(s, "warn", "array is 92% full") || !has(s, "warn", "disk1 is at 47") || !has(s, "bad", "disk2 has 3 errors") || !has(s, "bad", "disk2 has a problem") {
		t.Errorf("issues %+v", s.Issues)
	}
}

func TestUnraidReadOnly(t *testing.T) {
	for me, want := range map[string]error{
		`{"roles":["VIEWER"],"permissions":[{"resource":"ARRAY","actions":["READ_ANY"]}]}`:   nil,
		`{"roles":["ADMIN"],"permissions":[]}`:                                               ErrTooPowerful,
		`{"roles":["VIEWER"],"permissions":[{"resource":"ARRAY","actions":["UPDATE_ANY"]}]}`: ErrTooPowerful,
		`{"roles":[],"permissions":[]}`:                                                      ErrUnverified,
	} {
		if err := Unraid.ReadOnly(context.Background(), unraid(t, map[string]string{"me": `{"me":` + me + `}`})); !errors.Is(err, want) {
			t.Errorf("%s: %v", me, err)
		}
	}
	if err := Unraid.ReadOnly(context.Background(), unraid(t, nil)); !errors.Is(err, ErrUnverified) {
		t.Errorf("no answer: %v", err)
	}
}

// The credential must never reach an address the owner didn't type.
func TestNoRedirects(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example.com/x", http.StatusFound)
	})
	if _, err := c.Do(context.Background(), "GET", "/", nil, nil); err == nil || !strings.Contains(err.Error(), "https://elsewhere.example.com") {
		t.Errorf("got %v", err)
	}
}

func TestPin(t *testing.T) {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer s.Close()
	get := func(pin string) error {
		c := &Client{Base: s.URL, HTTP: NewHTTP(pin)}
		_, err := c.Do(context.Background(), "GET", "/", nil, nil)
		return err
	}
	if err := get(fingerprint(s.Certificate())); err != nil {
		t.Errorf("the accepted certificate was refused: %v", err)
	}
	var pin *PinError
	if err := get(strings.Repeat("0", 64)); !errors.As(err, &pin) {
		t.Errorf("another certificate got through: %v", err)
	}
	if get("") == nil {
		t.Error("an unknown certificate got through without a pin")
	}
}

func TestUPSState(t *testing.T) {
	for words, want := range map[string]string{
		"ONLINE": UPSOnline, "Online": UPSOnline, "TRIM ONLINE": UPSOnline, "OL CHRG": UPSOnline,
		"ONBATT": UPSBattery, "OB DISCHRG": UPSBattery, "ONBATT LOWBATT": UPSLow, "OB LB": UPSLow,
		"OFF": UPSOff, "": UPSUnknown, "COMMLOST": UPSUnknown, "ONBATT COMMLOST": UPSUnknown, "CAL ONBATT": UPSUnknown,
		"ONLINE ONBATT": UPSUnknown, "SHUTTING DOWN": UPSUnknown, "OL LB": UPSOnline,
	} {
		if got := upsState(strings.Fields(words), 80); got != want {
			t.Errorf("%q: got %s, want %s", words, got, want)
		}
	}
	if upsState([]string{"OB"}, 9) != UPSLow || upsState([]string{"OB"}, -1) != UPSBattery || upsState([]string{"OL"}, 5) != UPSOnline {
		t.Error("the charge was misread")
	}
}

func TestUnraidUPSWords(t *testing.T) {
	for status, want := range map[string]string{
		"Online": UPSOnline, "On Battery": UPSBattery, "On Battery, Low Battery": UPSLow, "On Battery Low Battery": UPSLow, "ONBATT LOWBATT": UPSLow,
		"Low Battery": UPSUnknown, "Offline": UPSUnknown, "Replace Battery": UPSUnknown, "Online Replace Battery": UPSOnline,
	} {
		if got := upsState(unraidUPS(status), 80); got != want {
			t.Errorf("%q: got %s, want %s", status, got, want)
		}
	}
}

func TestIssueKeys(t *testing.T) {
	var a, b Snapshot
	a.Hot("Disk sda", 51, 50, 60)
	b.Hot("Disk sda", 63, 50, 60)
	b.Hot("Disk sdb", 63, 50, 60)
	if a.Issues[0].Key != b.Issues[0].Key || b.Issues[0].Key == b.Issues[1].Key {
		t.Errorf("%+v %+v", a.Issues, b.Issues)
	}
	if a.Issues[0].Level != "warn" || b.Issues[0].Level != "bad" || a.Hot("Disk sda", 49, 50, 60) != "" {
		t.Error("wrong levels")
	}
}

func TestAPIAtLeast(t *testing.T) {
	for v, want := range map[string]bool{"4.37.6": true, "4.37.16+a1b2": true, "4.38.0": true, "5.0.0": true, "4.37.5": false, "4.9.9": false, "": false, "4.37": false, "x": false} {
		if apiAtLeast(v, 4, 37, 6) != want {
			t.Errorf("%q", v)
		}
	}
}

func TestProxmoxDisks(t *testing.T) {
	answers := map[string]string{
		"/version":              `{"version":"9.1"}`,
		"/cluster/resources":    `[{"type":"node","node":"pve1","status":"online","cpu":0.1,"mem":1,"maxmem":4},{"type":"node","node":"pve2","status":"offline"}]`,
		"/nodes/pve1/disks/zfs": `[{"name":"rpool","health":"DEGRADED","size":100,"alloc":40}]`,
		"/nodes/pve1/disks/list": `[{"devpath":"/dev/sda","model":"X","health":"PASSED","wearout":93},{"devpath":"/dev/sdb","health":"FAILED!","wearout":"N/A"},
			{"devpath":"/dev/nvme0n1","health":"PASSED","wearout":4},{"devpath":"/dev/sdc","health":"UNKNOWN","wearout":"N/A"}]`,
	}
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if a, ok := answers[strings.TrimPrefix(r.URL.Path, "/api2/json")]; ok {
			_, _ = io.WriteString(w, `{"data":`+a+`}`)
			return
		}
		w.WriteHeader(500)
	})
	c.Secret = func(n string) (string, error) { return map[string]string{"tokenId": "den@pve!x", "token": "s"}[n], nil }
	s, err := Proxmox.Fetch(context.Background(), c)
	if err != nil || !has(s, "bad", "rpool on pve1 is degraded") || !has(s, "bad", "pve2 is offline") {
		t.Fatalf("%v %+v", err, s)
	}
	d, err := Proxmox.Disks(context.Background(), c, s)
	if err != nil || len(d.Stores) != 4 || len(d.Issues) != 2 || !has(d, "bad", "sdb on pve1 is failing") || !has(d, "warn", "nvme0n1 on pve1 has 4%") {
		t.Fatalf("%v %+v", err, d)
	}
	for i, want := range []string{"ok", "bad", "warn", "idle"} {
		if d.Stores[i].State != want {
			t.Errorf("%s: %s", d.Stores[i].Name, d.Stores[i].State)
		}
	}
}

// The cluster's list has a node's load only when the token may see it there.
func TestProxmoxLoad(t *testing.T) {
	refuse := true
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		switch p := strings.TrimPrefix(r.URL.Path, "/api2/json"); {
		case p == "/version":
			_, _ = io.WriteString(w, `{"data":{"version":"9.1"}}`)
		case p == "/cluster/resources":
			_, _ = io.WriteString(w, `{"data":[{"type":"node","node":"pve1","status":"online"},{"type":"node","node":"pve2","status":"online","cpu":0,"mem":0,"maxmem":0},
				{"type":"node","node":"pve3","status":"online","cpu":0,"mem":1,"maxmem":4}]}`)
		case strings.HasSuffix(p, "/status") && !refuse:
			_, _ = io.WriteString(w, `{"data":{"cpu":0.25,"memory":{"used":3,"total":4},"uptime":7}}`)
		case strings.HasSuffix(p, "/status"):
			w.WriteHeader(403)
		default:
			_, _ = io.WriteString(w, `{"data":[]}`)
		}
	})
	c.Secret = func(n string) (string, error) { return map[string]string{"tokenId": "den@pve!x", "token": "s"}[n], nil }
	s, err := Proxmox.Fetch(context.Background(), c)
	if err != nil || s.Nodes[0].CPU != -1 || s.Nodes[1].CPU != -1 || s.Nodes[2].CPU != 0 || s.Nodes[2].Memory != 25 {
		t.Fatalf("%v %+v", err, s)
	}
	if n := strings.Join(s.Notes, " "); !strings.Contains(n, "CPU and memory of pve1, pve2. The token needs Sys.Audit") {
		t.Error(n)
	}
	refuse = false
	if s, err = Proxmox.Fetch(context.Background(), c); err != nil || s.Nodes[0].CPU != 25 || s.Nodes[1].Memory != 75 || s.Nodes[0].Uptime != 7 {
		t.Fatalf("%v %+v", err, s)
	}
}
