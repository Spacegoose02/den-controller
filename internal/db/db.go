// Package db opens the controller's SQLite file and keeps its schema current.
package db

import (
	"database/sql"
	"fmt"
	"os"

	_ "modernc.org/sqlite"
)

// migrations run in order, once each. Never edit one that has shipped; add another.
var migrations = []string{
	`CREATE TABLE users (
		id INTEGER PRIMARY KEY,
		handle BLOB NOT NULL UNIQUE,
		name TEXT NOT NULL UNIQUE,
		password TEXT NOT NULL,
		totp BLOB,
		totp_step INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL
	);
	CREATE TABLE passkeys (
		id INTEGER PRIMARY KEY,
		user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		name TEXT NOT NULL,
		credential_id BLOB NOT NULL UNIQUE,
		credential TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		used_at INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE recovery_codes (
		user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		hash BLOB NOT NULL,
		PRIMARY KEY (user_id, hash)
	);
	CREATE TABLE sessions (
		id INTEGER PRIMARY KEY,
		hash BLOB NOT NULL UNIQUE,
		user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		agent TEXT NOT NULL,
		ip TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		seen_at INTEGER NOT NULL,
		confirmed_at INTEGER NOT NULL
	);
	CREATE TABLE systems (
		id TEXT PRIMARY KEY,
		kind TEXT NOT NULL,
		name TEXT NOT NULL UNIQUE,
		url TEXT NOT NULL,
		pin TEXT NOT NULL DEFAULT '',
		verified INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL
	);
	CREATE TABLE credentials (
		system_id TEXT NOT NULL REFERENCES systems(id) ON DELETE CASCADE,
		grp TEXT NOT NULL CHECK (grp IN ('always','locked')),
		name TEXT NOT NULL,
		sealed BLOB NOT NULL,
		updated_at INTEGER NOT NULL,
		PRIMARY KEY (system_id, grp, name)
	);
	CREATE TABLE settings (key TEXT PRIMARY KEY, value BLOB NOT NULL);
	CREATE TABLE audit (
		id INTEGER PRIMARY KEY,
		at INTEGER NOT NULL,
		actor TEXT NOT NULL,
		ip TEXT NOT NULL,
		action TEXT NOT NULL,
		target TEXT NOT NULL,
		result TEXT NOT NULL,
		detail TEXT NOT NULL,
		hash BLOB NOT NULL
	);`,
}

// Open opens (and creates or upgrades) the database at path.
func Open(path string) (*sql.DB, error) {
	// Create it ourselves so the file is never readable by other accounts.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	d, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=temp_store(memory)")
	if err != nil {
		return nil, err
	}
	d.SetMaxOpenConns(1)
	var v int
	if err := d.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		d.Close()
		return nil, err
	}
	if v > len(migrations) {
		d.Close()
		return nil, fmt.Errorf("the database is from a newer version (schema %d, this build knows %d)", v, len(migrations))
	}
	for ; v < len(migrations); v++ {
		tx, err := d.Begin()
		if err != nil {
			d.Close()
			return nil, err
		}
		_, err = tx.Exec(migrations[v])
		if err == nil {
			_, err = tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", v+1))
		}
		if err == nil {
			err = tx.Commit()
		}
		if err != nil {
			tx.Rollback()
			d.Close()
			return nil, fmt.Errorf("migration %d: %w", v+1, err)
		}
	}
	for _, f := range features {
		if err := f.migrate(d); err != nil {
			d.Close()
			return nil, err
		}
	}
	return d, nil
}

type feature struct {
	name  string
	steps []string
}

var features []feature

// Add gives a feature its own tables. Call it from init in the feature's
// package. The steps run in order, once each, apart from every other
// feature's. Never edit one that has shipped; add another.
func Add(name string, steps ...string) {
	for _, f := range features {
		if f.name == name {
			panic("db: two features are called " + name)
		}
	}
	features = append(features, feature{name, steps})
}

func (f feature) migrate(d *sql.DB) error {
	key := "schema." + f.name
	var v int
	if err := d.QueryRow(`SELECT COALESCE((SELECT CAST(value AS INTEGER) FROM settings WHERE key=?), 0)`, key).Scan(&v); err != nil {
		return err
	}
	if v > len(f.steps) {
		return fmt.Errorf("the database is from a newer version (%s schema %d, this build knows %d)", f.name, v, len(f.steps))
	}
	for ; v < len(f.steps); v++ {
		tx, err := d.Begin()
		if err != nil {
			return err
		}
		_, err = tx.Exec(f.steps[v])
		if err == nil {
			_, err = tx.Exec(`INSERT INTO settings (key, value) VALUES (?,?) ON CONFLICT DO UPDATE SET value=excluded.value`, key, fmt.Sprint(v+1))
		}
		if err == nil {
			err = tx.Commit()
		}
		if err != nil {
			tx.Rollback()
			return fmt.Errorf("%s migration %d: %w", f.name, v+1, err)
		}
	}
	return nil
}
