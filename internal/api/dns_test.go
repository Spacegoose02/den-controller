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

// adguard is a stand-in AdGuard Home. deaf makes it accept changes without making them.
type adguard struct {
	mu    sync.Mutex
	on    bool
	left  int
	rules []string
	names []map[string]any
	deaf  bool
}

func (a *adguard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if u, p, _ := r.BasicAuth(); u != "admin" || p != "adguard-secret" {
		w.WriteHeader(401)
		return
	}
	var in struct {
		Enabled        bool
		Duration       int
		Rules          []string
		Domain, Answer string
		Target, Update map[string]any
	}
	json.NewDecoder(r.Body).Decode(&in)
	path := strings.TrimPrefix(r.URL.Path, "/control/")
	if r.Method != "GET" && a.deaf {
		return
	}
	drop := func(d, v any) {
		a.names = slices.DeleteFunc(a.names, func(n map[string]any) bool { return n["domain"] == d && n["answer"] == v })
	}
	switch path {
	case "status":
		json.NewEncoder(w).Encode(map[string]any{"version": "v1.0.3", "protection_enabled": a.on, "protection_disabled_duration": a.left})
	case "filtering/status":
		json.NewEncoder(w).Encode(map[string]any{"enabled": true, "user_rules": a.rules})
	case "rewrite/list":
		json.NewEncoder(w).Encode(a.names)
	case "protection":
		a.on, a.left = in.Enabled, in.Duration
	case "filtering/set_rules":
		a.rules = in.Rules
	case "rewrite/add":
		a.names = append(a.names, map[string]any{"domain": in.Domain, "answer": in.Answer, "enabled": true})
	case "rewrite/delete":
		drop(in.Domain, in.Answer)
	case "rewrite/update":
		drop(in.Target["domain"], in.Target["answer"])
		a.names = append(a.names, in.Update)
	case "cache_clear", "stats", "rewrite/settings":
		io.WriteString(w, `{}`)
	default:
		w.WriteHeader(404)
	}
}

func TestDNS(t *testing.T) {
	r := newRig(t)
	r.ready()
	r.s.Origin = "http://den.home.arpa:8430"
	a := &adguard{on: true, rules: []string{"! mine", "||x.example.com^$important"}, names: []map[string]any{{"domain": "nas.home.arpa", "answer": "192.168.1.10", "enabled": true}}}
	ts := httptest.NewServer(a)
	defer ts.Close()

	// Adding the system asks it a real DNS question on port 53, so put it in the database instead.
	if _, err := r.s.DB.Exec(`INSERT INTO systems (id,kind,name,url,pin,verified,created_at) VALUES ('s1','adguard','Home DNS',?,'',1,0)`, ts.URL); err != nil {
		t.Fatal(err)
	}
	at := "/api/systems/s1"
	r.want(422, "GET", at+"/dns", nil) // controls are off
	r.want(200, "POST", "/api/vault/passphrase", map[string]string{"old": "", "new": "a vault passphrase"})
	r.want(422, "PUT", at+"/control", map[string]any{"secrets": map[string]string{"user": "admin", "password": "wrong"}})
	r.want(200, "PUT", at+"/control", map[string]any{"secrets": map[string]string{"user": "admin", "password": "adguard-secret"}})
	r.want(200, "POST", "/api/vault/lock", nil)
	if out := r.want(403, "GET", at+"/dns", nil); out["code"] != "locked" {
		t.Error(out)
	}
	if out := r.want(403, "POST", at+"/dns", map[string]any{"do": "pause", "minutes": 5}); out["code"] != "locked" || !a.on {
		t.Error(out)
	}
	r.want(200, "POST", "/api/vault/unlock", map[string]string{"passphrase": "a vault passphrase"})

	do := func(status int, x map[string]any) map[string]any { return r.want(status, "POST", at+"/dns", x) }
	undo := func(out map[string]any) map[string]any {
		return r.want(200, "POST", at+"/dns/undo", map[string]any{"id": out["changes"].([]any)[0].(map[string]any)["id"]})
	}
	if out := do(200, map[string]any{"do": "pause", "minutes": 5}); out["blocking"] != "paused" || a.left != 300_000 {
		t.Error(out)
	} else if out := undo(out); out["blocking"] != "on" || len(out["changes"].([]any)) != 0 {
		t.Error(out)
	}

	// Rules the controller doesn't understand stay as they are.
	out := do(200, map[string]any{"do": "block", "name": "ads.example.com"})
	if len(a.rules) != 3 || a.rules[2] != "||ads.example.com^" {
		t.Error(a.rules)
	}
	undo(out)
	if len(a.rules) != 2 || a.rules[1] != "||x.example.com^$important" {
		t.Error(a.rules)
	}

	out = do(200, map[string]any{"do": "edit", "name": "nas.home.arpa", "type": "A", "value": "192.168.1.10", "new": "192.168.1.11"})
	if a.names[0]["answer"] != "192.168.1.11" {
		t.Error(a.names)
	}
	undo(out)
	if len(a.names) != 1 || a.names[0]["answer"] != "192.168.1.10" {
		t.Error(a.names)
	}
	out = do(200, map[string]any{"do": "remove", "name": "nas.home.arpa", "type": "A", "value": "192.168.1.10"})
	if len(a.names) != 0 {
		t.Error(a.names)
	}
	undo(out)
	do(200, map[string]any{"do": "flush"})

	// The controller's own name is off limits, and a change that doesn't show is a failure.
	do(422, map[string]any{"do": "add", "name": "den.home.arpa", "type": "A", "value": "192.168.1.9"})
	do(422, map[string]any{"do": "block", "name": "home.arpa"})
	r.want(422, "POST", at+"/dns/undo", map[string]any{"id": 99})
	a.deaf = true
	do(422, map[string]any{"do": "add", "name": "tv.home.arpa", "type": "A", "value": "192.168.1.9"})

	log := r.want(200, "GET", "/api/audit", nil)["raw"].(string)
	for _, want := range []string{"Pause blocking for 5 minutes", "Undo DNS change", "but it doesn't show"} {
		if !strings.Contains(log, want) {
			t.Errorf("the activity log lacks %q", want)
		}
	}
	if strings.Contains(log, "adguard-secret") {
		t.Error("the activity log holds the password")
	}
}
