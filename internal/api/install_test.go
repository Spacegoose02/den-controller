package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// dock is a stand-in Unraid whose containers get a new ID when they are updated.
type dock struct {
	mu      sync.Mutex
	rev     map[string]int
	old     map[string]bool
	running int
	most    int
	order   []string
}

func (d *dock) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	var in struct {
		Query     string
		Variables struct{ ID string }
	}
	_ = json.NewDecoder(q.Body).Decode(&in)
	key := q.Header.Get("X-Api-Key")
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case strings.HasPrefix(in.Query, "mutation"):
		if key != "power" || !strings.Contains(in.Query, "updateContainer") {
			io.WriteString(w, `{"errors":[{"message":"Forbidden resource"}]}`)
			return
		}
		name, _, _ := strings.Cut(in.Variables.ID, ":")
		d.running++
		d.most = max(d.most, d.running)
		d.mu.Unlock()
		time.Sleep(150 * time.Millisecond)
		d.mu.Lock()
		d.running--
		d.order = append(d.order, name)
		if name != "bad" {
			d.rev[name]++
			d.old[name] = false
		}
		fmt.Fprintf(w, `{"data":{"docker":{"updateContainer":{"id":"%s:%d"}}}}`, name, d.rev[name])
	case strings.HasPrefix(in.Query, "{me{"):
		p := ""
		if key == "power" {
			p = `{"resource":"DOCKER","actions":["UPDATE_ANY"]}`
		}
		fmt.Fprintf(w, `{"data":{"me":{"roles":["VIEWER"],"permissions":[%s]}}}`, p)
	case strings.HasPrefix(in.Query, "{info{"):
		io.WriteString(w, `{"data":{"info":{"os":{"hostname":"tower"},"versions":{"core":{"unraid":""}}}}}`)
	case strings.HasPrefix(in.Query, "{docker{"):
		var l []string
		for _, n := range []string{"bad", "current", "den-controller", "off", "web"} {
			state := map[bool]string{true: "EXITED", false: "RUNNING"}[n == "off"]
			l = append(l, fmt.Sprintf(`{"id":"%s:%d","names":["/%s"],"state":"%s","status":"","isUpdateAvailable":%v}`, n, d.rev[n], n, state, d.old[n]))
		}
		fmt.Fprintf(w, `{"data":{"docker":{"containers":[%s]}}}`, strings.Join(l, ","))
	default:
		io.WriteString(w, `{"errors":[{"message":"not here"}]}`)
	}
}

func TestInstallUpdates(t *testing.T) {
	r := newRig(t)
	r.ready()
	d := &dock{rev: map[string]int{}, old: map[string]bool{"web": true, "off": true, "bad": true, "den-controller": true}}
	ts := httptest.NewServer(d)
	defer ts.Close()
	id := r.want(200, "POST", "/api/systems", map[string]any{"kind": "unraid", "name": "Tower", "url": ts.URL, "allowHttp": true,
		"secrets": map[string]string{"key": "look"}})["id"].(string)
	at := "/api/systems/" + id

	type state struct {
		Items []struct {
			ID, Name string
			Can      bool
		}
		Jobs []struct {
			Name, Error string
			Waiting     bool
		}
		Control, Busy bool
		InstallNote   string
	}
	get := func() (s state) {
		t.Helper()
		_, out := r.call("GET", "/api/updates", nil)
		var l []state
		if err := json.Unmarshal([]byte(out["raw"].(string)), &l); err != nil || len(l) != 1 {
			t.Fatalf("%v %v", err, out)
		}
		return l[0]
	}
	idle := func() (s state) {
		t.Helper()
		for range 500 {
			s = get()
			busy := s.Busy
			for _, j := range s.Jobs {
				busy = busy || j.Error == ""
			}
			if !busy {
				return s
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("never idle: %+v", s)
		return
	}
	can := func(s state) (out string) {
		for _, x := range s.Items {
			if x.Can {
				out += x.ID + " "
			}
		}
		return
	}
	s := idle()
	if can(s) != "container/bad:0 container/off:0 container/web:0 " || s.Control || s.InstallNote == "" {
		t.Fatalf("%+v", s)
	}
	for r.want(200, "GET", at, nil)["status"].(map[string]any)["data"] == nil {
		time.Sleep(20 * time.Millisecond)
	}
	up := func(guest string) map[string]any {
		return map[string]any{"guest": "container/" + guest, "action": "update"}
	}
	r.want(422, "POST", at+"/actions", up("web:0")) // controls are off
	r.want(200, "POST", "/api/vault/passphrase", map[string]string{"old": "", "new": "a vault passphrase"})
	r.want(200, "PUT", at+"/control", map[string]any{"secrets": map[string]string{"key": "power"}})
	r.want(422, "POST", at+"/actions", up("current:0")) // nothing to install
	r.want(422, "POST", at+"/actions", up("den-controller:0"))
	r.want(422, "POST", at+"/actions", up("nope:0"))
	if len(d.order) != 0 {
		t.Fatal("a refused update reached the system")
	}

	for _, g := range []string{"web:0", "off:0", "bad:0"} {
		r.want(200, "POST", at+"/actions", up(g))
	}
	r.want(422, "POST", at+"/actions", up("web:0")) // already on its way
	r.want(200, "POST", "/api/vault/lock", nil)     // doesn't stop the ones that wait
	s = idle()
	if d.most != 1 || len(d.order) != 3 {
		t.Errorf("%d at once, %v", d.most, d.order)
	}
	if can(s) != "container/bad:0 " {
		t.Errorf("left: %+v", s.Items)
	}
	if len(s.Jobs) != 1 || s.Jobs[0].Name != "bad" || !strings.Contains(s.Jobs[0].Error, "kept the old container") {
		t.Errorf("jobs %+v", s.Jobs)
	}
	_, log := r.call("GET", "/api/audit", nil)
	for _, w := range []string{`"action":"Update","target":"web on Tower","result":"ok"`, `"action":"Update","target":"off on Tower","result":"ok"`, `"action":"Update","target":"bad on Tower","result":"failed"`} {
		if !strings.Contains(log["raw"].(string), w) {
			t.Errorf("the audit log lacks %s", w)
		}
	}
}
