// Package patch installs updates on the servers themselves, by hand and on a
// schedule. It reaches a server with an SSH key that can only run den-update.sh.
package patch

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Spacegoose02/den-controller/internal/audit"
	"github.com/Spacegoose02/den-controller/internal/db"
	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/shutdown"
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

//go:embed den-update.sh
var script string

func init() {
	db.Add("patch", `CREATE TABLE patch_access (
		system_id TEXT PRIMARY KEY REFERENCES systems(id) ON DELETE CASCADE,
		public_key TEXT NOT NULL
	);
	CREATE TABLE patch_servers (
		system_id TEXT NOT NULL REFERENCES systems(id) ON DELETE CASCADE,
		node TEXT NOT NULL,
		address TEXT NOT NULL,
		host_key TEXT NOT NULL,
		fingerprint TEXT NOT NULL,
		ready INTEGER NOT NULL DEFAULT 0,
		checked_at INTEGER NOT NULL DEFAULT 0,
		error TEXT NOT NULL DEFAULT '',
		report TEXT NOT NULL DEFAULT '{}',
		PRIMARY KEY (system_id, node)
	);
	CREATE TABLE patch_runs (id INTEGER PRIMARY KEY, data TEXT NOT NULL);`)
}

// Servers lists the machines, in the order to restart them. The shutdown
// manager has it.
type Servers interface {
	State() (shutdown.State, error)
}

type Manager struct {
	db      *sql.DB
	vault   *vault.Vault
	sys     *systems.Manager
	audit   *audit.Log
	servers Servers
	shell   shutdown.Shell
	root    context.Context

	// Alerts may be nil. Set it before Watch.
	Alerts shutdown.Alerts

	// Tests change these, so that they don't have to wait.
	now      func() time.Time
	gap      time.Duration // between looks at a server that is busy
	workFor  time.Duration // the longest an installation may take
	bootFor  time.Duration // the longest a restart may take
	guestFor time.Duration // then how long its guests may take to start

	mu     sync.Mutex
	active *Run
	cancel context.CancelCauseFunc
	told   map[string]bool // groups whose wait for the vault was announced; only tick uses it

	schedMu sync.Mutex
}

func New(ctx context.Context, d *sql.DB, v *vault.Vault, sys *systems.Manager, al *audit.Log, servers Servers, sh shutdown.Shell) *Manager {
	return &Manager{db: d, vault: v, sys: sys, audit: al, servers: servers, shell: sh, root: ctx, now: time.Now, told: map[string]bool{},
		gap: 5 * time.Second, workFor: 90 * time.Minute, bootFor: 20 * time.Minute, guestFor: 10 * time.Minute}
}

func bad(f string, a ...any) error { return systems.InputError{Err: fmt.Errorf(f, a...)} }

// can lists the kinds of system whose servers are updated with apt.
func can(kind string) bool { return kind == plugin.Proxmox.ID || kind == plugin.Procyon.ID }

// Server is one machine that apt can update.
type Server struct {
	ID       string `json:"id"` // the system's ID, plus /node when it has several
	System   string `json:"system"`
	Node     string `json:"node,omitempty"`
	Name     string `json:"name"`
	KindName string `json:"kindName"`
	Host     bool   `json:"host"`    // the controller runs here
	Carrier  bool   `json:"carrier"` // or in a virtual machine here
	Online   bool   `json:"online"`
	Ready    bool   `json:"ready"`
	// Error is why the last check failed. An unreachable server stays ready.
	Error     string `json:"error,omitempty"`
	CheckedAt int64  `json:"checkedAt,omitempty"`
	Report    Report `json:"report"`

	kind, address, hostKey string
}

// Report is what the server said about itself.
type Report struct {
	Count    int      `json:"count"`
	Security []string `json:"security,omitempty"` // names of packages with a security fix
	Remove   []string `json:"remove,omitempty"`   // what the updates would remove
	Restart  bool     `json:"restart"`            // a newer kernel waits for a restart
	Ceph     bool     `json:"ceph,omitempty"`
}

// Access is the SSH key for one system. A Proxmox cluster shares one.
type Access struct {
	System      string `json:"system"`
	Name        string `json:"name"`
	KindName    string `json:"kindName"`
	Suggested   string `json:"suggested"`
	Address     string `json:"address,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Command     string `json:"command,omitempty"`
	Ready       bool   `json:"ready"`
	Error       string `json:"error,omitempty"`
}

// State is everything the page shows.
type State struct {
	Servers  []Server `json:"servers"`
	Access   []Access `json:"access"`
	Schedule Schedule `json:"schedule"`
	Waiting  []string `json:"waiting"` // groups that wait for the vault
	Active   *Run     `json:"active,omitempty"`
	Runs     []Run    `json:"runs"`
}

func (m *Manager) State() (State, error) {
	list, access, err := m.look()
	if err != nil {
		return State{}, err
	}
	out := State{Servers: list, Access: access, Waiting: []string{}}
	if out.Schedule, err = m.Schedule(); err != nil {
		return out, err
	}
	for _, g := range groups {
		if out.Schedule.Groups[g].Due != 0 {
			out.Waiting = append(out.Waiting, g)
		}
	}
	m.mu.Lock()
	if m.active != nil {
		r := m.active.clone()
		out.Active = &r
	}
	m.mu.Unlock()
	out.Runs, err = m.runs(15)
	return out, err
}

type row struct {
	address, hostKey, fingerprint, err string
	ready                              bool
	checked                            int64
	report                             Report
}

func (m *Manager) stored() (map[string]map[string]row, map[string]string, error) {
	keys := map[string]string{}
	rows, err := m.db.Query(`SELECT system_id,public_key FROM patch_access`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, k string
		if err := rows.Scan(&id, &k); err != nil {
			return nil, nil, err
		}
		keys[id] = k
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	if rows, err = m.db.Query(`SELECT system_id,node,address,host_key,fingerprint,ready,checked_at,error,report FROM patch_servers`); err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	out := map[string]map[string]row{}
	for rows.Next() {
		var id, node string
		var raw []byte
		var x row
		if err := rows.Scan(&id, &node, &x.address, &x.hostKey, &x.fingerprint, &x.ready, &x.checked, &x.err, &raw); err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(raw, &x.report); err != nil {
			return nil, nil, err
		}
		if out[id] == nil {
			out[id] = map[string]row{}
		}
		out[id][node] = x
	}
	return out, keys, rows.Err()
}

// look lists the servers. The one that runs the controller comes last, after
// one that carries it.
func (m *Manager) look() ([]Server, []Access, error) {
	st, err := m.servers.State()
	if err != nil {
		return nil, nil, err
	}
	all, err := m.sys.List()
	if err != nil {
		return nil, nil, err
	}
	rows, keys, err := m.stored()
	if err != nil {
		return nil, nil, err
	}
	list, access := []Server{}, []Access{}
	for _, s := range all {
		if !can(s.Kind) {
			continue
		}
		a := Access{System: s.ID, Name: s.Name, KindName: s.KindName}
		if u, err := url.Parse(s.URL); err == nil {
			a.Suggested = u.Hostname()
		}
		if k := keys[s.ID]; k != "" {
			first := rows[s.ID][entry]
			a.Address, a.Fingerprint, a.Error, a.Ready = first.address, first.fingerprint, first.err, first.ready
			a.Command = setup(s.Kind, k)
		}
		access = append(access, a)
	}
	for _, t := range st.Targets {
		at := slices.IndexFunc(all, func(s systems.System) bool { return s.ID == t.System })
		if at < 0 || !can(all[at].Kind) {
			continue
		}
		s := all[at]
		x := Server{ID: t.ID, System: t.System, Node: t.Node, Name: t.Name, KindName: t.KindName, Host: t.Host, Carrier: t.Carrier, kind: s.Kind,
			Online: !slices.Contains([]string{"down", "auth", "cert"}, t.State)}
		if x.Node == "" && s.Status.Data != nil && len(s.Status.Data.Nodes) == 1 && s.Kind == plugin.Proxmox.ID {
			x.Node = s.Status.Data.Nodes[0].Name
		}
		if r, ok := rows[t.System][x.Node]; ok {
			x.address, x.hostKey, x.Ready, x.Error, x.CheckedAt, x.Report = r.address, r.hostKey, r.ready, r.err, r.checked, r.report
		}
		list = append(list, x)
	}
	slices.SortStableFunc(list, func(a, b Server) int { return last(a) - last(b) })
	return list, access, nil
}

func last(s Server) int {
	switch {
	case s.Host:
		return 2
	case s.Carrier:
		return 1
	}
	return 0
}

// at finds a server by what was stored about it, because the controller may
// have started a moment ago and not seen its systems yet.
func (m *Manager) at(x *Item) (Server, error) {
	rows, _, err := m.stored()
	if err != nil {
		return Server{}, err
	}
	r, ok := rows[x.System][x.Node]
	if !ok || !r.ready || r.hostKey == "" {
		return Server{}, errors.New("its update access doesn't work any more")
	}
	return Server{ID: x.ID, System: x.System, Node: x.Node, Name: x.Name, address: r.address, hostKey: r.hostKey}, nil
}

func (s Server) item() Item {
	return Item{ID: s.ID, System: s.System, Node: s.Node, Name: s.Name, State: "waiting"}
}

func (m *Manager) note(actor, ip, action, target string, err error, detail string) {
	res := "ok"
	if err != nil {
		res, detail = "failed", err.Error()
	}
	if e := m.audit.Add(audit.Entry{Actor: actor, IP: ip, Action: action, Target: target, Result: res, Detail: detail}); e != nil {
		log.Printf("audit: could not record %s: %v", action, e)
	}
}

func (m *Manager) tell(level, text string) {
	if m.Alerts == nil {
		return
	}
	if err := m.Alerts.Event("", "", level, text); err != nil {
		log.Printf("patch: could not send an alert: %v", err)
	}
}

// answer is what the script printed.
type answer map[string][]string

func (a answer) one(k string) string {
	if v := a[k]; len(v) > 0 {
		return v[0]
	}
	return ""
}

var errSilent = errors.New("the server didn't answer")

// ask runs one command of the script on a server.
func (m *Manager) ask(ctx context.Context, system, address, hostKey, command string) (answer, error) {
	key, err := m.vault.Get(system, vault.Always, secretName)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	out, err := m.shell.Run(ctx, address, hostKey, key, command)
	a := answer{}
	for l := range strings.Lines(out) {
		if k, v, ok := strings.Cut(strings.TrimRight(l, "\n"), "="); ok {
			a[k] = append(a[k], v)
		}
	}
	if err != nil {
		return a, plugin.Explain(err)
	}
	if a.one("den-update") != "1" {
		return a, keyError("the server gave an unexpected answer. Run the setup commands there again")
	}
	if e := a.one("error"); e != "" {
		return a, errors.New(e)
	}
	return a, nil
}
