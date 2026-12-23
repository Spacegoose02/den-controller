// Package shutdown stops arrays and servers in a safe order: virtual machines
// and containers first, then the array, then the servers themselves, with the
// server that runs the controller last.
//
// There are two ways to stop things. A person's shutdown uses the control
// credentials, which need the vault's passphrase, to stop each guest and check
// that it stopped. A power cut has nobody to type a passphrase, so it uses only
// an SSH key for each server that can do one thing: shut that server down. The
// server then stops its own guests and array.
package shutdown

import (
	"context"
	"database/sql"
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
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

func init() {
	db.Add("shutdown", `CREATE TABLE shutdown_targets (
		system_id TEXT NOT NULL REFERENCES systems(id) ON DELETE CASCADE,
		node TEXT NOT NULL,
		position INTEGER,
		included INTEGER NOT NULL DEFAULT 1,
		address TEXT NOT NULL DEFAULT '',
		ip TEXT NOT NULL DEFAULT '',
		host_key TEXT NOT NULL DEFAULT '',
		fingerprint TEXT NOT NULL DEFAULT '',
		public_key TEXT NOT NULL DEFAULT '',
		ready INTEGER NOT NULL DEFAULT 0,
		checked_at INTEGER NOT NULL DEFAULT 0,
		error TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (system_id, node)
	);
	CREATE TABLE shutdown_runs (id INTEGER PRIMARY KEY, data TEXT NOT NULL);`)
}

// Kinds of run.
const (
	Array  = "array"  // one server's guests, then its array
	Server = "server" // the same, then that server's power
	All    = "all"    // every included server, in order
	Back   = "back"   // starts what an earlier run stopped
	Auto   = "auto"   // a power cut: servers only, without the vault
)

type Manager struct {
	db    *sql.DB
	vault *vault.Vault
	sys   *systems.Manager
	audit *audit.Log
	shell Shell
	root  context.Context

	// Alerts may be nil. Set it before the first run and before Watch.
	Alerts Alerts
	// Busy may be nil. It says why a person's shutdown has to wait, or "". A
	// power cut doesn't ask.
	Busy func() string

	// Tests change these, so that they don't have to wait.
	alive  func(ctx context.Context, addr string) bool
	offFor time.Duration // the longest a server may take to go down
	offGap time.Duration

	mu     sync.Mutex
	active *Run
	cancel context.CancelCauseFunc
	watch  watch
	cut    []string // runs that ended with the last controller, to report

	quietMu sync.Mutex
	quiet   map[string]*hush // by system
}

// Target is one machine that can be shut down.
type Target struct {
	ID       string        `json:"id"` // the system's ID, plus /node when it has several
	System   string        `json:"system"`
	Node     string        `json:"node,omitempty"`
	Name     string        `json:"name"`
	KindName string        `json:"kindName"`
	State    string        `json:"state"`
	Array    *plugin.Array `json:"array,omitempty"`
	Control  bool          `json:"control"`
	// Included means "Shut down everything" and power cuts include it.
	Included bool   `json:"included"`
	Host     bool   `json:"host"`    // the controller runs here
	Carrier  bool   `json:"carrier"` // the controller's server runs inside this one
	Access   Access `json:"access"`

	kind     string
	position *int64
	ip       string
	hostKey  string
}

// Access is the SSH key that can only shut a server down.
type Access struct {
	Suggested   string `json:"suggested"`
	Address     string `json:"address,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Command     string `json:"command,omitempty"` // what to run on the server
	Ready       bool   `json:"ready"`
	CheckedAt   int64  `json:"checkedAt,omitempty"`
	Error       string `json:"error,omitempty"`
}

// Settings are the owner's choices.
type Settings struct {
	// Host is the target that runs the controller, Elsewhere, or "" to detect it.
	Host string `json:"host"`
	// Leave overrides which guests keep running until their server stops them.
	Leave map[string]bool `json:"leave"`
	Auto  AutoSettings    `json:"auto"`
}

type AutoSettings struct {
	On      bool   `json:"on"`
	System  string `json:"system"` // the one that reports the UPS
	UPS     string `json:"ups"`
	Charge  int    `json:"charge"`  // start at or below this percentage
	Minutes int    `json:"minutes"` // or with this much runtime left, 0 to ignore
	// After is the longest time on battery in minutes, 0 to ignore. Unraid makes
	// up a charge and a runtime when its UPS doesn't report them, so those alone
	// aren't enough.
	After int  `json:"after"`
	Host  bool `json:"host"` // shut the controller's own server down too
	// Carriers hold the controller's own server as a virtual machine. They are
	// stored because a server that can't be read can't tell.
	Carriers []string `json:"carriers,omitempty"`
}

const (
	Elsewhere  = "elsewhere"
	settingKey = "shutdown"
)

func bad(f string, a ...any) error { return systems.InputError{Err: fmt.Errorf(f, a...)} }

// New loads what is stored. It starts watching the UPS only through Watch.
func New(ctx context.Context, d *sql.DB, v *vault.Vault, sys *systems.Manager, al *audit.Log, sh Shell) (*Manager, error) {
	m := &Manager{db: d, vault: v, sys: sys, audit: al, shell: sh, root: ctx, alive: alive, offFor: 15 * time.Minute, offGap: 5 * time.Second}
	return m, errors.Join(m.loadQuiet(), m.recover())
}

func (m *Manager) Settings() (Settings, error) {
	s := Settings{Leave: map[string]bool{}, Auto: AutoSettings{Charge: 50, After: 10}}
	var raw []byte
	err := m.db.QueryRow(`SELECT value FROM settings WHERE key=?`, settingKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(raw, &s)
	if s.Leave == nil {
		s.Leave = map[string]bool{}
	}
	return s, err
}

func (m *Manager) store(s Settings) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = m.db.Exec(`INSERT INTO settings (key,value) VALUES (?,?) ON CONFLICT DO UPDATE SET value=excluded.value`, settingKey, raw)
	return err
}

// view is one consistent look at the systems and the settings.
type view struct {
	set     Settings
	systems []systems.System
	targets []Target // in shutdown order
	known   bool     // whether it is known where the controller runs
}

func (v *view) system(id string) *systems.System {
	for i := range v.systems {
		if v.systems[i].ID == id {
			return &v.systems[i]
		}
	}
	return nil
}

func (v *view) target(id string) *Target {
	for i := range v.targets {
		if v.targets[i].ID == id {
			return &v.targets[i]
		}
	}
	return nil
}

func (v *view) host() *Target {
	for i := range v.targets {
		if v.targets[i].Host {
			return &v.targets[i]
		}
	}
	return nil
}

// rank is the usual order. Proxmox goes before a server with shares, because
// its virtual machines may be using them.
func rank(kind string) int {
	switch kind {
	case plugin.Proxmox.ID:
		return 0
	case plugin.Unraid.ID:
		return 2
	case plugin.Procyon.ID:
		return 3
	}
	return 1
}

func (m *Manager) look() (*view, error) {
	v := &view{}
	var err error
	if v.set, err = m.Settings(); err != nil {
		return nil, err
	}
	if v.systems, err = m.sys.List(); err != nil {
		return nil, err
	}
	stored, err := m.stored()
	if err != nil {
		return nil, err
	}
	for _, s := range v.systems {
		if !systems.IsServer(s.Kind) {
			continue
		}
		nodes := []string{}
		online := map[string]bool{}
		if d := s.Status.Data; d == nil {
			// Not seen since the controller started, so go by what was set up.
			for n := range stored[s.ID] {
				nodes = append(nodes, n)
			}
			if len(nodes) > 1 {
				nodes = slices.DeleteFunc(nodes, func(n string) bool { return n == "" })
			}
		} else if len(d.Nodes) > 1 {
			for _, n := range d.Nodes {
				nodes = append(nodes, n.Name)
				online[n.Name] = n.Online
			}
		}
		if len(nodes) == 0 {
			nodes = []string{""}
		}
		slices.Sort(nodes)
		for _, n := range nodes {
			t := Target{ID: s.ID, System: s.ID, Node: n, Name: s.Name, KindName: s.KindName, State: s.Status.State, Control: s.Control, Included: true, kind: s.Kind}
			if x, ok := stored[s.ID][n]; ok {
				t.Access, t.Included, t.position, t.ip, t.hostKey = x.Access, x.Included, x.position, x.ip, x.hostKey
			}
			if s.Status.Data != nil {
				t.Array = s.Status.Data.Array
			}
			if n != "" {
				t.ID, t.Name = s.ID+"/"+n, n+" ("+s.Name+")"
				if on, ok := online[n]; ok && !on {
					t.State = "down"
				}
			} else if u, err := url.Parse(s.URL); err == nil {
				t.Access.Suggested = u.Hostname()
			}
			v.targets = append(v.targets, t)
		}
	}
	v.locate()
	slices.SortStableFunc(v.targets, func(a, b Target) int {
		switch {
		case a.Host != b.Host:
			return later(a.Host, b.Host)
		case a.position != nil && b.position != nil:
			return int(*a.position - *b.position)
		case (a.position == nil) != (b.position == nil):
			return later(a.position == nil, b.position == nil)
		}
		return rank(a.kind) - rank(b.kind)
	})
	return v, nil
}

// stored reads what was set up for each server, by system and node.
func (m *Manager) stored() (map[string]map[string]Target, error) {
	rows, err := m.db.Query(`SELECT system_id,node,position,included,address,ip,host_key,fingerprint,public_key,ready,checked_at,error FROM shutdown_targets`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]Target{}
	for rows.Next() {
		var t Target
		var pub string
		a := &t.Access
		if err := rows.Scan(&t.System, &t.Node, &t.position, &t.Included, &a.Address, &t.ip, &t.hostKey, &a.Fingerprint, &pub, &a.Ready, &a.CheckedAt, &a.Error); err != nil {
			return nil, err
		}
		if pub != "" {
			a.Command = command(pub)
		}
		if out[t.System] == nil {
			out[t.System] = map[string]Target{}
		}
		out[t.System][t.Node] = t
	}
	return out, rows.Err()
}

// later sorts the one with the flag last.
func later(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// locate marks the server that runs the controller, and one that carries that
// server as a virtual machine.
func (v *view) locate() {
	host := v.target(v.set.Host)
	v.known = host != nil || v.set.Host == Elsewhere
	if !v.known {
		found := 0
		for i := range v.targets {
			t := &v.targets[i]
			for _, g := range v.guests(t) {
				if strings.EqualFold(g.Name, plugin.Self) && g.State != "stopped" {
					host = t
					found++
					break
				}
			}
		}
		if v.known = found == 1; !v.known {
			host = nil
		}
	}
	if host == nil {
		return
	}
	host.Host = true
	for i := range v.targets {
		if t := &v.targets[i]; !t.Host && slices.ContainsFunc(v.guests(t), v.carries) {
			t.Carrier = true
		}
	}
}

// carries reports whether a guest is the controller's own server, going by its name.
func (v *view) carries(g plugin.Guest) bool {
	h := v.host()
	if h == nil || g.State == "stopped" || g.Kind != "vm" && g.Kind != "lxc" {
		return false
	}
	names := []string{h.Name, h.Node}
	if h.Node == "" {
		if s := v.system(h.System); s != nil && s.Status.Data != nil {
			for _, n := range s.Status.Data.Nodes {
				names = append(names, n.Name)
			}
		}
	}
	return slices.ContainsFunc(names, func(n string) bool { return n != "" && strings.EqualFold(n, g.Name) })
}

// guests lists what runs on a target.
func (v *view) guests(t *Target) []plugin.Guest {
	s := v.system(t.System)
	if s == nil || s.Status.Data == nil {
		return nil
	}
	if t.Node == "" {
		return s.Status.Data.Guests
	}
	var out []plugin.Guest
	for _, g := range s.Status.Data.Guests {
		if g.Node == t.Node {
			out = append(out, g)
		}
	}
	return out
}

// guestKey names a guest in the settings. IDs change when a container is made again.
func guestKey(system string, g plugin.Guest) string { return system + "|" + g.Kind + "|" + g.Name }

// network matches guests that other machines may need to reach each other.
var network = []string{"opnsense", "pfsense", "openwrt", "adguard", "pihole", "pi-hole", "unbound", "dnsmasq", "technitium", "nginx-proxy", "nginxproxy",
	"npm", "traefik", "caddy", "swag", "omada", "unifi", "tailscale", "wireguard", "wg-easy", "zerotier", "cloudflared"}

var database = []string{"postgres", "mariadb", "mysql", "mongo", "redis", "valkey", "influx", "timescale", "mssql", "couchdb", "clickhouse", "elasticsearch", "opensearch"}

func matches(name string, list []string) bool {
	name = strings.ToLower(name)
	return slices.ContainsFunc(list, func(s string) bool { return strings.Contains(name, s) })
}

func (v *view) leave(system string, g plugin.Guest) bool {
	if x, ok := v.set.Leave[guestKey(system, g)]; ok {
		return x
	}
	return matches(g.Name, network)
}

// State is everything the page shows.
type State struct {
	Targets  []Target      `json:"targets"`
	Known    bool          `json:"known"`
	Settings Settings      `json:"settings"`
	Guests   []LeaveChoice `json:"guests"`
	UPS      []UPS         `json:"ups"`
	Watch    string        `json:"watch"` // what the UPS watch says now
	Gaps     []string      `json:"gaps"`  // covered by a power cut, but without a working key
	Active   *Run          `json:"active,omitempty"`
	Runs     []Run         `json:"runs"`
}

// LeaveChoice is a guest and whether it is left for its server to stop.
type LeaveChoice struct {
	Key    string `json:"key"`
	System string `json:"system"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Leave  bool   `json:"leave"`
}

type UPS struct {
	System     string     `json:"system"`
	SystemName string     `json:"systemName"`
	Fresh      bool       `json:"fresh"`
	Reading    plugin.UPS `json:"reading"`
}

func (m *Manager) State() (State, error) {
	v, err := m.look()
	if err != nil {
		return State{}, err
	}
	out := State{Targets: v.targets, Known: v.known, Settings: v.set, Guests: []LeaveChoice{}, UPS: []UPS{}}
	if out.Targets == nil {
		out.Targets = []Target{}
	}
	for _, s := range v.systems {
		if s.Status.Data == nil {
			continue
		}
		for _, u := range s.Status.Data.UPS {
			out.UPS = append(out.UPS, UPS{s.ID, s.Name, fresh(s, time.Now()), u})
		}
		if !systems.IsServer(s.Kind) {
			continue
		}
		for _, g := range s.Status.Data.Guests {
			if !strings.EqualFold(g.Name, plugin.Self) {
				out.Guests = append(out.Guests, LeaveChoice{guestKey(s.ID, g), s.Name, g.Name, g.Kind, v.leave(s.ID, g)})
			}
		}
	}
	out.Gaps = []string{}
	if v.set.Auto.On {
		for _, t := range v.covered(v.set.Auto) {
			if !t.Access.Ready || t.Access.Error != "" {
				out.Gaps = append(out.Gaps, t.Name)
			}
		}
	}
	m.mu.Lock()
	out.Watch = m.watch.text
	if m.active != nil {
		r := m.active.clone()
		out.Active = &r
	}
	m.mu.Unlock()
	// After the look at the active run, so that one that ends now isn't missed.
	out.Runs, err = m.runs(10)
	return out, err
}

// Change is what the owner sets on the page, apart from the power cut settings.
type Change struct {
	Host     string          `json:"host"`
	Leave    map[string]bool `json:"leave"`
	Order    []string        `json:"order"`
	Included map[string]bool `json:"included"`
}

func (m *Manager) Save(c Change) error {
	v, err := m.look()
	if err != nil {
		return err
	}
	if c.Host != "" && c.Host != Elsewhere && v.target(c.Host) == nil {
		return bad("choose one of the listed servers")
	}
	if len(c.Leave) > 5000 {
		return bad("too many choices")
	}
	set := v.set
	set.Host, set.Leave = c.Host, map[string]bool{}
	if set.Auto.On && set.Host == "" {
		set.Host = v.set.Host // a power cut needs it, even when nothing can be read
	}
	for _, s := range v.systems {
		if s.Status.Data == nil {
			// It can't be seen now, so keep what was chosen for it.
			for k, x := range v.set.Leave {
				if strings.HasPrefix(k, s.ID+"|") {
					set.Leave[k] = x
				}
			}
			continue
		}
		for _, g := range s.Status.Data.Guests {
			// Only store a choice that differs from the usual one.
			if x, ok := c.Leave[guestKey(s.ID, g)]; ok && x != matches(g.Name, network) {
				set.Leave[guestKey(s.ID, g)] = x
			}
		}
	}
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range v.targets {
		in, ok := c.Included[t.ID]
		if !ok {
			in = t.Included
		}
		var pos any
		if i := slices.Index(c.Order, t.ID); i >= 0 {
			pos = i
		}
		if _, err := tx.Exec(`INSERT INTO shutdown_targets (system_id,node,position,included) VALUES (?,?,?,?)
			ON CONFLICT DO UPDATE SET position=excluded.position, included=excluded.included`, t.System, t.Node, pos, in); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(set)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO settings (key,value) VALUES (?,?) ON CONFLICT DO UPDATE SET value=excluded.value`, settingKey, raw); err != nil {
		return err
	}
	return tx.Commit()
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
