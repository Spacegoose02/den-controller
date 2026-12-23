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

// omadaRig is a stand-in Omada controller. Its token is the client's ID, and only
// "control" may block.
type omadaRig struct {
	mu      sync.Mutex
	blocked map[string]bool
	deaf    bool // whether it accepts a change without making it
	asked   []string
}

func (o *omadaRig) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	type m = map[string]any
	say := func(code int, v any) { _ = json.NewEncoder(w).Encode(m{"errorCode": code, "msg": "x", "result": v}) }
	list := func(l ...m) { say(0, m{"totalRows": len(l), "data": l}) }
	path := strings.TrimPrefix(r.URL.Path, "/openapi/v1/abc")
	switch {
	case path == "/api/info":
		say(0, m{"omadacId": "abc"})
		return
	case path == "/openapi/authorize/token":
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		say(0, m{"accessToken": in["client_id"]})
		return
	case path == "/sites" && r.Method == "GET":
		list(m{"siteId": "s1", "name": "Home"})
		return
	case path == "/sites/s1/clients":
		list(m{"mac": "AA-1", "name": "Phone", "ip": "192.0.2.20", "wireless": true}, m{"mac": "AA-2", "name": "Laptop", "ip": "127.0.0.1", "wireless": true}, m{"mac": "AA-3", "name": "NAS", "wireless": false})
		return
	case path == "/sites/s1/insight/clients":
		list(m{"mac": "AA-1", "wireless": true, "block": o.blocked["AA-1"]})
		return
	}
	mac, ok := strings.CutPrefix(path, "/sites/s1/clients/")
	mac, do, _ := strings.Cut(mac, "/")
	switch may := r.Header.Get("Authorization") == "AccessToken=control"; {
	case r.Method == "GET" && ok:
		say(0, m{"blocked": o.blocked[mac]})
	case !ok || !may:
		say(-1007, nil)
	case !strings.HasPrefix(mac, "AA-"):
		say(-41002, nil)
	default:
		o.asked = append(o.asked, do+" "+mac)
		o.blocked[mac] = do == "block" != o.deaf
		say(0, nil)
	}
}

func TestBlockDevice(t *testing.T) {
	r := newRig(t)
	r.ready()
	o := &omadaRig{blocked: map[string]bool{}}
	ts := httptest.NewServer(o)
	defer ts.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "{}") }))
	defer other.Close()
	if _, err := r.s.DB.Exec(`INSERT INTO systems (id,kind,name,url,pin,verified,created_at) VALUES ('s1','omada','Wi-Fi',?,'',1,0),('s2','printer','Printer',?,'',1,0)`, ts.URL, other.URL); err != nil {
		t.Fatal(err)
	}
	tx, err := r.s.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"clientId", "clientSecret"} {
		if err := r.s.Vault.Put(tx, "s1", "always", name, "view"); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	at := "/api/systems/s1/devices"
	type m = map[string]any
	r.want(422, "GET", "/api/systems/s2/devices", nil)
	r.want(200, "GET", at, nil)
	r.want(422, "POST", at, m{"id": "s1/AA-1", "blocked": true}) // controls are off
	r.want(200, "POST", "/api/vault/passphrase", m{"old": "", "new": "a vault passphrase"})
	r.want(422, "PUT", "/api/systems/s1/control", m{"secrets": m{"clientId": "view", "clientSecret": "x"}})
	r.want(200, "PUT", "/api/systems/s1/control", m{"secrets": m{"clientId": "control", "clientSecret": "x"}})

	r.want(200, "POST", at, m{"id": "s1/AA-1", "blocked": true})
	r.want(200, "POST", at, m{"id": "s1/AA-1", "blocked": true}) // it is already
	r.want(200, "POST", at, m{"id": "s1/AA-1", "blocked": false})
	want := []string{"block AA-1", "unblock AA-1"}
	if !slices.Equal(o.asked, want) {
		t.Errorf("asked for %q", o.asked)
	}
	for _, id := range []string{
		"s1/AA-2",          // where the visitor is
		"s1/AA-3",          // behind a cable
		"s1/AA-9", "", "/", // nothing
	} {
		r.want(422, "POST", at, m{"id": id, "blocked": true})
	}
	r.want(422, "POST", at, m{"id": "s1/AA-1"})
	if !slices.Equal(o.asked, want) {
		t.Errorf("asked for %q", o.asked)
	}
	o.deaf = true
	r.want(422, "POST", at, m{"id": "s1/AA-1", "blocked": true})

	r.want(200, "POST", "/api/vault/lock", nil)
	r.want(200, "GET", at, nil)
	r.want(403, "POST", at, m{"id": "s1/AA-1", "blocked": true})
	var ok, failed int
	if err := r.s.DB.QueryRow(`SELECT count(*) FILTER (WHERE result='ok'), count(*) FILTER (WHERE result='failed') FROM audit WHERE action LIKE '%lock device' AND target='Wi-Fi: Phone'`).Scan(&ok, &failed); err != nil || ok != 2 || failed != 1 {
		t.Errorf("the activity log has %d done and %d failed (%v)", ok, failed, err)
	}
}
