package shutdown

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spacegoose02/den-controller/internal/audit"
	"github.com/Spacegoose02/den-controller/internal/db"
	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/sshx"
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

// home is a stand-in for three servers: Proxmox, Unraid and Procyon, which runs
// the controller. It writes down everything that is asked of them, in order.
type home struct {
	mu      sync.Mutex
	log     []string
	state   map[string]string // guests, and "array"
	stuck   map[string]bool   // guests that don't stop
	parity  bool
	noArray bool // the control key may not touch the array
	slow    bool // Unraid's web server gives up before the array has stopped
	ups     string
	charge  int
	off     map[string]bool // by SSH address
	loose   bool            // the SSH key isn't restricted
	refuse  map[string]bool // servers that refuse the shutdown
	stayOn  map[string]bool // servers that take it and stay on
}

func (h *home) did(f string, a ...any) { h.log = append(h.log, fmt.Sprintf(f, a...)) }

func (h *home) pve(w http.ResponseWriter, q *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	power := strings.Contains(q.Header.Get("Authorization"), "!power")
	switch p := strings.TrimPrefix(q.URL.Path, "/api2/json"); {
	case p == "/access/permissions":
		fmt.Fprintf(w, `{"data":{"/":{"VM.Audit":1%s}}}`, map[bool]string{true: `,"VM.PowerMgmt":1`}[power])
	case p == "/version":
		io.WriteString(w, `{"data":{"version":"9"}}`)
	case p == "/cluster/resources":
		fmt.Fprintf(w, `{"data":[{"type":"node","node":"pve","status":"online"},{"type":"qemu","vmid":1,"name":"win","node":"pve","status":"%s"},{"type":"lxc","vmid":2,"name":"pihole","node":"pve","status":"running"}]}`, h.state["win"])
	case q.Method == "POST" && power:
		h.did("%s", p)
		if !h.stuck["win"] {
			h.state["win"] = map[bool]string{true: "stopped", false: "running"}[strings.HasSuffix(p, "shutdown")]
		}
		io.WriteString(w, `{"data":"UPID:pve:1"}`)
	case strings.Contains(p, "/tasks/"):
		fmt.Fprintf(w, `{"data":{"status":"stopped","exitstatus":"%s"}}`, map[bool]string{true: "got timeout", false: "OK"}[h.stuck["win"]])
	default:
		w.WriteHeader(403)
	}
}

func (h *home) unraid(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Query     string
		Variables struct{ ID string }
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	h.mu.Lock()
	defer h.mu.Unlock()
	data := func(f string, a ...any) { fmt.Fprintf(w, `{"data":`+f+`}`, a...) }
	control := r.Header.Get("X-Api-Key") == "control"
	switch q := in.Query; {
	case strings.HasPrefix(q, "{me"):
		extra := ""
		if control {
			extra = `{"resource":"DOCKER","actions":["UPDATE_ANY"]}`
			if !h.noArray {
				extra += `,{"resource":"ARRAY","actions":["UPDATE_ANY"]}`
			}
		}
		data(`{"me":{"roles":["VIEWER"],"permissions":[%s]}}`, extra)
	case strings.HasPrefix(q, "{info"):
		data(`{"info":{"os":{"hostname":"tower"},"versions":{"core":{"unraid":"7.3.1"}}}}`)
	case strings.HasPrefix(q, "{array"):
		data(`{"array":{"state":"%s","parityCheckStatus":{"running":%v,"progress":40}}}`, h.state["array"], h.parity)
	case strings.HasPrefix(q, "{docker") && h.state["array"] == "STARTED":
		data(`{"docker":{"containers":[{"id":"web","names":["/web"],"state":"%s"},{"id":"db","names":["/postgres"],"state":"%s"}]}}`, h.state["web"], h.state["db"])
	case strings.HasPrefix(q, "{upsDevices"):
		data(`{"upsDevices":[{"id":"u","name":"Rack","status":"%s","battery":{"chargeLevel":%d,"estimatedRuntime":600},"power":{"loadPercentage":20}}]}`, h.ups, h.charge)
	case strings.HasPrefix(q, "mutation{array") && control && !h.noArray:
		stop := strings.Contains(q, "STOP")
		h.did("array %v", map[bool]string{true: "stop", false: "start"}[stop])
		h.state["array"] = map[bool]string{true: "STOPPED", false: "STARTED"}[stop]
		if h.slow {
			w.WriteHeader(504)
			return
		}
		data(`{"array":{"setState":{"state":"x"}}}`)
	case strings.HasPrefix(q, "mutation") && control:
		id := in.Variables.ID
		stop := strings.Contains(q, "stop(")
		h.did("%s %s", map[bool]string{true: "stop", false: "start"}[stop], id)
		if !h.stuck[id] {
			h.state[id] = map[bool]string{true: "EXITED", false: "RUNNING"}[stop]
			data(`{"docker":{"stop":{"id":"x"}}}`)
			return
		}
		io.WriteString(w, `{"errors":[{"message":"it hangs"}]}`)
	default:
		io.WriteString(w, `{"errors":[{"message":"Forbidden resource","extensions":{"code":"FORBIDDEN"}}]}`)
	}
}

func (h *home) procyon(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Method string
		Params struct{ Name string }
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	text := map[string]string{"system_info": `{"hostname":"nas"}`, "list_apps": `[{"name":"den-controller","state":"running"},{"name":"ringtail","state":"running"}]`}[in.Params.Name]
	switch {
	case in.Method == "tools/list":
		io.WriteString(w, `{"result":{"tools":[{"name":"a","annotations":{"readOnlyHint":true}}]}}`)
	case text == "":
		io.WriteString(w, `{"error":{"message":"no"}}`)
	default:
		b, _ := json.Marshal(text)
		fmt.Fprintf(w, `{"result":{"content":[{"type":"text","text":%s}]}}`, b)
	}
}

func (h *home) HostKey(_ context.Context, addr string) (string, string, error) {
	return "key of " + addr, "SHA256:" + addr, nil
}

var sum = regexp.MustCompile(`\((\d+)\+(\d+)\)`)

func (h *home) Run(_ context.Context, addr, hostKey, key, cmd string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if hostKey != "key of "+addr || !strings.Contains(key, "PRIVATE KEY") {
		return "", errors.New("wrong key")
	}
	if h.off[addr] {
		return "", errors.New("no route to host")
	}
	if cmd == cmdOff {
		h.did("off %s", addr)
		if h.refuse[addr] {
			return "", errors.New("permission denied")
		}
		h.off[addr] = !h.stayOn[addr]
		return "", sshx.ErrDropped
	}
	if x := sum.FindStringSubmatch(cmd); h.loose && x != nil {
		a, _ := strconv.Atoi(x[1])
		b, _ := strconv.Atoi(x[2])
		return fmt.Sprintln(a + b), nil
	}
	return ready + "\n", nil
}

type rig struct {
	*home
	t       *testing.T
	m       *Manager
	sys     *systems.Manager
	v       *vault.Vault
	al      *audit.Log
	stop    func()
	restart func() *Manager
	ids     map[string]string
}

const pve, tower, nas = "192.0.2.1:22", "192.0.2.2:22", "192.0.2.3:22"

func newRig(t *testing.T) *rig {
	t.Helper()
	t.Parallel()
	h := &home{state: map[string]string{"win": "running", "array": "STARTED", "web": "RUNNING", "db": "RUNNING"},
		stuck: map[string]bool{}, ups: "ONLINE", charge: 100, off: map[string]bool{}, refuse: map[string]bool{}, stayOn: map[string]bool{}}
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "den.db"))
	if err != nil {
		t.Fatal(err)
	}
	v, err := vault.Open(d, filepath.Join(t.TempDir(), "k"), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetPassphrase("a vault passphrase"); err != nil {
		t.Fatal(err)
	}
	al, _ := audit.New(d, "")
	ctx, cancel := context.WithCancel(context.Background())
	sys, err := systems.New(ctx, d, v)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{home: h, t: t, sys: sys, v: v, al: al, stop: cancel, ids: map[string]string{}}
	r.restart = func() *Manager {
		m, err := New(ctx, d, v, sys, al, h)
		if err != nil {
			t.Fatal(err)
		}
		m.offGap, m.offFor = 2*time.Millisecond, 200*time.Millisecond
		m.alive = func(_ context.Context, addr string) bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return !h.off[addr]
		}
		return m
	}
	t.Cleanup(func() { cancel(); sys.Wait(); d.Close() })
	add := func(kind, name string, f http.HandlerFunc, look, control map[string]string) {
		ts := httptest.NewServer(f)
		t.Cleanup(ts.Close)
		s, err := sys.Save(ctx, "", systems.Input{Kind: kind, Name: name, URL: ts.URL, AllowHTTP: true, Secrets: look})
		if err != nil {
			t.Fatal(err)
		}
		r.ids[name] = s.ID
		if control != nil {
			if err := sys.SetControl(ctx, s.ID, control); err != nil {
				t.Fatal(err)
			}
		}
		sys.Fresh(s.ID)
	}
	add("procyon", "Nas", h.procyon, map[string]string{"token": "x"}, nil)
	add("unraid", "Tower", h.unraid, map[string]string{"key": "look"}, map[string]string{"key": "control"})
	add("proxmox", "Lab", h.pve, map[string]string{"tokenId": "d@pve!look", "token": "x"}, map[string]string{"tokenId": "d@pve!power", "token": "x"})
	r.m = r.restart()
	return r
}

func (r *rig) access() {
	r.t.Helper()
	for n, a := range map[string]string{"Lab": pve, "Tower": tower, "Nas": nas} {
		if _, err := r.m.Prepare(context.Background(), r.ids[n], a); err != nil {
			r.t.Fatal(err)
		}
		if _, err := r.m.Verify(context.Background(), r.ids[n]); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *rig) plan(kind, name string) Plan {
	r.t.Helper()
	p, err := r.m.Plan(kind, r.ids[name])
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

// do runs a plan to its end and returns the result.
func (r *rig) do(kind, name string) Run {
	r.t.Helper()
	p := r.plan(kind, name)
	if err := r.m.Start(kind, r.ids[name], p.Hash, "me", "192.0.2.9"); err != nil {
		r.t.Fatal(err)
	}
	return r.ended()
}

func (r *rig) ended() Run {
	r.t.Helper()
	for range 2000 {
		s, err := r.m.State()
		if err != nil {
			r.t.Fatal(err)
		}
		if s.Active == nil && len(s.Runs) > 0 {
			return s.Runs[0]
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.t.Fatal("the run never ended")
	return Run{}
}

func (r *rig) logged(want ...string) {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Equal(r.log, want) {
		r.t.Errorf("did  %q\nwant %q", r.log, want)
	}
	r.log = nil
}

func has(l []string, part string) bool {
	return slices.ContainsFunc(l, func(s string) bool { return strings.Contains(s, part) })
}

func TestArray(t *testing.T) {
	r := newRig(t)
	r.parity, r.slow = true, true
	r.sys.Fresh(r.ids["Tower"])
	if p := r.plan(Array, "Tower"); !has(p.Warnings, "parity check or disk rebuild (40%)") || len(p.Blockers) > 0 {
		t.Errorf("plan %+v", p)
	}
	if run := r.do(Array, "Tower"); run.State != "done" || len(run.Stopped) != 2 {
		t.Errorf("run %+v", run)
	}
	r.logged("stop web", "stop db", "array stop")
	if p := r.plan(Array, "Tower"); !has(p.Blockers, "already stopped") {
		t.Errorf("blockers %v", p.Blockers)
	}
	// And back: the array first, then the database before what uses it.
	if run := r.do(Back, "Tower"); run.State != "done" {
		t.Errorf("run %+v", run)
	}
	r.logged("array start", "start db", "start web")
	if p := r.plan(Back, ""); !has(p.Blockers, "Nothing from the last") {
		t.Errorf("blockers %v", p.Blockers)
	}
	if err := r.m.Start(Array, r.ids["Tower"], "old", "me", ""); !errors.Is(err, ErrChanged) {
		t.Errorf("a plan nobody saw was started: %v", err)
	}
	r.v.Lock()
	if err := r.m.Start(Array, r.ids["Tower"], r.plan(Array, "Tower").Hash, "me", ""); !errors.Is(err, vault.ErrLocked) {
		t.Errorf("ran with a locked vault: %v", err)
	}
	if _, err := r.m.Plan(Array, r.ids["Lab"]); err == nil {
		t.Error("Proxmox has no array")
	}
	r.logged()
}

func TestHaltsOnFailure(t *testing.T) {
	r := newRig(t)
	r.stuck["web"] = true
	run := r.do(Array, "Tower")
	if run.State != "failed" || !strings.Contains(run.Message, "web (Unraid said: it hangs)") {
		t.Errorf("run %+v", run)
	}
	r.logged("stop web") // neither the database nor the array
	if run.Steps[1].State != "failed" || run.Steps[2].State != "skipped" || run.Steps[3].State != "skipped" {
		t.Errorf("steps %+v", run.Steps)
	}

	// A key without the right to the array fails before anything stops.
	r.stuck["web"], r.noArray = false, true
	if run := r.do(Array, "Tower"); run.State != "failed" || !strings.Contains(run.Message, "Update for Array") {
		t.Errorf("run %+v", run)
	}
	r.logged()
}

func TestEverything(t *testing.T) {
	r := newRig(t)
	if p := r.plan(All, ""); !has(p.Blockers, "Set up shutdown access for Lab") {
		t.Errorf("blockers %v", p.Blockers)
	}
	r.access()
	if p := r.plan(All, ""); len(p.Blockers) > 0 || !has(p.Warnings, "Left for Lab to stop by itself at the end: pihole") || !has(p.Warnings, "Nas goes last") {
		t.Errorf("plan %+v", p)
	}
	r.stayOn[nas] = true // the controller would be gone by now
	run := r.do(All, "")
	r.logged("/nodes/pve/qemu/1/status/shutdown", "stop web", "stop db", "array stop", "off "+pve, "off "+tower, "off "+nas)
	if run.State != "failed" || !strings.Contains(run.Message, "still answers") {
		t.Errorf("a server that stays on isn't reported: %+v", run)
	}

	// The next start of the controller finds everything off but its own server.
	r.off[nas] = false
	list, _ := r.m.runs(1)
	list[0].State, list[0].Message, list[0].Ended = "handed", "Nas was told to shut down", 0
	r.m.save(&list[0])
	r.m = r.restart()
	if s, _ := r.m.State(); s.Runs[0].State != "done" || !strings.Contains(s.Runs[0].Message, "started again") {
		t.Errorf("runs %+v", s.Runs[0])
	}
}

func TestCutOff(t *testing.T) {
	r := newRig(t)
	run := Run{Kind: All, State: "running", Steps: []Step{{State: "done"}, {State: "running"}, {State: "waiting"}}, Stopped: []Ref{{System: r.ids["Tower"], ID: "container/web", Name: "web"}}}
	r.m.save(&run)
	r.m = r.restart()
	s, _ := r.m.State()
	if x := s.Runs[0]; x.State != "failed" || x.Steps[1].State != "failed" || x.Steps[2].State != "skipped" || s.Active != nil {
		t.Errorf("run %+v", x)
	}
}

func TestStop(t *testing.T) {
	r := newRig(t)
	r.access()
	r.stayOn[pve] = true
	r.m.offFor = time.Minute
	p := r.plan(Server, "Lab")
	if err := r.m.Start(Server, r.ids["Lab"], p.Hash, "me", ""); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Start(Server, r.ids["Lab"], p.Hash, "me", ""); err == nil {
		t.Error("two runs at once")
	}
	for range 1000 {
		r.mu.Lock()
		n := len(r.log)
		r.mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := r.m.Stop(); err != nil {
		t.Error(err)
	}
	if run := r.ended(); run.State != "stopped" {
		t.Errorf("run %+v", run)
	}
	if r.m.Stop() == nil {
		t.Error("stopped nothing")
	}
}

func TestAccess(t *testing.T) {
	r := newRig(t)
	id := r.ids["Lab"]
	for _, a := range []string{"", "a b", "192.0.2.1:0", "host;reboot", "192.0.2.1:99999", "root@192.0.2.1"} {
		if _, err := r.m.Prepare(context.Background(), id, a); err == nil {
			t.Errorf("accepted %q", a)
		}
	}
	tg, err := r.m.Prepare(context.Background(), id, "192.0.2.1")
	if err != nil || tg.Access.Ready || tg.Access.Address != pve || !strings.Contains(tg.Access.Command, `restrict,command="`) || strings.Contains(tg.Access.Command, "PRIVATE") {
		t.Fatalf("%+v %v", tg.Access, err)
	}
	// A key that can do more than shut down is never used.
	r.loose = true
	if _, err := r.m.Verify(context.Background(), id); err == nil || !strings.Contains(err.Error(), "any command") {
		t.Errorf("a full key passed: %v", err)
	}
	if p := r.plan(Server, "Lab"); !has(p.Blockers, "Set up shutdown access") {
		t.Errorf("blockers %v", p.Blockers)
	}
	r.loose = false
	if _, err := r.m.Verify(context.Background(), id); err != nil {
		t.Error(err)
	}
	// One that becomes too powerful later is dropped before anything stops.
	r.loose = true
	if run := r.do(Server, "Lab"); run.State != "failed" {
		t.Errorf("run %+v", run)
	}
	r.logged()
	if tg, _ := r.m.target(id); tg.Access.Ready {
		t.Error("the key is still in use")
	}
	if _, err := r.m.Forget(id); err != nil {
		t.Error(err)
	}
	if _, err := r.v.Get(id, vault.Always, secretName("")); !errors.Is(err, vault.ErrNotFound) {
		t.Errorf("the key is still stored: %v", err)
	}
}

// tickNow makes a new reading and looks at it. Readings count once a second.
func (r *rig) tickNow() {
	r.t.Helper()
	time.Sleep(1100 * time.Millisecond)
	r.sys.Fresh(r.ids["Tower"])
	r.m.tick()
}

func TestPowerCut(t *testing.T) {
	r := newRig(t)
	auto := AutoSettings{On: true, System: r.ids["Tower"], UPS: "ups/u", Charge: 50}
	if err := r.m.SetAuto(context.Background(), auto); err == nil {
		t.Error("turned on without shutdown access")
	}
	r.access()
	r.set("ONBATT", 20)
	r.tickNow()
	r.tickNow()
	r.logged() // off until someone turns it on
	r.set("ONLINE", 100)
	r.sys.Fresh(r.ids["Tower"])
	if err := r.m.SetAuto(context.Background(), auto); err != nil {
		t.Fatal(err)
	}
	r.v.Lock() // nobody is there to open it

	r.set("ONBATT", 80)
	r.tickNow()
	r.tickNow()
	r.set("COMMLOST", 10)
	r.tickNow()
	r.tickNow()
	r.set("ONBATT", 50)
	r.tickNow()
	r.m.tick() // the same reading again
	r.logged() // one reading isn't enough

	r.refuse[pve] = true
	r.tickNow()
	run := r.ended()
	r.logged("off "+pve, "off "+tower) // goes on after a failure, and leaves its own server alone
	if run.State != "failed" || !strings.Contains(run.Message, "Lab") || run.Kind != Auto {
		t.Errorf("run %+v", run)
	}
	r.tickNow()
	r.tickNow()
	r.logged() // once for each power cut
}

func (r *rig) set(ups string, charge int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ups, r.charge = ups, charge
}

func TestPowerReturns(t *testing.T) {
	r := newRig(t)
	r.access()
	if err := r.m.SetAuto(context.Background(), AutoSettings{On: true, System: r.ids["Tower"], UPS: "ups/u", Charge: 50, Host: true}); err != nil {
		t.Fatal(err)
	}
	r.m.offFor = time.Minute
	r.stayOn[pve] = true
	r.set("ONBATT", 30)
	r.tickNow()
	r.tickNow()
	r.set("ONLINE", 30)
	r.tickNow()
	if run := r.ended(); run.State != "stopped" || !strings.Contains(run.Message, "power came back") {
		t.Errorf("run %+v", run)
	}
	r.logged("off " + pve)
}

func TestDue(t *testing.T) {
	a := AutoSettings{Charge: 50, Minutes: 5, After: 10}
	for _, x := range []struct {
		state   string
		charge  float64
		runtime int64
		on      int64
		want    bool
	}{
		{"online", 10, 10, 9999, false}, {"unknown", 10, 10, 9999, false}, {"off", 0, 0, 9999, false},
		{"battery", 51, 301, 599, false}, {"battery", 50, 0, 0, true}, {"battery", -1, 0, 0, false}, {"battery", 100, 300, 0, true},
		{"battery", 100, 3600, 600, true}, // what Unraid reports when the UPS says nothing
		{"low", -1, 0, 0, true},
	} {
		if got := a.due(plugin.UPS{State: x.state, Charge: x.charge, Runtime: x.runtime}, x.on); got != x.want {
			t.Errorf("%+v: %v", x, got)
		}
	}
}

// The order and the exceptions, without any server.
func TestOrder(t *testing.T) {
	r := newRig(t)
	names := func() (out []string) {
		v, err := r.m.look()
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range v.targets {
			n := x.Name
			if x.Host {
				n += "*"
			}
			if x.Carrier {
				n += "!"
			}
			out = append(out, n)
		}
		return out
	}
	if got := names(); !slices.Equal(got, []string{"Lab", "Tower", "Nas*"}) {
		t.Errorf("usual order %v", got)
	}
	if err := r.m.Save(Change{Order: []string{r.ids["Nas"], r.ids["Tower"], r.ids["Lab"]}}); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, []string{"Tower", "Lab", "Nas*"}) {
		t.Errorf("the controller's server isn't last: %v", got)
	}
	// Nas turns out to be a virtual machine on the Proxmox server.
	v, _ := r.m.look()
	for i := range v.systems {
		if d := v.systems[i].Status.Data; v.systems[i].Name == "Lab" {
			c := *d
			c.Guests = append(slices.Clone(d.Guests), plugin.Guest{ID: "pve/qemu/9", Name: "nas", Kind: "vm", State: "running", Actions: []string{plugin.Stop}})
			v.systems[i].Status.Data = &c
		}
	}
	v.locate()
	p, _ := v.plan(All, "", nil)
	if !has(p.Warnings, "Lab stays on, because the controller's own server runs inside it") {
		t.Errorf("warnings %v", p.Warnings)
	}
	for _, s := range p.Steps {
		if s.System == r.ids["Lab"] {
			t.Errorf("touches the server that carries the controller: %+v", s)
		}
	}
	if p, _ := v.plan(Server, r.ids["Lab"], nil); len(p.Blockers) == 0 {
		t.Error("the server that carries the controller can be shut down")
	}
	// Game servers on another system go before everything else.
	v.systems = append(v.systems, systems.System{ID: "g", Kind: "other", Name: "Games", Control: true, Status: systems.Status{State: "ok",
		Data: &plugin.Snapshot{Guests: []plugin.Guest{{ID: "1", Name: "world", Kind: "game", State: "running", Actions: []string{plugin.Stop}}}}}})
	if p, _ := v.plan(All, "", nil); p.Steps[1].System != "g" || !slices.Contains(p.controls, "g") {
		t.Errorf("steps %+v", p.Steps)
	}
	if p, _ := v.plan(Array, r.ids["Tower"], nil); !has(p.Warnings, "1 running game server on Games") || p.Steps[1].System == "g" {
		t.Errorf("plan %+v", p)
	}
	// An update that is still going holds a shutdown back. A failed one doesn't.
	tower := slices.IndexFunc(v.systems, func(s systems.System) bool { return s.Name == "Tower" })
	v.systems[tower].Jobs = []systems.Job{{Name: "web", Action: plugin.Install, Error: "no"}}
	if p, _ := v.plan(Array, r.ids["Tower"], nil); has(p.Blockers, "being updated") {
		t.Errorf("blockers %v", p.Blockers)
	}
	v.systems[tower].Jobs[0].Error = ""
	if p, _ := v.plan(Array, r.ids["Tower"], nil); !has(p.Blockers, "web on Tower is being updated") {
		t.Errorf("blockers %v", p.Blockers)
	}
	// A container that was updated while it was stopped has a new ID.
	d := *v.systems[tower].Status.Data
	d.Guests = []plugin.Guest{{ID: "container/new", Name: "web", Kind: "container", State: "stopped", Actions: []string{plugin.Start}}}
	v.systems[tower].Status.Data = &d
	last := &Run{Stopped: []Ref{{System: r.ids["Tower"], ID: "container/web", Name: "web", Kind: "container"}}}
	if p, _ := v.plan(Back, "", last); len(p.Steps) != 2 || p.Steps[1].Guests[0].ID != "container/new" {
		t.Errorf("plan %+v", p)
	}
	// Nobody knows where the controller is.
	v.set.Host = ""
	for i := range v.targets {
		v.targets[i].Host, v.targets[i].Carrier = false, false
	}
	v.known = false
	if p, _ := v.plan(All, "", nil); !has(p.Blockers, "Say which server") {
		t.Errorf("blockers %v", p.Blockers)
	}
}
