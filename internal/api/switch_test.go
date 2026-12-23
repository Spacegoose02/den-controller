package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// wrt is a stand-in OpenWrt with the undo helper.
type wrt struct {
	mu         sync.Mutex
	acls       string
	open       bool
	result     string // how the last change ended
	tried      []string
	vlans, was []map[string]any
	port, held map[string]any
}

func (o *wrt) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var in struct{ Params []json.RawMessage }
	b, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(b, &in)
	type m = map[string]any
	var session, object, method string
	var a m
	for i, to := range []any{&session, &object, &method, &a} {
		_ = json.Unmarshal(in.Params[i], to)
	}
	say := func(v any) { _ = json.NewEncoder(w).Encode(m{"result": []any{0, v}}) }
	switch object + " " + method {
	case "session login":
		if a["username"] != "den-control" || a["password"] != "wrt-secret" {
			_ = json.NewEncoder(w).Encode(m{"result": []any{6}})
			return
		}
		say(m{"ubus_rpc_session": "s1", "acls": json.RawMessage(o.acls)})
	case "den-switch state":
		x := m{"status": "ok", "version": 1, "ready": true, "open": nil, "last": nil, "old": false,
			"bridges": []m{{"name": "br-lan", "live": true, "used": []string{"lan"}, "vlans": o.vlans, "ports": []m{o.port, {"name": "lan2", "odd": true, "tagged": []int{}}}}}}
		if o.open {
			x["open"] = m{"id": fwChange, "left": 80}
		} else if o.result != "" {
			x["last"] = m{"id": fwChange, "result": o.result, "at": 1}
		}
		say(x)
	case "den-switch try":
		o.tried = append(o.tried, a["do"].(string))
		o.open, o.was, o.held = true, slices.Clone(o.vlans), o.port
		switch a["do"] {
		case "port":
			o.port = m{"name": "lan1", "untagged": a["untagged"], "tagged": a["tagged"]}
		case "start", "add":
			id := a["vlan"]
			if a["do"] == "start" {
				id = 1
			}
			o.vlans = append(o.vlans, m{"id": id, "used": []string{}})
		case "remove":
			o.vlans = o.vlans[:len(o.vlans)-1]
		}
		say(m{"status": "ok", "id": fwChange})
	case "den-switch keep", "den-switch undo":
		if !o.open || a["id"] != fwChange {
			say(m{"status": "failed", "message": "this change is no longer open"})
			return
		}
		o.open, o.result = false, "kept"
		if method == "undo" {
			o.result, o.vlans, o.port = "undone", o.was, o.held
		}
		say(m{"status": "ok"})
	default:
		w.WriteHeader(404)
	}
}

func TestSwitch(t *testing.T) {
	r := newRig(t)
	r.ready()
	const good = `{"access-group":{"den-switch":["write"]},"ubus":{"session":["access","login"],"den-switch":["state","try","keep","undo"]}}`
	o := &wrt{vlans: []map[string]any{}, port: map[string]any{"name": "lan1", "untagged": 0, "tagged": []int{}}}
	ts := httptest.NewServer(o)
	defer ts.Close()
	if _, err := r.s.DB.Exec(`INSERT INTO systems (id,kind,name,url,pin,verified,created_at) VALUES ('s1','openwrt','Switch',?,'',1,0)`, ts.URL); err != nil {
		t.Fatal(err)
	}
	at := "/api/systems/s1"
	sw := at + "/switch"
	r.want(422, "GET", sw, nil) // controls are off
	r.want(200, "POST", "/api/vault/passphrase", map[string]string{"old": "", "new": "a vault passphrase"})

	// Only a login with exactly these rights is taken.
	key := map[string]any{"secrets": map[string]string{"username": "den-control", "password": "wrt-secret"}}
	for _, acls := range []string{
		strings.Replace(good, `"ubus":{`, `"ubus":{"file":["exec"],`, 1), strings.Replace(good, `"ubus":{`, `"uci":{"network":["write"]},"ubus":{`, 1),
		`{}`, strings.Replace(good, `"undo"`, `"session"`, 1),
	} {
		o.acls = acls
		r.want(422, "PUT", at+"/control", key)
	}
	o.acls = good
	r.want(200, "PUT", at+"/control", key)
	r.want(200, "GET", sw, nil)
	r.want(422, "GET", at+"/firewall", nil) // another sort of system

	do := func(status int, change map[string]any) map[string]any {
		change["bridge"] = "br-lan"
		return r.want(status, "POST", sw, change)
	}
	settle := func(status int, what string) map[string]any {
		return r.want(status, "POST", sw+"/"+what, map[string]any{"id": fwChange})
	}
	type m = map[string]any
	do(422, m{"do": "add", "vlan": 20}) // there are no VLANs yet
	do(422, m{"do": "port", "port": "lan1", "untagged": 0})
	if len(o.tried) > 0 {
		t.Error("a bad change was started")
	}
	if out := do(200, m{"do": "start"}); out["open"].(m)["text"] != "Set up VLANs on br-lan" {
		t.Error(out)
	}
	do(422, m{"do": "add", "vlan": 20}) // one at a time
	settle(200, "keep")
	do(200, m{"do": "add", "vlan": 20})
	settle(200, "keep")
	settle(422, "keep")

	// What can't work is refused before the device hears of it.
	n := len(o.tried)
	for _, x := range []m{
		{"do": "start"}, {"do": "wipe"}, {"do": "add", "vlan": 20}, {"do": "add", "vlan": 0}, {"do": "add", "vlan": 4095}, {"do": "remove", "vlan": 30},
		{"do": "port", "port": "lan1"}, {"do": "port", "port": "lan2", "untagged": 1}, {"do": "port", "port": "lan9", "untagged": 1},
		{"do": "port", "port": "lan1", "untagged": 30}, {"do": "port", "port": "lan1", "untagged": 1, "tagged": []int{1}}, {"do": "port", "port": "lan1", "untagged": 1, "tagged": []int{0}},
	} {
		do(422, x)
	}
	if len(o.tried) != n {
		t.Error("a bad change was started")
	}

	if out := do(200, m{"do": "port", "port": "lan1", "untagged": 1, "tagged": []int{20}}); out["open"].(m)["text"] != "Set lan1 to VLAN 1 untagged, VLAN 20 tagged" {
		t.Error(out)
	}
	if out := settle(200, "undo"); out["open"] != nil || o.port["untagged"] != 0 {
		t.Error(out, o.port)
	}
	do(200, m{"do": "remove", "vlan": 20})
	settle(200, "undo")
	if len(o.vlans) != 2 {
		t.Error(o.vlans)
	}

	log := r.want(200, "GET", "/api/audit", nil)["raw"].(string)
	for _, want := range []string{"Try switch change", "Keep switch change", "Undo switch change", "Remove VLAN 20 from br-lan"} {
		if !strings.Contains(log, want) {
			t.Errorf("the activity log lacks %q", want)
		}
	}
	if strings.Contains(log, "wrt-secret") {
		t.Error("the activity log holds a secret")
	}
}
