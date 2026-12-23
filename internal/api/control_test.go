package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// lab is a stand-in Proxmox server with one VM that really stops and starts.
type lab struct {
	mu    sync.Mutex
	state string
	exit  string
	hold  chan struct{} // when set, tasks wait for it
	posts int
}

func (l *lab) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	tok := strings.TrimPrefix(q.Header.Get("Authorization"), "PVEAPIToken=")
	perms := map[string]string{"den@pve!c=look-secret": `"VM.Audit":1`, "den@pve!power=power-secret": `"VM.Audit":1,"VM.PowerMgmt":1`, "root@pam!x=root-secret": `"VM.PowerMgmt":1,"VM.Allocate":1`}[tok]
	switch p := strings.TrimPrefix(q.URL.Path, "/api2/json"); {
	case perms == "":
		w.WriteHeader(401)
	case p == "/access/permissions":
		fmt.Fprintf(w, `{"data":{"/vms":{%s}}}`, perms)
	case p == "/nodes":
		io.WriteString(w, `{"data":[{"node":"n1","status":"online"}]}`)
	case p == "/nodes/n1/apt/update":
		io.WriteString(w, `{"data":[{"Package":"bash","OldVersion":"1","Version":"2"}]}`)
	case p == "/nodes/n1/journal":
		io.WriteString(w, `{"data":["s=1;i=1;b=1","enter this setup code: ABCD-EFGH","the token look-secret is in use","done"]}`)
	case p == "/nodes/n1/tasks":
		io.WriteString(w, `{"data":[{"upid":"UPID:n1:1:2:3:qmstart:100:root@pam:","type":"qmstart","id":"100","user":"root@pam","starttime":1,"endtime":2,"status":"OK"}]}`)
	case p == "/version":
		io.WriteString(w, `{"data":{"version":"9.2.1"}}`)
	case p == "/cluster/resources":
		fmt.Fprintf(w, `{"data":[{"type":"node","node":"n1","status":"online"},{"type":"qemu","vmid":100,"name":"web","node":"n1","status":"%s"},{"type":"qemu","vmid":7,"name":"den-controller","node":"n1","status":"running"}]}`, l.state)
	case q.Method == "POST" && strings.Contains(perms, "PowerMgmt"):
		l.posts++
		if l.exit == "OK" {
			l.state = map[bool]string{true: "running", false: "stopped"}[!strings.HasSuffix(p, "shutdown")]
		}
		io.WriteString(w, `{"data":"UPID:n1:1:2:3:x:100:den@pve!power:"}`)
	case strings.HasPrefix(p, "/nodes/n1/tasks/"):
		select {
		case <-l.hold:
			fmt.Fprintf(w, `{"data":{"status":"stopped","exitstatus":"%s"}}`, l.exit)
		default:
			io.WriteString(w, `{"data":{"status":"running"}}`)
		}
	default:
		w.WriteHeader(403)
	}
}

func TestControls(t *testing.T) {
	r := newRig(t)
	r.ready()
	open := make(chan struct{})
	close(open)
	l := &lab{state: "running", exit: "OK", hold: open}
	ts := httptest.NewServer(l)
	defer ts.Close()
	id := r.want(200, "POST", "/api/systems", map[string]any{"kind": "proxmox", "name": "Lab", "url": ts.URL, "allowHttp": true,
		"secrets": map[string]string{"tokenId": "den@pve!c", "token": "look-secret"}})["id"].(string)
	at := "/api/systems/" + id
	// settled waits until no action is running and returns the VM's state and the last error.
	settled := func() (state, problem string) {
		t.Helper()
		for range 300 {
			s := r.want(200, "GET", at, nil)
			jobs, _ := s["jobs"].([]any)
			data, _ := s["status"].(map[string]any)["data"].(map[string]any)
			busy := data == nil
			for _, j := range jobs {
				e, _ := j.(map[string]any)["error"].(string)
				busy, problem = busy || e == "", e
			}
			if !busy {
				return data["guests"].([]any)[0].(map[string]any)["state"].(string), problem
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("the action never ended")
		return
	}
	settled()
	act := func(guest, action string) map[string]any { return map[string]any{"guest": guest, "action": action} }
	cred := func(id, tok string) map[string]any {
		return map[string]any{"secrets": map[string]string{"tokenId": id, "token": tok}}
	}
	code := func(want string, out map[string]any) {
		t.Helper()
		if out["code"] != want {
			t.Errorf("got %v, want code %s", out, want)
		}
	}

	r.want(422, "POST", at+"/actions", act("n1/qemu/100", "stop")) // controls are off
	code("no_passphrase", r.want(403, "PUT", at+"/control", cred("den@pve!power", "power-secret")))
	r.want(200, "POST", "/api/vault/passphrase", map[string]string{"old": "", "new": "a vault passphrase"})
	r.want(200, "POST", "/api/vault/lock", nil)
	code("locked", r.want(403, "PUT", at+"/control", cred("den@pve!power", "power-secret")))
	unlock := map[string]string{"passphrase": "a vault passphrase"}
	r.want(200, "POST", "/api/vault/unlock", unlock)
	r.want(422, "PUT", at+"/control", cred("root@pam!x", "root-secret")) // too powerful
	// The right credential in the wrong place is told where it belongs.
	for id, want := range map[[2]string]bool{{"den@pve!power", "power-secret"}: true, {"root@pam!x", "root-secret"}: false} {
		out := r.want(422, "PUT", at, map[string]any{"name": "Lab", "url": ts.URL, "allowHttp": true, "secrets": map[string]string{"tokenId": id[0], "token": id[1]}})
		if got := strings.Contains(fmt.Sprint(out), "right credential for Controls"); got != want {
			t.Errorf("%s: %v", id[0], out)
		}
	}
	r.want(422, "PUT", at+"/control", cred("den@pve!c", "look-secret")) // too weak
	r.want(200, "PUT", at+"/control", cred("den@pve!power", "power-secret"))
	if r.want(200, "GET", at, nil)["control"] != true {
		t.Error("controls aren't on")
	}

	// Only listed guests, in a fitting state, and never the controller itself.
	r.want(422, "POST", at+"/actions", act("n1/qemu/999", "stop"))
	r.want(422, "POST", at+"/actions", act("n1/qemu/100", "start"))
	r.want(422, "POST", at+"/actions", act("n1/qemu/100", "destroy"))
	r.want(422, "POST", at+"/actions", act("n1/qemu/7", "stop"))
	if l.posts != 0 {
		t.Fatal("a refused action reached the system")
	}

	r.want(200, "POST", at+"/actions", act("n1/qemu/100", "stop"))
	if s, e := settled(); s != "stopped" || e != "" {
		t.Errorf("after stop: %s %s", s, e)
	}

	// A second action has to wait for the first one.
	hold := make(chan struct{})
	l.mu.Lock()
	l.hold = hold
	l.mu.Unlock()
	r.want(200, "POST", at+"/actions", act("n1/qemu/100", "start"))
	r.want(422, "POST", at+"/actions", act("n1/qemu/100", "start"))
	r.want(200, "POST", "/api/vault/lock", nil) // locking doesn't break a running action
	close(hold)
	if s, e := settled(); s != "running" || e != "" {
		t.Errorf("after start: %s %s", s, e)
	}

	code("locked", r.want(403, "POST", at+"/actions", act("n1/qemu/100", "stop")))
	r.want(200, "POST", "/api/vault/unlock", unlock)
	l.mu.Lock()
	l.exit = "got timeout"
	l.mu.Unlock()
	r.want(200, "POST", at+"/actions", act("n1/qemu/100", "stop"))
	if s, e := settled(); s != "running" || !strings.Contains(e, "got timeout") {
		t.Errorf("after a failed stop: %s %s", s, e)
	}

	_, log := r.call("GET", "/api/audit", nil)
	raw := log["raw"].(string)
	for _, w := range []string{`"Turn on controls"`, `"action":"Stop","target":"web on Lab","result":"ok"`, `"action":"Start","target":"web on Lab","result":"ok"`, `"action":"Stop","target":"web on Lab","result":"failed","detail":"Proxmox said: got timeout"`} {
		if !strings.Contains(raw, w) {
			t.Errorf("the audit log lacks %s", w)
		}
	}
	if strings.Contains(raw, "-secret") || strings.Contains(raw, "vault passphrase\"") && strings.Contains(raw, "a vault passphrase") {
		t.Error("the audit log contains a secret")
	}

	// The control credential doesn't follow the system to a new address.
	ts2 := httptest.NewServer(l)
	defer ts2.Close()
	out := r.want(200, "PUT", at, map[string]any{"name": "Lab", "url": ts2.URL, "allowHttp": true, "secrets": map[string]string{"tokenId": "den@pve!c", "token": "look-secret"}})
	if out["control"] != false {
		t.Error("controls stayed on at a new address")
	}
	r.want(404, "DELETE", at+"/control", nil)
	r.want(200, "PUT", at+"/control", cred("den@pve!power", "power-secret"))
	r.want(200, "DELETE", at+"/control", nil)
	r.want(422, "POST", at+"/actions", act("n1/qemu/100", "stop"))
}

func TestUpdates(t *testing.T) {
	r := newRig(t)
	r.ready()
	ts := httptest.NewServer(&lab{state: "running"})
	at := "/api/systems/" + r.want(200, "POST", "/api/systems", map[string]any{"kind": "proxmox", "name": "Lab", "url": ts.URL, "allowHttp": true,
		"secrets": map[string]string{"tokenId": "den@pve!c", "token": "look-secret"}})["id"].(string)
	wait := func(parts ...string) {
		t.Helper()
		var raw string
		for range 200 {
			_, out := r.call("GET", "/api/updates", nil)
			raw, _ = out["raw"].(string)
			ok := true
			for _, p := range parts {
				ok = ok && strings.Contains(raw, p)
			}
			if ok {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("no %q in %s", parts, raw)
	}
	wait(`"busy":false`, `"name":"Lab"`, `"count":1`, `"to":"2"`)
	if n := r.want(200, "GET", at, nil)["updates"]; n != float64(1) {
		t.Errorf("count %v", n)
	}
	// After a failed check the old list stays, with the reason beside it.
	ts.Close()
	r.want(200, "POST", "/api/updates/check", nil)
	wait(`"busy":false`, `"error":"connection refused`, `"to":"2"`)
}
