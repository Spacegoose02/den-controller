package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const (
	fwList   = "0b5d0b1c-6c51-4d3c-9f3a-1f1f4d1c0a01"
	fwRule   = "0b5d0b1c-6c51-4d3c-9f3a-1f1f4d1c0a03"
	fwChange = "0123456789abcdef0123456789abcdef"
)

// opn is a stand-in OPNsense with the undo helper.
type opn struct {
	mu            sync.Mutex
	menu, content string
	saved, result string // what an undo puts back, and how the last change ended
	open          bool
	refuse, stuck bool // OPNsense refuses the value, or can't load it
	deaf, cut     bool // it answers no more once a change is made
	keeps, undos  int
	old           bool // the helper is version 1
	unloaded      bool // the firewall refused its rules
	nets          *opnNets
	nat, natOn    bool // whether the key may switch port forwards, and the one there is
	// Rules: whether the key may switch them, and the one rule as saved, before
	// the change, and as loaded.
	rules             bool
	on, wasOn, loaded bool
}

func (o *opn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if u, p, _ := r.BasicAuth(); u != "key" || p != "opn-secret" {
		w.WriteHeader(401)
		return
	}
	if o.cut {
		panic(http.ErrAbortHandler)
	}
	var in struct{ Alias struct{ Content *string } }
	b, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(b, &in)
	say := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	type m = map[string]any
	path := strings.TrimPrefix(r.URL.Path, "/api/")
	if strings.HasPrefix(path, "interfaces/") {
		if o.nets == nil {
			w.WriteHeader(403)
			return
		}
		o.nets.serve(w, r.Method, strings.TrimPrefix(path, "interfaces/"), b)
		return
	}
	if get := r.Method == "GET"; get != (path == "core/menu/search" || path == "denundo/service/status" || path == "firewall/alias/export" || path == "firewall/filter/searchRule" || path == "firewall/d_nat/searchRule") {
		w.WriteHeader(400)
		return
	}
	switch path {
	case "core/menu/search":
		_, _ = io.WriteString(w, "["+o.menu+"]")
	case "denundo/service/status":
		id, left := "", 0
		if o.open {
			id, left = fwChange, 80
		}
		if o.old {
			say(m{"status": "ok", "version": 1, "ready": true, "open": o.open, "id": id, "left": left, "last": m{}})
			return
		}
		if o.nets != nil {
			say(m{"status": "ok", "version": 3, "system": o.nets.system, "pending": o.nets.pending, "ready": true, "loaded": true, "open": o.open, "id": id, "left": left, "last": m{"id": fwChange, "result": o.result, "at": 1}})
			return
		}
		say(m{"status": "ok", "version": 2, "ready": true, "loaded": !o.unloaded, "open": o.open, "id": id, "left": left, "last": m{"id": fwChange, "result": o.result, "at": 1}})
	case "denundo/service/start/90":
		if o.nets != nil {
			o.nets.saved = o.nets.list
		}
		o.open, o.saved, o.wasOn = true, o.content, o.on
		say(m{"status": "started", "id": fwChange})
	case "denundo/service/keep/" + fwChange:
		o.keeps++
		if !o.open {
			say(m{"status": "failed", "message": "This change is no longer open"})
			return
		}
		o.open, o.result = false, "kept"
		say(m{"status": "kept"})
	case "denundo/service/undo/" + fwChange:
		o.undos++
		if o.nets != nil {
			o.nets.list, o.nets.pending = o.nets.saved, false
		}
		o.open, o.result, o.content = false, "undone", o.saved
		o.on, o.loaded = o.wasOn, o.wasOn
		say(m{"status": "undoing"})
	case "firewall/alias/export":
		say(m{"aliases": m{"alias": m{
			fwList:                                 m{"enabled": "1", "name": "blocked", "type": "network", "content": o.content, "description": "Kept out"},
			"0b5d0b1c-6c51-4d3c-9f3a-1f1f4d1c0a02": m{"enabled": "1", "name": "feed", "type": "urltable", "content": "https://example.com/feed", "password": "feed-secret"},
		}}})
	case "firewall/alias/setItem/none":
		say(m{"result": "failed"})
	case "firewall/alias/setItem/" + fwList:
		if o.refuse || in.Alias.Content == nil {
			say(m{"result": "failed", "validations": m{"alias.content": "Entry is not a network."}})
			return
		}
		o.content = *in.Alias.Content
		say(m{"result": "saved"})
	case "firewall/alias/reconfigure":
		o.cut = o.deaf
		if o.stuck {
			w.WriteHeader(500)
			say(m{"errorMessage": "The rules can't be loaded"})
			return
		}
		say(m{"status": "ok"})
	case "firewall/filter/searchRule":
		if !o.rules {
			w.WriteHeader(403)
			return
		}
		rule := m{"uuid": fwRule, "enabled": "0", "action": "block", "interface": "lan", "%interface": "LAN", "direction": "in", "%direction": "In",
			"%ipprotocol": "IPv4", "ipprotocol": "inet", "protocol": "TCP", "source_net": "blocked", "source_not": "0", "destination_net": "wanip", "destination_not": "1",
			"destination_port": "443", "description": "Keep out", "alias_meta_destination_net": []m{{"value": "wanip", "%value": "W&amp;N address"}}}
		if o.on {
			rule["enabled"] = "1"
		}
		if o.loaded && r.URL.Query().Get("show_all") == "1" {
			rule["pf_rules"] = 2
		}
		say(m{"rows": []m{rule, {"uuid": "", "legacy": true, "is_automatic": true, "interface": []string{}, "enabled": "1"}, {"legacy": true, "is_automatic": false}}})
	case "firewall/filter/toggleRule/" + fwRule + "/1", "firewall/filter/toggleRule/" + fwRule + "/0":
		o.on = strings.HasSuffix(path, "1")
		say(m{"result": map[bool]string{true: "Enabled", false: "Disabled"}[o.on], "changed": true})
	case "firewall/filter/apply":
		if !o.stuck {
			o.loaded = o.on
		}
		say(m{"status": "OK\n\n"})
	case "firewall/d_nat/searchRule":
		if !o.nat {
			w.WriteHeader(403)
			return
		}
		say(m{"rows": []m{
			{"uuid": "lockout_1", "is_automatic": true},
			{"uuid": fwRule, "disabled": map[bool]string{true: "", false: "1"}[o.natOn], "nordr": "0", "interface": "wan", "%interface": "WAN", "ipprotocol": "inet", "%ipprotocol": "IPv4",
				"protocol": "tcp", "%protocol": "TCP", "source.network": "", "source.not": "", "destination.network": "wanip", "destination.port": "8080",
				"alias_meta_destination.network": []m{{"value": "wanip", "%value": "WAN address"}}, "target": "192.168.1.50", "local-port": "80", "descr": "Web"},
		}})
	case "firewall/d_nat/toggleRule/" + fwRule + "/1", "firewall/d_nat/toggleRule/" + fwRule + "/0":
		o.natOn = strings.HasSuffix(path, "0")
		say(m{"result": map[bool]string{true: "Enabled", false: "Disabled"}[o.natOn]})
	case "firewall/d_nat/apply":
		o.unloaded = o.stuck
		say(m{"status": "OK\n\n"})
	case "firewall/filter/flushInspectCache":
		say(m{"status": "ok"})
	default:
		w.WriteHeader(403)
	}
}

func TestFirewall(t *testing.T) {
	r := newRig(t)
	r.ready()
	const good = `{"Url":"/index.php?logout"},{"Url":"/ui/core/license"},{"Url":"/ui/firewall/alias"},{"Url":"/ui/firewall/alias/*"}`
	o := &opn{menu: good, content: "192.0.2.1\n198.51.100.0/24"}
	ts := httptest.NewServer(o)
	defer ts.Close()
	if _, err := r.s.DB.Exec(`INSERT INTO systems (id,kind,name,url,pin,verified,created_at) VALUES ('s1','opnsense','Firewall',?,'',1,0)`, ts.URL); err != nil {
		t.Fatal(err)
	}
	at := "/api/systems/s1"
	fw := at + "/firewall"
	r.want(422, "GET", fw, nil) // controls are off
	r.want(200, "POST", "/api/vault/passphrase", map[string]string{"old": "", "new": "a vault passphrase"})

	// Only a key with exactly these rights is taken.
	key := map[string]any{"secrets": map[string]string{"key": "key", "secret": "opn-secret"}}
	for _, menu := range []string{good + `,{"Url":"/ui/firewall/source_nat"}`, `{"Url":"/index.php?logout"}`, `{"Url":"/ui/firewall/alias"}`} {
		o.menu = menu
		r.want(422, "PUT", at+"/control", key)
	}
	o.menu = good
	r.want(200, "PUT", at+"/control", key)
	r.want(200, "POST", "/api/vault/lock", nil)
	if out := r.want(403, "GET", fw, nil); out["code"] != "locked" {
		t.Error(out)
	}
	r.want(200, "POST", "/api/vault/unlock", map[string]string{"passphrase": "a vault passphrase"})

	out := r.want(200, "GET", fw, nil)
	if l := out["lists"].([]any); len(l) != 1 || len(l[0].(map[string]any)["items"].([]any)) != 2 || out["open"] != nil {
		t.Error(out)
	}
	do := func(status int, what, address string) map[string]any {
		return r.want(status, "POST", fw, map[string]any{"do": what, "list": fwList, "address": address})
	}
	settle := func(status int, what string) map[string]any {
		return r.want(status, "POST", fw+"/"+what, map[string]any{"id": fwChange})
	}

	// What can't work is refused before the firewall hears of it.
	for _, a := range []string{"", "x", "192.0.2.1", "192.0.2.9/24", "192.0.2.7\n192.0.2.8", "fe80::1%em0", "!192.0.2.7"} {
		do(422, "add", a)
	}
	do(422, "remove", "192.0.2.99")
	do(422, "wipe", "192.0.2.1")
	if o.saved != "" {
		t.Error("a bad change was started")
	}

	out = do(200, "add", " 203.0.113.0/24 ")
	if x := out["open"].(map[string]any); x["text"] != "Add 203.0.113.0/24 to blocked" || x["id"] != fwChange {
		t.Error(out)
	}
	do(422, "add", "192.0.2.7") // one at a time
	if out = settle(200, "keep"); out["open"] != nil || o.content != "192.0.2.1\n198.51.100.0/24\n203.0.113.0/24" {
		t.Error(out, o.content)
	}
	settle(422, "keep")
	r.want(422, "POST", fw+"/keep", map[string]any{"id": "../../core/firmware/reboot"})

	do(200, "remove", "192.0.2.1")
	if settle(200, "undo"); !strings.HasPrefix(o.content, "192.0.2.1\n") {
		t.Error(o.content)
	}

	// A refused value only stops the timer. One that can't be loaded is taken back.
	o.keeps, o.undos, o.refuse = 0, 0, true
	do(422, "add", "192.0.2.7")
	if o.keeps != 1 || o.undos != 0 || o.open {
		t.Error("refused:", o.keeps, o.undos, o.open)
	}
	o.refuse, o.stuck = false, true
	do(422, "add", "192.0.2.7")
	if o.undos != 1 || strings.Contains(o.content, "192.0.2.7") {
		t.Error("stuck:", o.undos, o.content)
	}
	o.stuck = false

	// Rules show and switch only when the key may do that.
	if out = r.want(200, "GET", fw, nil); out["rules"] != nil || len(out["notes"].([]any)) != 3 {
		t.Error(out)
	}
	flip := func(status int, what string) map[string]any {
		return r.want(status, "POST", fw, map[string]any{"do": what, "rule": fwRule})
	}
	flip(422, "on")
	o.rules = true
	out = r.want(200, "GET", fw, nil)
	if l := out["rules"].([]any); len(l) != 1 || len(out["notes"].([]any)) != 3 {
		t.Error(out)
	} else if x := l[0].(map[string]any); x["on"] != false || x["name"] != "Keep out" || x["where"] != "LAN" || x["what"] != "IPv4 TCP from blocked to anything but W&N address port 443" {
		t.Error(x)
	}
	flip(422, "off") // it already is
	r.want(422, "POST", fw, map[string]any{"do": "on", "rule": "x"})
	if out = flip(200, "on"); out["open"].(map[string]any)["text"] != "Turn on the rule “Keep out” (block, LAN)" || !o.loaded {
		t.Error(out)
	}
	settle(200, "keep")
	flip(200, "off")
	if settle(200, "undo"); !o.on || !o.loaded {
		t.Error("the rule isn't back on")
	}
	o.stuck, o.undos = true, 0 // OPNsense says OK and loads nothing
	flip(422, "off")
	if o.undos != 1 || !o.on {
		t.Error("a rule that wasn't loaded:", o.undos, o.on)
	}
	o.stuck = false

	// Port forwards need a right of their own, and a helper that can tell
	// whether the firewall took the change.
	forward := func(status int, what string) map[string]any {
		return r.want(status, "POST", fw, map[string]any{"do": what, "forward": fwRule})
	}
	forward(422, "on")
	o.nat, o.old = true, true
	if out = r.want(200, "GET", fw, nil); out["forwards"] != nil {
		t.Error(out)
	}
	forward(422, "on")
	o.old = false
	out = r.want(200, "GET", fw, nil)
	if l := out["forwards"].([]any); len(l) != 1 {
		t.Error(out)
	} else if x := l[0].(map[string]any); x["on"] != false || x["action"] != "forward" || x["name"] != "Web" || x["what"] != "IPv4 TCP to WAN address port 8080, to 192.168.1.50 port 80" {
		t.Error(x)
	}
	if out = forward(200, "on"); out["open"].(map[string]any)["text"] != "Turn on the port forward “Web” (WAN)" || !o.natOn {
		t.Error(out)
	}
	settle(200, "keep")
	// A change is about one thing. Otherwise the log would name one and the
	// firewall would get another.
	for _, x := range []map[string]any{
		{"do": "add", "list": fwList, "address": "192.0.2.7", "forward": fwRule},
		{"do": "add", "list": fwList, "address": "192.0.2.7", "rule": fwRule},
		{"do": "off", "rule": fwRule, "forward": fwRule},
		{"do": "off", "forward": fwRule, "list": fwList},
		{"do": "off", "forward": fwRule, "network": "lan"},
	} {
		o.saved = "untouched"
		r.want(422, "POST", fw, x)
		if o.saved != "untouched" || !o.natOn {
			t.Error("the firewall got a mixed change:", x)
		}
	}
	o.stuck, o.undos = true, 0
	forward(422, "off")
	if o.undos != 1 {
		t.Error("a port forward that wasn't loaded stayed")
	}
	o.stuck, o.open = false, false
	forward(422, "on") // the firewall still has rules that it can't load
	if o.open {
		t.Error("a change was started on top of rules that don't load")
	}
	o.unloaded, o.deaf = false, true
	do(422, "add", "192.0.2.7")

	log := r.want(200, "GET", "/api/audit", nil)["raw"].(string)
	for _, want := range []string{"Try firewall change", "Keep firewall change", "Undo firewall change", "Remove 192.0.2.1 from blocked", "takes the change back", "stopped answering"} {
		if !strings.Contains(log, want) {
			t.Errorf("the activity log lacks %q", want)
		}
	}
	if strings.Contains(log, "opn-secret") || strings.Contains(log, "feed-secret") {
		t.Error("the activity log holds a secret")
	}
}
