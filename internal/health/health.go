// Package health keeps the history of every system's readings, and turns
// problems into alerts that reach the owner's phone.
package health

import (
	"context"
	"database/sql"
	"log"
	"sync"
	"time"

	"github.com/Spacegoose02/den-controller/internal/db"
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

func init() {
	db.Add("health",
		`CREATE TABLE health_series (
			id INTEGER PRIMARY KEY,
			system_id TEXT NOT NULL REFERENCES systems(id) ON DELETE CASCADE,
			metric TEXT NOT NULL,
			node TEXT NOT NULL,
			name TEXT NOT NULL,
			UNIQUE (system_id, metric, node, name)
		);
		CREATE TABLE health_samples (
			series_id INTEGER NOT NULL REFERENCES health_series(id) ON DELETE CASCADE,
			res INTEGER NOT NULL, -- seconds each sample covers
			at INTEGER NOT NULL,
			avg REAL NOT NULL,
			low REAL NOT NULL,
			high REAL NOT NULL,
			PRIMARY KEY (series_id, res, at)
		) WITHOUT ROWID;
		CREATE TABLE health_alerts (
			id INTEGER PRIMARY KEY,
			system_id TEXT NOT NULL,
			system TEXT NOT NULL,
			key TEXT NOT NULL,
			about TEXT NOT NULL,
			level TEXT NOT NULL,
			text TEXT NOT NULL,
			started_at INTEGER NOT NULL,
			ended_at INTEGER NOT NULL DEFAULT 0, -- 0 while it lasts
			snoozed_until INTEGER NOT NULL DEFAULT 0,
			told_level TEXT NOT NULL DEFAULT '', -- the level the phone knows about
			told_at INTEGER NOT NULL DEFAULT 0,
			told_end INTEGER NOT NULL DEFAULT 0,
			silent INTEGER NOT NULL DEFAULT 0 -- the owner doesn't want this one on the phone
		);
		CREATE UNIQUE INDEX health_alerts_open ON health_alerts (system_id, key) WHERE ended_at=0;
		CREATE TABLE health_devices (
			id INTEGER PRIMARY KEY,
			user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			endpoint TEXT NOT NULL UNIQUE,
			p256dh BLOB NOT NULL,
			auth BLOB NOT NULL,
			created_at INTEGER NOT NULL,
			sent_at INTEGER NOT NULL DEFAULT 0,
			error TEXT NOT NULL DEFAULT ''
		);`)
}

// Lister gives the current state of every system.
type Lister interface {
	List() ([]systems.System, error)
}

// Monitor watches the systems. Make one with New, then call Start.
type Monitor struct {
	db     *sql.DB
	vault  *vault.Vault
	list   Lister
	origin string // the address set with DEN_URL, or ""
	now    func() time.Time

	mu      sync.Mutex // guards the fields below
	seen    map[string]int64
	pending map[string]*sighting
	buckets map[seriesKey]*bucket
	slot    int64 // start of the samples being collected
	retryAt time.Time
	last    sent

	sending sync.Mutex // held while messages go out
	wait    time.Duration
	push    func(context.Context, device, []byte) error
	post    func(context.Context, ntfy, string, message) error
}

func New(d *sql.DB, v *vault.Vault, l Lister, origin string) *Monitor {
	m := &Monitor{db: d, vault: v, list: l, origin: origin, now: time.Now,
		seen: map[string]int64{}, pending: map[string]*sighting{}, buckets: map[seriesKey]*bucket{}}
	m.push, m.post = m.pushTo, postNtfy
	return m
}

const every = 5 * time.Second

// Start watches until ctx ends.
func (m *Monitor) Start(ctx context.Context) {
	go m.loop(ctx, every, m.look)
	go m.loop(ctx, every, m.deliver)
}

func (m *Monitor) loop(ctx context.Context, every time.Duration, f func(context.Context) error) {
	t := time.NewTicker(every)
	defer t.Stop()
	last := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		err := f(ctx)
		if ctx.Err() != nil {
			return
		}
		// The same error every few seconds would bury everything else in the log.
		if err == nil {
			last = ""
		} else if err.Error() != last {
			last = err.Error()
			log.Printf("health: %v", err)
		}
	}
}

// look takes in every check that finished since the last look.
func (m *Monitor) look(context.Context) error {
	list, err := m.list.List()
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var fresh []systems.System
	for _, s := range list {
		if at := s.Status.CheckedAt; at > 0 && at != m.seen[s.ID] {
			m.seen[s.ID] = at
			fresh = append(fresh, s)
		}
	}
	if err := m.record(fresh); err != nil {
		return err
	}
	return m.judge(list, fresh)
}

// good reports whether the latest check of a system worked, so that its data is current.
func good(s systems.System) bool {
	return s.Status.Data != nil && s.Status.GoodAt == s.Status.CheckedAt
}

// away reports whether a system can't be read. One missed check doesn't count.
func away(s systems.System) bool {
	return s.Status.State == "down" || s.Status.State == "auth" || s.Status.State == "cert"
}
