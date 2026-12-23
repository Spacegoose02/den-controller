// Package systems keeps the list of connected systems and their latest state.
package systems

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"crypto/rand"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

const every = 30 * time.Second

func kind(id string) (plugin.Kind, bool) {
	for _, k := range plugin.Kinds() {
		if k.ID == id {
			return k, true
		}
	}
	return plugin.Kind{}, false
}

// IsServer reports whether a shutdown can include this kind of system.
func IsServer(id string) bool {
	k, _ := kind(id)
	return k.Server
}

type System struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	KindName string `json:"kindName"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Pinned   bool   `json:"pinned"`
	// Verified is false when the system wouldn't say whether the credential is read-only.
	Verified bool `json:"verified"`
	// Control is true when a control credential is stored in the vault.
	Control bool   `json:"control"`
	Status  Status `json:"status"`
	Jobs    []Job  `json:"jobs,omitempty"`
	// Updates is how many updates were found, or -1 while that is unknown.
	Updates int `json:"updates"`
	// Logs is null, or the kinds of guest that have logs besides the system itself.
	Logs []string `json:"logs"`
	pin  string
}

// Status is the result of the latest check.
type Status struct {
	State     string           `json:"state"` // checking, ok, warn, bad, down, auth or cert
	Message   string           `json:"message,omitempty"`
	CheckedAt int64            `json:"checkedAt,omitempty"`
	GoodAt    int64            `json:"goodAt,omitempty"` // when Data was read
	Data      *plugin.Snapshot `json:"data,omitempty"`
}

type Input struct {
	Kind    string            `json:"kind"`
	Name    string            `json:"name"`
	URL     string            `json:"url"`
	Pin     string            `json:"pin"`
	Secrets map[string]string `json:"secrets"`
	// AllowHTTP accepts sending the credential unencrypted on the home network.
	AllowHTTP bool `json:"allowHttp"`
	// AcceptUnverified accepts a credential whose rights couldn't be checked.
	AcceptUnverified bool `json:"acceptUnverified"`
}

var (
	ErrNotFound = errors.New("system not found")
	ErrHTTP     = errors.New("this address isn't encrypted")
)

// InputError is a problem the owner can fix in the form.
type InputError struct{ Err error }

func (e InputError) Error() string { return e.Err.Error() }
func (e InputError) Unwrap() error { return e.Err }

type Manager struct {
	db    *sql.DB
	vault *vault.Vault
	mu    sync.RWMutex
	live  map[string]*running
	jobs  map[string]map[string]*Job // by system, then guest
	turns map[string]chan struct{}   // by system, held by the update that is running
	wait  sync.WaitGroup
	root  context.Context
}

type running struct {
	cancel context.CancelFunc
	poke   chan struct{}
	status Status
	// How many checks have begun and ended.
	begun, ended int
	updates      Updates
	pokeUpdates  chan struct{}
}

func New(ctx context.Context, db *sql.DB, v *vault.Vault) (*Manager, error) {
	m := &Manager{db: db, vault: v, live: map[string]*running{}, jobs: map[string]map[string]*Job{}, turns: map[string]chan struct{}{}, root: ctx}
	list, err := m.load("")
	if err != nil {
		return nil, err
	}
	for _, s := range list {
		m.start(s)
	}
	return m, nil
}

func (m *Manager) load(id string) ([]System, error) {
	rows, err := m.db.Query(`SELECT id,kind,name,url,pin,verified,EXISTS(SELECT 1 FROM credentials WHERE system_id=systems.id AND grp='locked') FROM systems WHERE ?='' OR id=? ORDER BY name COLLATE NOCASE`, id, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []System{}
	for rows.Next() {
		var s System
		if err := rows.Scan(&s.ID, &s.Kind, &s.Name, &s.URL, &s.pin, &s.Verified, &s.Control); err != nil {
			return nil, err
		}
		s.Pinned = s.pin != ""
		k, _ := kind(s.Kind)
		s.KindName = k.Name
		if k.Logs != nil {
			s.Logs = k.Logs.Guests
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// List returns every system with its latest status.
func (m *Manager) List() ([]System, error) {
	list, err := m.load("")
	if err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for i := range list {
		if r := m.live[list[i].ID]; r != nil {
			list[i].Status = r.status
		}
		list[i].Jobs = m.jobsOf(list[i].ID)
		list[i].Updates = m.count(list[i].ID)
	}
	return list, nil
}

func (m *Manager) Get(id string) (System, error) {
	list, err := m.load(id)
	if err != nil {
		return System{}, err
	}
	if id == "" || len(list) == 0 {
		return System{}, ErrNotFound
	}
	s := list[0]
	m.mu.RLock()
	defer m.mu.RUnlock()
	if r := m.live[id]; r != nil {
		s.Status = r.status
	}
	s.Jobs = m.jobsOf(id)
	s.Updates = m.count(id)
	return s, nil
}

// Open returns a system, its kind and a client that holds its credential, for
// features that talk to a system themselves. Use vault.Always to look and
// vault.Locked to change something; the second fails while the vault is
// locked. The secrets are read now, so a vault that locks later doesn't stop
// work that has begun. Close idle connections on the client when done.
func (m *Manager) Open(id string, g vault.Group) (System, plugin.Kind, *plugin.Client, error) {
	s, err := m.Get(id)
	if err != nil {
		return s, plugin.Kind{}, nil, err
	}
	k, _ := kind(s.Kind)
	fields := k.Fields
	if g == vault.Locked {
		if k.Control == nil || !s.Control {
			return s, k, nil, InputError{errors.New("turn on controls for this system first")}
		}
		if err := m.vault.Ready(); err != nil {
			return s, k, nil, err
		}
		fields = k.Control.Fields
	}
	secrets := map[string]string{}
	for _, f := range fields {
		if secrets[f.Name], err = m.vault.Get(id, g, f.Name); err != nil {
			return s, k, nil, err
		}
	}
	return s, k, client(s.URL, s.pin, secrets), nil
}

// CleanURL accepts only a scheme, a host and a port.
func CleanURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("enter an address such as https://192.168.1.10")
	}
	if u.User != nil {
		return "", errors.New("leave the login out of the address")
	}
	if strings.Trim(u.Path, "/") != "" || u.RawQuery != "" {
		return "", errors.New("enter only the start of the address, without a page after it")
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

// clean keeps only the fields that belong here and checks that each is filled in.
func clean(fields []plugin.Field, in map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for _, f := range fields {
		v := strings.TrimSpace(in[f.Name])
		if v == "" || len(v) > 4096 || strings.ContainsAny(v, "\r\n") {
			return nil, InputError{fmt.Errorf("fill in: %s", strings.ToLower(f.Label))}
		}
		out[f.Name] = v
	}
	return out, nil
}

func client(url, pin string, secrets map[string]string) *plugin.Client {
	return &plugin.Client{Base: url, HTTP: plugin.NewHTTP(pin), Secret: func(n string) (string, error) { return secrets[n], nil }}
}

// check validates in and proves that it connects with a read-only credential.
func (m *Manager) check(ctx context.Context, in *Input) (k plugin.Kind, verified bool, err error) {
	k, ok := kind(in.Kind)
	if !ok {
		return k, false, InputError{errors.New("choose a type of system")}
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 64 {
		return k, false, InputError{errors.New("give the system a name of up to 64 characters")}
	}
	if in.URL, err = CleanURL(in.URL); err != nil {
		return k, false, InputError{err}
	}
	if strings.HasPrefix(in.URL, "http://") {
		in.Pin = ""
		if !in.AllowHTTP && k.HasSecret() {
			return k, false, InputError{ErrHTTP}
		}
	}
	if in.Pin != "" {
		if b, err := hex.DecodeString(in.Pin); err != nil || len(b) != 32 {
			return k, false, InputError{errors.New("the certificate fingerprint is damaged")}
		}
	}
	if in.Secrets, err = clean(k.Fields, in.Secrets); err != nil {
		return k, false, err
	}
	c := client(in.URL, in.Pin, in.Secrets)
	defer c.HTTP.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	switch err := k.ReadOnly(ctx, c); {
	case err == nil:
		verified = true
	case errors.Is(err, plugin.ErrUnverified) && in.AcceptUnverified:
	case errors.Is(err, plugin.ErrTooPowerful) && forControls(ctx, k, c):
		return k, false, InputError{errControls}
	default:
		return k, false, InputError{err}
	}
	if _, err := k.Fetch(ctx, c); err != nil {
		return k, false, InputError{err}
	}
	return k, verified, nil
}

var errControls = errors.New("this is the right credential for Controls, but this page needs the read-only one")

// forControls reports whether a credential that isn't read-only would have
// been accepted under Controls, so that a mix-up isn't called a bad credential.
func forControls(ctx context.Context, k plugin.Kind, c *plugin.Client) bool {
	same := func(a, b plugin.Field) bool { return a.Name == b.Name }
	return k.Control != nil && k.Control.Check != nil && slices.EqualFunc(k.Fields, k.Control.Fields, same) && k.Control.Check(ctx, c) == nil
}

// Save adds a system, or replaces the one with this id. Its credential is
// tried first and stored only if it is read-only.
func (m *Manager) Save(ctx context.Context, id string, in Input) (System, error) {
	if in.Secrets == nil {
		in.Secrets = map[string]string{}
	}
	moved := false
	if id != "" {
		old, err := m.Get(id)
		if err != nil {
			return System{}, err
		}
		in.Kind = old.Kind
		k, _ := kind(old.Kind)
		address, err := CleanURL(in.URL)
		if err != nil {
			return System{}, InputError{err}
		}
		moved = address != old.URL
		for _, f := range k.Fields {
			if strings.TrimSpace(in.Secrets[f.Name]) != "" {
				continue
			}
			// A stored secret only ever goes to the address it was entered for.
			if moved {
				return System{}, InputError{errors.New("the address changed, so enter the credential again")}
			}
			if in.Secrets[f.Name], err = m.vault.Get(id, vault.Always, f.Name); err != nil {
				return System{}, err
			}
		}
	}
	k, verified, err := m.check(ctx, &in)
	if err != nil {
		return System{}, err
	}
	tx, err := m.db.Begin()
	if err != nil {
		return System{}, err
	}
	defer tx.Rollback()
	if id == "" {
		b := make([]byte, 8)
		rand.Read(b)
		id = hex.EncodeToString(b)
		_, err = tx.Exec(`INSERT INTO systems (id,kind,name,url,pin,verified,created_at) VALUES (?,?,?,?,?,?,?)`,
			id, k.ID, in.Name, in.URL, in.Pin, verified, time.Now().Unix())
	} else {
		_, err = tx.Exec(`UPDATE systems SET name=?,url=?,pin=?,verified=? WHERE id=?`, in.Name, in.URL, in.Pin, verified, id)
		if err == nil && moved {
			_, err = tx.Exec(`DELETE FROM credentials WHERE system_id=? AND grp='locked'`, id)
		}
	}
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return System{}, InputError{errors.New("another system already has that name")}
		}
		return System{}, err
	}
	for _, f := range k.Fields {
		if err := m.vault.Put(tx, id, vault.Always, f.Name, in.Secrets[f.Name]); err != nil {
			return System{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return System{}, err
	}
	list, err := m.load(id)
	if err != nil || len(list) == 0 {
		return System{}, errors.Join(err, ErrNotFound)
	}
	m.start(list[0])
	return m.Get(id)
}

func (m *Manager) Remove(id string) error {
	res, err := m.db.Exec(`DELETE FROM systems WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.live[id]; r != nil {
		r.cancel()
		delete(m.live, id)
	}
	delete(m.jobs, id)
	delete(m.turns, id)
	return nil
}

// Refresh checks a system now instead of at its next turn.
func (m *Manager) Refresh(id string) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r := m.live[id]
	if r == nil {
		return ErrNotFound
	}
	select {
	case r.poke <- struct{}{}:
	default:
	}
	return nil
}

func (m *Manager) start(s System) {
	ctx, cancel := context.WithCancel(m.root)
	r := &running{cancel: cancel, poke: make(chan struct{}, 1), status: Status{State: "checking"},
		pokeUpdates: make(chan struct{}, 1), updates: Updates{Busy: true}}
	m.mu.Lock()
	if old := m.live[s.ID]; old != nil {
		old.cancel()
	}
	m.live[s.ID] = r
	m.mu.Unlock()
	go m.poll(ctx, s, r)
	go m.watchUpdates(ctx, s, r)
}

func (m *Manager) poll(ctx context.Context, s System, r *running) {
	k, ok := kind(s.Kind)
	if !ok {
		return
	}
	c := &plugin.Client{Base: s.URL, HTTP: plugin.NewHTTP(s.pin), Secret: func(n string) (string, error) { return m.vault.Get(s.ID, vault.Always, n) }}
	defer c.HTTP.CloseIdleConnections()
	t := time.NewTicker(every)
	defer t.Stop()
	fails := 0
	var disks slow
	for {
		m.mu.Lock()
		r.begun++
		m.mu.Unlock()
		tctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		data, err := k.Fetch(tctx, c)
		cancel()
		if err == nil && k.Disks != nil {
			disks.add(ctx, k, c, data)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			fails++
		} else {
			fails = 0
		}
		m.mu.Lock()
		r.status = next(r.status, data, err, fails, time.Now().Unix())
		r.ended = r.begun
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-r.poke:
		}
	}
}

const (
	disksEvery = 6 * time.Hour // reading can wake sleeping disks
	disksRetry = 30 * time.Minute
)

// slow keeps what Kind.Disks last read, to add to every new snapshot.
type slow struct {
	next time.Time
	data plugin.Snapshot
	err  error
}

func (d *slow) add(ctx context.Context, k plugin.Kind, c *plugin.Client, to *plugin.Snapshot) {
	if !time.Now().Before(d.next) {
		tctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		var got *plugin.Snapshot
		if got, d.err = k.Disks(tctx, c, to); d.err == nil {
			d.data, d.next = *got, time.Now().Add(disksEvery)
		} else {
			d.next = time.Now().Add(disksRetry)
		}
	}
	to.Stores = append(to.Stores, d.data.Stores...)
	to.Issues = append(to.Issues, d.data.Issues...)
	to.Notes = append(to.Notes, d.data.Notes...)
	if d.err != nil {
		to.Notes = append(to.Notes, "Couldn't read disk health: "+d.err.Error()+".")
	}
}

// next works out the new status. One missed check keeps the old state, so a
// brief network hiccup doesn't look like an outage.
func next(old Status, data *plugin.Snapshot, err error, fails int, now int64) Status {
	s := Status{State: "ok", CheckedAt: now, GoodAt: now, Data: data}
	if err == nil {
		for _, i := range data.Issues {
			if i.Level == "bad" {
				s.State = "bad"
			} else if s.State == "ok" {
				s.State = "warn"
			}
		}
		return s
	}
	s.Data, s.GoodAt, s.Message = old.Data, old.GoodAt, err.Error()
	var pin *plugin.PinError
	switch {
	case errors.As(err, &pin):
		s.State = "cert"
	case errors.Is(err, plugin.ErrAuth):
		s.State = "auth"
	case fails < 2 && old.Data != nil && old.State != "down":
		s.State = old.State
	default:
		s.State = "down"
	}
	return s
}
