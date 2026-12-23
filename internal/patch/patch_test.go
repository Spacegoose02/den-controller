package patch

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Spacegoose02/den-controller/internal/audit"
	"github.com/Spacegoose02/den-controller/internal/db"
	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/shutdown"
	"github.com/Spacegoose02/den-controller/internal/sshx"
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

// box is one stand-in node of a Proxmox cluster.
type box struct {
	key     string // its SSH host key
	boot    int
	state   string
	id      string
	count   int // updates that wait
	kernel  bool
	restart bool // a new kernel waits
	down    int  // unanswered looks left while it restarts
	guest   string
	dead    bool // its guest doesn't start again
	fail    string
	hold    bool // the installation goes on until this is cleared
	ceph    bool
}

type lab struct {
	mu    sync.Mutex
	n     map[string]*box // by name; n1 is 192.0.2.1
	log   []string
	loose bool
	off   string // a node that the cluster calls offline
	wrong string // a node that offers another host key than the cluster knows

	containers map[string]bool // whether each has an update
	alerts     []string
	mutes      map[string]int64
}

func hostKey(t *testing.T) string {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

func (l *lab) node(addr string) (string, *box) {
	n := "n" + strings.TrimSuffix(strings.TrimPrefix(addr, "192.0.2."), ":22")
	return n, l.n[n]
}

func (l *lab) HostKey(_ context.Context, addr string) (string, string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, b := l.node(addr)
	return b.key, "SHA256:x", nil
}

var sum = regexp.MustCompile(`\((\d+)\+(\d+)\)`)

func (l *lab) Run(ctx context.Context, addr, host, key, cmd string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	name, b := l.node(addr)
	if host != b.key || !strings.Contains(key, "PRIVATE KEY") {
		return "", errors.New("wrong key")
	}
	if b.down > 0 {
		if b.down--; b.down == 0 {
			b.boot++
			b.restart = false
			if b.dead {
				b.guest = "stopped"
			}
		}
		return "", errors.New("no route to host")
	}
	out := "den-update=1\n"
	status := func() {
		st := b.state
		if st == "running" && !b.hold {
			if b.fail != "" {
				st = "failed"
			} else {
				st = "done"
			}
			b.state = st
		}
		out += fmt.Sprintf("boot=b%d\nstate=%s\nid=%s\ncount=%d\nmessage=%s\nlog=some text\n", b.boot, st, b.id, b.count, b.fail)
		if b.restart {
			out += "restart=1\n"
		}
		if b.ceph {
			out += "ceph=1\n"
		}
	}
	f := strings.Fields(cmd)
	switch {
	case l.loose && sum.MatchString(cmd):
		x := sum.FindStringSubmatch(cmd)
		p, _ := strconv.Atoi(x[1])
		q, _ := strconv.Atoi(x[2])
		return fmt.Sprintf("den=%d\n", p+q), nil
	case cmd == "nodes":
		for _, n := range []string{"n1", "n2", "n3"} {
			k := l.n[n].key
			if l.wrong == n {
				k = l.n["n1"].key
			}
			out += fmt.Sprintf("node=%s|192.0.2.%s|ssh-rsa broken\nnode=%s|192.0.2.%s|%s\n", n, n[1:], n, n[1:], k)
		}
	case cmd == "status":
		status()
	case cmd == "list":
		status()
		out += "pkg=libssl3|1|2|1\npkg=vim|1|2|0\nlisted=1\n"
	case f[0] == "install":
		l.log = append(l.log, f[1]+" "+name)
		b.state, b.id = "running", f[2]
		b.restart = b.restart || b.kernel
		out += "started=" + f[2] + "\n"
	case cmd == "restart":
		l.log = append(l.log, "restart "+name)
		b.down = 3
		return "", sshx.ErrDropped
	}
	return out, nil
}

func (l *lab) pve(w http.ResponseWriter, q *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch p := strings.TrimPrefix(q.URL.Path, "/api2/json"); p {
	case "/access/permissions":
		io.WriteString(w, `{"data":{"/":{"VM.Audit":1}}}`)
	case "/version":
		io.WriteString(w, `{"data":{"version":"9"}}`)
	case "/cluster/resources":
		var out []string
		for _, n := range []string{"n1", "n2", "n3"} {
			st := "online"
			if n == l.off {
				st = "offline"
			}
			out = append(out, fmt.Sprintf(`{"type":"node","node":"%s","status":"%s","cpu":0,"mem":1,"maxmem":2},{"type":"qemu","vmid":%s,"name":"vm-%s","node":"%s","status":"%s"}`, n, st, n[1:], n, n, l.n[n].guest))
		}
		fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(out, ","))
	default:
		io.WriteString(w, `{"data":[]}`)
	}
}

func (l *lab) unraid(w http.ResponseWriter, q *http.Request) {
	var in struct {
		Query     string
		Variables struct{ ID string }
	}
	_ = json.NewDecoder(q.Body).Decode(&in)
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case strings.HasPrefix(in.Query, "mutation"):
		if !strings.Contains(in.Query, "updateContainer") {
			io.WriteString(w, `{"errors":[{"message":"Forbidden resource"}]}`)
			return
		}
		l.log = append(l.log, "docker "+in.Variables.ID)
		name, _, _ := strings.Cut(in.Variables.ID, ":")
		l.containers[name] = false
		fmt.Fprintf(w, `{"data":{"docker":{"updateContainer":{"id":"%s:2"}}}}`, name)
	case strings.HasPrefix(in.Query, "{me{"):
		p := ""
		if q.Header.Get("X-Api-Key") == "power" {
			p = `{"resource":"DOCKER","actions":["UPDATE_ANY"]}`
		}
		fmt.Fprintf(w, `{"data":{"me":{"roles":["VIEWER"],"permissions":[%s]}}}`, p)
	case strings.HasPrefix(in.Query, "{info{"):
		io.WriteString(w, `{"data":{"info":{"os":{"hostname":"tower"},"versions":{"core":{"unraid":""}}}}}`)
	case strings.HasPrefix(in.Query, "{docker{"):
		var out []string
		for _, n := range []string{"db", "web"} {
			out = append(out, fmt.Sprintf(`{"id":"%s:%d","names":["/%s"],"state":"RUNNING","status":"","isUpdateAvailable":%v}`, n, map[bool]int{true: 1, false: 2}[l.containers[n]], n, l.containers[n]))
		}
		fmt.Fprintf(w, `{"data":{"docker":{"containers":[%s]}}}`, strings.Join(out, ","))
	default:
		io.WriteString(w, `{"errors":[{"message":"not here"}]}`)
	}
}

func (l *lab) Event(_, _, level, text string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.alerts = append(l.alerts, level+": "+text)
	return nil
}

func (l *lab) Mute(id string, d time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if delete(l.mutes, id); d > 0 {
		l.mutes[id] = time.Now().Add(d).Unix()
	}
	return nil
}

func (l *lab) Mutes() (map[string]int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]int64{}
	for k, v := range l.mutes {
		out[k] = v
	}
	return out, nil
}

type rig struct {
	*lab
	t       *testing.T
	m       *Manager
	d       string
	id, dck string
	v       *vault.Vault
	stop    func()
	now     time.Time
	nowMu   sync.Mutex
	start   func()
}

func newRig(t *testing.T) *rig {
	t.Helper()
	t.Parallel()
	l := &lab{n: map[string]*box{}, containers: map[string]bool{"web": true, "db": true}, mutes: map[string]int64{}}
	for _, n := range []string{"n1", "n2", "n3"} {
		l.n[n] = &box{key: hostKey(t), count: 2, guest: "running"}
	}
	dir, keys := t.TempDir(), filepath.Join(t.TempDir(), "k")
	r := &rig{lab: l, t: t}
	// start is what the controller does each time it starts.
	r.start = func() {
		if r.stop != nil {
			r.stop()
		}
		d, err := db.Open(filepath.Join(dir, "den.db"))
		if err != nil {
			t.Fatal(err)
		}
		v, err := vault.Open(d, keys, dir)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		sys, err := systems.New(ctx, d, v)
		if err != nil {
			t.Fatal(err)
		}
		al, _ := audit.New(d, "")
		sh, err := shutdown.New(ctx, d, v, sys, al, l)
		if err != nil {
			t.Fatal(err)
		}
		r.v, r.m = v, New(ctx, d, v, sys, al, sh, l)
		r.m.Alerts, r.m.gap, r.m.guestFor = l, 2*time.Millisecond, 300*time.Millisecond
		r.m.now = func() time.Time {
			r.nowMu.Lock()
			defer r.nowMu.Unlock()
			if r.now.IsZero() {
				return time.Now()
			}
			return r.now
		}
		r.stop = func() { cancel(); sys.Wait(); d.Close() }
	}
	r.start()
	t.Cleanup(func() { r.stop() })
	if err := r.v.SetPassphrase("a vault passphrase"); err != nil {
		t.Fatal(err)
	}
	add := func(kind, name string, f http.HandlerFunc, secrets map[string]string) string {
		ts := httptest.NewServer(f)
		t.Cleanup(ts.Close)
		s, err := r.m.sys.Save(context.Background(), "", systems.Input{Kind: kind, Name: name, URL: ts.URL, AllowHTTP: true, Secrets: secrets})
		if err != nil {
			t.Fatal(err)
		}
		r.m.sys.Fresh(s.ID)
		return s.ID
	}
	r.id = add("proxmox", "Lab", l.pve, map[string]string{"tokenId": "d@pve!look", "token": "x"})
	r.dck = add("unraid", "Tower", l.unraid, map[string]string{"key": "look"})
	return r
}

func (r *rig) access() {
	r.t.Helper()
	if _, err := r.m.Prepare(context.Background(), r.id, "192.0.2.1"); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.m.Verify(context.Background(), r.id); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) set(f func()) { r.mu.Lock(); defer r.mu.Unlock(); f() }

func (r *rig) order(group string, restart bool, nodes ...string) {
	r.t.Helper()
	o := Order{Group: group, Restart: restart}
	for _, n := range nodes {
		o.Servers = append(o.Servers, r.id+"/"+n)
	}
	if err := r.m.Start(o, "Sam", ""); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) until(what string, f func() bool) {
	r.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if f() {
			return
		}
	}
	st, _ := r.m.State()
	r.t.Fatalf("no %s: %+v", what, st.Active)
}

func (r *rig) ended() Run {
	r.t.Helper()
	r.until("end", func() bool { return !r.m.running() })
	l, err := r.m.runs(1)
	if err != nil || len(l) == 0 {
		r.t.Fatal(err, l)
	}
	return l[0]
}

func (r *rig) logged(want ...string) {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Equal(r.log, want) {
		r.t.Fatalf("got %q, want %q", r.log, want)
	}
	r.log = nil
}

func TestAccess(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if err := r.m.Start(Order{Group: System, Servers: []string{r.id + "/n1"}}, "Sam", ""); err == nil {
		t.Fatal("it ran without access")
	}
	if _, err := r.m.Prepare(ctx, r.dck, "192.0.2.1"); err == nil {
		t.Error("Unraid has no apt")
	}
	if _, err := r.m.Prepare(ctx, r.id, "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	r.set(func() { r.loose = true })
	if _, err := r.m.Verify(ctx, r.id); err == nil || !strings.Contains(err.Error(), "can run any command") {
		t.Fatal(err)
	}
	r.set(func() { r.loose, r.wrong = false, "n3" })
	if _, err := r.m.Verify(ctx, r.id); err == nil || !strings.Contains(err.Error(), "n3: its SSH key isn't the one") {
		t.Fatal(err)
	}
	st, err := r.m.State()
	if err != nil || len(st.Servers) != 3 || !st.Servers[0].Ready || !st.Servers[1].Ready || st.Servers[2].Ready || !st.Access[0].Ready {
		t.Fatalf("%v %+v", err, st)
	}
	if x := st.Servers[1].Report; x.Count != 2 || !slices.Equal(x.Security, []string{"libssl3"}) {
		t.Errorf("%+v", x)
	}
	r.set(func() { r.wrong = "" })
	if _, err := r.m.Verify(ctx, r.id); err != nil {
		t.Fatal(err)
	}
	// A key that turned out to be too powerful stops being used.
	r.set(func() { r.loose = true })
	r.order(System, false, "n1")
	if x := r.ended(); x.State != "failed" || !strings.Contains(x.Message, "can run any command") {
		t.Errorf("%+v", x)
	}
	r.logged()
	if _, err := r.m.Forget(r.id); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.m.State(); st.Servers[0].Ready || st.Access[0].Command != "" {
		t.Errorf("%+v", st)
	}
}

func TestSetupIsValidShell(t *testing.T) {
	for _, kind := range []string{plugin.Proxmox.ID, plugin.Procyon.ID} {
		s := setup(kind, "ssh-ed25519 AAAA")
		if out, err := exec.Command("sh", "-n", "-c", s).CombinedOutput(); err != nil {
			t.Errorf("%s: %v %s", kind, err, out)
		}
		if strings.Contains(script, "DEN_UPDATE") || !strings.Contains(s, `restrict,command="/bin/sh /`) {
			t.Error(kind)
		}
	}
}

func TestOneAfterAnother(t *testing.T) {
	r := newRig(t)
	r.access()
	r.set(func() { r.n["n1"].kernel, r.n["n2"].kernel = true, true })
	r.order(Security, true, "n3", "n2", "n1")
	x := r.ended()
	if x.State != "done" || x.Items[0].Detail != "Updated and restarted" || x.Items[2].Detail != "Installed 2 packages" || x.Items[0].Log != "some text" {
		t.Fatalf("%+v", x)
	}
	r.logged("security n1", "restart n1", "security n2", "restart n2", "security n3")
	if m, _ := r.Mutes(); len(m) != 0 {
		t.Errorf("still muted: %v", m)
	}
	// Without leave to restart, it only says that one is needed.
	r.order(System, false, "n1")
	if x := r.ended(); x.State != "done" || !strings.Contains(x.Items[0].Detail, "restart is needed") {
		t.Fatalf("%+v", x)
	}
	r.logged("all n1")
	r.order(Restart, false, "n1")
	if x := r.ended(); x.State != "done" || x.Items[0].Detail != "Restarted" {
		t.Fatalf("%+v", x)
	}
	r.logged("restart n1")
	// A restart that was already waiting isn't done by a run without updates.
	r.set(func() { r.n["n1"].restart, r.n["n1"].count = true, 0 })
	r.order(System, true, "n1")
	if x := r.ended(); x.State != "done" || x.Items[0].State != "skipped" {
		t.Fatalf("%+v", x)
	}
	r.logged("all n1")
}

func TestHalts(t *testing.T) {
	r := newRig(t)
	r.access()
	r.set(func() { r.n["n1"].fail = "it would remove x" })
	r.order(System, true, "n1", "n2")
	if x := r.ended(); x.State != "failed" || x.Items[1].State != "skipped" || !strings.Contains(x.Message, "it would remove x. The servers after it weren't touched") {
		t.Fatalf("%+v", x)
	}
	r.logged("all n1")
	// A guest that doesn't come back also keeps the next server as it is.
	r.set(func() { b := r.n["n1"]; b.fail, b.kernel, b.dead = "", true, true })
	r.order(System, true, "n1", "n2")
	if x := r.ended(); x.State != "failed" || !strings.Contains(x.Message, "aren't running again: vm-n1") {
		t.Fatalf("%+v", x)
	}
	r.logged("all n1", "restart n1")
	r.set(func() { r.off, r.n["n2"].kernel = "n3", true })
	r.order(System, true, "n2")
	if x := r.ended(); x.State != "failed" || !strings.Contains(x.Message, "n3 is offline") {
		t.Fatalf("%+v", x)
	}
	r.logged("all n2")
	r.set(func() { r.off, r.n["n2"].ceph = "", true })
	r.order(Restart, true, "n2")
	if x := r.ended(); x.State != "failed" || !strings.Contains(x.Message, "Ceph") {
		t.Fatalf("%+v", x)
	}
	r.logged()
}

func TestStop(t *testing.T) {
	r := newRig(t)
	r.access()
	r.set(func() { r.n["n1"].hold, r.n["n1"].kernel = true, true })
	r.order(System, true, "n1", "n2")
	r.until("installation", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return len(r.log) == 1 })
	if r.m.Busy() == "" {
		t.Error("a shutdown would cut it off")
	}
	if err := r.m.Start(Order{Group: System, Servers: []string{r.id + "/n2"}}, "Sam", ""); err == nil {
		t.Error("two at once")
	}
	if err := r.m.Stop(); err != nil {
		t.Fatal(err)
	}
	r.set(func() { r.n["n1"].hold = false })
	if x := r.ended(); x.State != "stopped" || x.Items[0].State != "done" || x.Items[1].State != "skipped" || !strings.Contains(x.Items[0].Detail, "before the restart") {
		t.Fatalf("%+v", x)
	}
	r.logged("all n1")
}

// The controller's own server may restart in the middle of a run.
func TestGoesOnAfterRestart(t *testing.T) {
	r := newRig(t)
	r.access()
	r.set(func() { r.n["n1"].hold, r.n["n1"].kernel = true, true })
	r.order(System, true, "n1", "n2")
	r.until("installation", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return len(r.log) == 1 })
	r.start()
	r.set(func() { r.n["n1"].hold = false })
	r.m.Resume()
	r.until("restart", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return len(r.log) == 2 })
	r.start()
	r.m.Resume()
	if x := r.ended(); x.State != "done" || x.Items[0].Detail != "Updated and restarted" || x.Items[1].State != "done" {
		t.Fatalf("%+v", x)
	}
	r.logged("all n1", "restart n1", "all n2") // nothing twice
}

func (r *rig) at(s string) {
	r.t.Helper()
	z, _ := time.LoadLocation("Europe/Paris")
	x, err := time.ParseInLocation("2006-01-02 15:04", s, z)
	if err != nil {
		r.t.Fatal(err)
	}
	r.nowMu.Lock()
	r.now = x
	r.nowMu.Unlock()
	r.m.tick()
}

func TestSchedule(t *testing.T) {
	r := newRig(t)
	on := Timing{On: true, Days: []int{1, 3}, Time: "03:00", Skip: []string{r.id + "/n2"}}
	if err := r.m.SetTiming(Security, "Europe/Paris", on); err == nil {
		t.Error("there is no access yet")
	}
	r.access()
	for _, x := range []Timing{{On: true, Days: []int{1}, Time: "3:00"}, {On: true, Time: "03:00"}, {On: true, Days: []int{7}, Time: "03:00"}} {
		if r.m.SetTiming(Security, "Europe/Paris", x) == nil {
			t.Errorf("%+v was accepted", x)
		}
	}
	if r.m.SetTiming(Security, "Nowhere/Land", on) == nil || r.m.SetTiming("plugin", "UTC", on) == nil {
		t.Error("accepted")
	}
	r.at("2026-06-01 12:00") // a Monday
	if err := r.m.SetTiming(Security, "Europe/Paris", on); err != nil {
		t.Fatal(err)
	}
	r.at("2026-06-01 13:00")
	r.at("2026-06-02 03:10")
	r.at("2026-06-03 02:59")
	r.logged()
	r.at("2026-06-03 03:00")
	if x := r.ended(); x.State != "done" || x.Actor != scheduler {
		t.Fatalf("%+v", x)
	}
	r.at("2026-06-03 03:05")
	r.ended()
	r.logged("security n1", "security n3")
	// Too late is not at all.
	r.at("2026-06-08 09:00")
	r.at("2026-06-08 09:01")
	r.logged()
	on.On = false
	if err := r.m.SetTiming(Security, "Europe/Paris", on); err != nil {
		t.Fatal(err)
	}
	r.at("2026-06-10 03:00")
	r.logged()
}

func TestDockerWaitsForVault(t *testing.T) {
	r := newRig(t)
	if err := r.m.sys.SetControl(context.Background(), r.dck, map[string]string{"key": "power"}); err != nil {
		t.Fatal(err)
	}
	r.until("updates", func() bool { return len(r.m.guests(Timing{})) == 2 })
	r.at("2026-06-01 12:00")
	if err := r.m.SetTiming(Docker, "Europe/Paris", Timing{On: true, Days: []int{2}, Time: "04:00", Restart: true, Skip: []string{r.dck + "|db"}}); err != nil {
		t.Fatal(err)
	}
	r.v.Lock()
	r.at("2026-06-02 04:00")
	r.at("2026-06-02 04:01")
	r.at("2026-06-02 18:00")
	r.logged()
	if len(r.alerts) != 1 || !strings.Contains(r.alerts[0], "1 Docker update waiting") {
		t.Errorf("%q", r.alerts)
	}
	if st, _ := r.m.State(); !slices.Equal(st.Waiting, []string{Docker}) || st.Schedule.Groups[Docker].Restart {
		t.Errorf("%+v", st.Schedule)
	}
	if err := r.v.Unlock("a vault passphrase"); err != nil {
		t.Fatal(err)
	}
	r.at("2026-06-02 18:01")
	if x := r.ended(); x.State != "done" || len(x.Items) != 1 {
		t.Fatalf("%+v", x)
	}
	r.at("2026-06-02 18:02")
	r.ended()
	r.logged("docker web:1")
}
