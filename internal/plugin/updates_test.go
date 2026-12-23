package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func noted(u *Updates, part string) bool {
	for _, n := range u.Notes {
		if strings.Contains(n, part) {
			return true
		}
	}
	return false
}

func one(u *Updates, id string) Update {
	for _, x := range u.Items {
		if x.ID == id {
			return x
		}
	}
	return Update{}
}

func TestProcyonUpdates(t *testing.T) {
	res := map[string]string{
		"updates_list": `{"apps":[{"app":"plex","status":"update available","images":["db: current (16)","plex: available (1.41 → 1.42)"]},
			{"app":"web","status":"up to date","images":["web: current"]},{"app":"x","status":"up to date","images":["x: error (denied)"]}]}`,
		"updates_system": `{"procyon":{"current":"v0.6.2","latest":"v0.6.3","available":true},"count":2,"security":1,"rebootNeeded":true,"listsUpdated":"2020-01-01T00:00:00Z",
			"packages":[{"name":"libc6","from":"1","to":"2","security":true},{"name":"vim","from":"8","to":"9"}]}`,
		"plugins_catalog": `{"plugins":[{"id":"a","name":"Alpha","version":"2","installed":"1","update":true},{"id":"b","version":"1"}]}`,
	}
	u, err := Procyon.Updates(context.Background(), procyon(t, "[]", res, false), false)
	if err != nil || len(u.Items) != 4 {
		t.Fatalf("%v %+v", err, u)
	}
	if x := one(u, "app/plex"); x.From != "1.41" || x.To != "1.42" {
		t.Errorf("app %+v", x)
	}
	if x := one(u, "packages/"); x.Count != 2 || x.Security != 1 || len(x.Packages) != 2 {
		t.Errorf("packages %+v", x)
	}
	if x := one(u, "os/procyon"); x.To != "v0.6.3" {
		t.Errorf("procyon %+v", x)
	}
	if !noted(u, "1 of 3 apps") || !noted(u, "from Jan 1, 2020") || !noted(u, "restart") {
		t.Errorf("notes %q", u.Notes)
	}
	// An older Procyon.
	delete(res, "updates_system")
	res["doctor_check"] = `{"results":[{"id":"update","status":"info","summary":"Procyon v0.6.3 is available."}]}`
	u, err = Procyon.Updates(context.Background(), procyon(t, "[]", res, false), true)
	if err != nil || one(u, "os/procyon").Note == "" || !noted(u, "Update Procyon to see") || !noted(u, "couldn't check its apps again") {
		t.Errorf("%v %+v", err, u)
	}
}

func TestProxmoxUpdates(t *testing.T) {
	old, status := false, "OK"
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		switch p := strings.TrimPrefix(r.URL.Path, "/api2/json/nodes"); {
		case p == "":
			io.WriteString(w, `{"data":[{"node":"n2","status":"offline"},{"node":"n1","status":"online"}]}`)
		case p == "/n1/apt/update" && old:
			w.WriteHeader(403)
		case p == "/n1/apt/update":
			io.WriteString(w, `{"data":[{"Package":"pve-manager","OldVersion":"9.1.1","Version":"9.2.0"},{"Package":"kernel-7","Version":"7.0"},{"Package":"bash","OldVersion":"1","Version":"2"}]}`)
		case p == "/n1/apt/versions":
			io.WriteString(w, `{"data":[{"Package":"pve-manager","OldVersion":"8.4.1","Version":"8.4.5"},{"Package":"qemu-server","OldVersion":"8","Version":"8"},{"Package":"ceph","Version":"19"}]}`)
		case p == "/n1/tasks" && r.URL.Query().Get("typefilter") == "aptupdate":
			fmt.Fprintf(w, `{"data":[{"status":%q,"endtime":%d}]}`, status, time.Now().Unix())
		default:
			w.WriteHeader(404)
		}
	})
	c.Secret = func(n string) (string, error) {
		return map[string]string{"tokenId": "den@pve!c", "token": "x"}[n], nil
	}
	u, err := Proxmox.Updates(context.Background(), c, false)
	if err != nil || len(u.Items) != 1 || u.Items[0].Count != 3 || u.Items[0].To != "9.2.0" || len(u.Notes) != 1 || !noted(u, "n2 is offline") {
		t.Errorf("%v %+v", err, u)
	}
	old, status = true, "command 'apt-get update' failed: exit code 100"
	u, err = Proxmox.Updates(context.Background(), c, false)
	if err != nil || len(u.Items) != 1 || u.Items[0].Count != 1 || !noted(u, "only shows Proxmox's own") || !noted(u, "failed to look for updates") {
		t.Errorf("older version: %v %+v", err, u)
	}
}

func TestUnraidUpdates(t *testing.T) {
	answer := `{"version":"7.4.0","isNewer":true}`
	rel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "branch=stable&current_version=7.3.1" || r.Header.Get("X-Api-Key") != "" {
			t.Errorf("release server got %s", r.URL.RawQuery)
		}
		io.WriteString(w, answer)
	}))
	defer rel.Close()
	defer func(s string) { unraidReleases = s }(unraidReleases)
	unraidReleases = rel.URL
	list, _ := json.Marshal([]map[string]string{
		{"title": "Plugin - community.apps [2026.12.01]", "link": "/Plugins"}, {"title": "Plugin - community.apps [2026.11.01]", "link": "/Plugins"},
		{"title": "System - Unraid [7.3.2]", "link": "/Tools/Update"}, {"title": "Docker - web [abc]", "link": "/Docker"}, {"title": "Array - errors [x]", "link": "/Main"},
	})
	c := unraid(t, map[string]string{
		"info":          `{"info":{"versions":{"core":{"unraid":"7.3.1"}}}}`,
		"docker":        `{"docker":{"containers":[{"id":"s:1","names":["/web"],"isUpdateAvailable":true},{"id":"s:2","names":["/db"],"isUpdateAvailable":false},{"id":"s:3","names":["/new"],"isUpdateAvailable":null}]}}`,
		"notifications": `{"notifications":{"list":` + string(list) + `}}`,
	})
	u, err := Unraid.Updates(context.Background(), c, false)
	if err != nil || len(u.Items) != 3 || one(u, "container/s:1").Name != "web" || one(u, "plugin/community.apps").To != "2026.12.01" || one(u, "os/unraid").To != "7.4.0" || !noted(u, "1 of 3 containers") {
		t.Errorf("%v %+v", err, u)
	}
	answer = `<html>` // then Unraid's own notification is the next best source
	if u, _ = Unraid.Updates(context.Background(), c, false); one(u, "os/unraid").To != "7.3.2" || !noted(u, "didn't answer") {
		t.Errorf("%+v", u)
	}
	answer = `{"version":"7.3.1","isNewer":false}`
	if u, _ = Unraid.Updates(context.Background(), c, false); one(u, "os/unraid").To != "" {
		t.Errorf("an old notification counts as an update: %+v", u)
	}
}

func TestNewer(t *testing.T) {
	for _, x := range [][2]string{{"7.10.0", "7.9.9"}, {"7.4.0", "7.4.0-rc.1"}, {"7.4.0-rc.2", "7.4.0-rc.1"}, {"7.4.0-beta.1", "7.3.9"}, {"7.4.1", "7.4"}} {
		if !newer(x[0], x[1]) || newer(x[1], x[0]) {
			t.Errorf("%v", x)
		}
	}
	if newer("7.4.0", "7.4.0") {
		t.Error("equal versions")
	}
}
