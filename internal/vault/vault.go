// Package vault encrypts the credentials the controller holds.
//
// There are two groups. "always" is unlocked by a key file that lives outside
// the data folder, so monitoring works unattended; it may only hold read-only
// credentials. "locked" is unlocked by the owner's passphrase for a short time
// and holds everything that can change a system.
package vault

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

type Group string

const (
	Always Group = "always"
	Locked Group = "locked"

	UnlockFor     = 15 * time.Minute
	MinPassphrase = 12
	settingKey    = "vault.locked"
)

var (
	ErrLocked        = errors.New("the vault is locked")
	ErrNoPassphrase  = errors.New("no vault passphrase has been set")
	ErrPassphrase    = errors.New("wrong vault passphrase")
	ErrHasPassphrase = errors.New("a vault passphrase is already set")
	ErrWeak          = fmt.Errorf("the passphrase needs at least %d characters", MinPassphrase)
	ErrNotFound      = errors.New("credential not found")
)

type Vault struct {
	db     *sql.DB
	always []byte

	mu     sync.Mutex
	locked []byte
	until  time.Time
	now    func() time.Time
}

// wrapped is the locked group's random key, encrypted with one made from the passphrase.
type wrapped struct {
	Salt    []byte `json:"salt"`
	Time    uint32 `json:"time"`
	Memory  uint32 `json:"memory"`
	Threads uint8  `json:"threads"`
	Sealed  []byte `json:"sealed"`
}

// Open loads the always-on key, creating it only on a brand new install.
func Open(db *sql.DB, keyFile, dataDir string) (*Vault, error) {
	kf, err := filepath.Abs(keyFile)
	if err != nil {
		return nil, err
	}
	dd, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(kf), 0o700); err != nil {
		return nil, err
	}
	// Compare real locations, so a symlink can't put the key beside the data it protects.
	if p, err := filepath.EvalSymlinks(filepath.Dir(kf)); err == nil {
		kf = filepath.Join(p, filepath.Base(kf))
	}
	if p, err := filepath.EvalSymlinks(dd); err == nil {
		dd = p
	}
	if rel, err := filepath.Rel(dd, kf); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("the key file %s is inside the data folder %s: keep it somewhere else, or a copy of the data folder would include the key", kf, dd)
	}
	key, err := os.ReadFile(kf)
	if errors.Is(err, os.ErrNotExist) {
		var n int
		if err := db.QueryRow(`SELECT (SELECT count(*) FROM credentials WHERE grp='always') + (SELECT count(*) FROM users WHERE totp IS NOT NULL)`).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, fmt.Errorf("the key file %s is missing, but the database has data encrypted with it: put the key file back", kf)
		}
		key = random(chacha20poly1305.KeySize)
		if err := os.WriteFile(kf, key, 0o600); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if len(key) != chacha20poly1305.KeySize {
		return nil, fmt.Errorf("the key file %s is damaged: expected %d bytes, found %d", kf, chacha20poly1305.KeySize, len(key))
	}
	return &Vault{db: db, always: key, now: time.Now}, nil
}

func random(n int) []byte {
	b := make([]byte, n)
	rand.Read(b) // never fails: crypto/rand aborts the program instead
	return b
}

func seal(key, plain []byte, aad string) ([]byte, error) {
	a, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	nonce := random(a.NonceSize())
	return a.Seal(nonce, nonce, plain, []byte(aad)), nil
}

func open(key, sealed []byte, aad string) ([]byte, error) {
	a, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < a.NonceSize() {
		return nil, errors.New("sealed value is too short")
	}
	return a.Open(nil, sealed[:a.NonceSize()], sealed[a.NonceSize():], []byte(aad))
}

// Seal and Open protect the controller's own secrets (such as the
// authenticator secret) with the always-on key. label ties a value to its place.
func (v *Vault) Seal(plain []byte, label string) ([]byte, error) {
	return seal(v.always, plain, "own|"+label)
}
func (v *Vault) Open(sealed []byte, label string) ([]byte, error) {
	return open(v.always, sealed, "own|"+label)
}

func (v *Vault) key(g Group) ([]byte, error) {
	if g == Always {
		return v.always, nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.locked == nil || !v.now().Before(v.until) {
		v.forget()
		return nil, ErrLocked
	}
	return append([]byte(nil), v.locked...), nil
}

// Ready reports whether the locked group can be used now: nil, ErrLocked, or
// ErrNoPassphrase when it was never set up.
func (v *Vault) Ready() error {
	_, err := v.key(Locked)
	if err != nil {
		if _, e := v.load(); e != nil {
			return e
		}
	}
	return err
}

func (v *Vault) forget() {
	clear(v.locked)
	v.locked = nil
}

func aad(system string, g Group, name string) string {
	return fmt.Sprintf("cred|%d:%s|%s|%s", len(system), system, g, name)
}

// Execer is a *sql.DB or *sql.Tx.
type Execer interface {
	Exec(string, ...any) (sql.Result, error)
}

// Put stores or replaces a credential.
func (v *Vault) Put(x Execer, system string, g Group, name, value string) error {
	k, err := v.key(g)
	if err != nil {
		return err
	}
	s, err := seal(k, []byte(value), aad(system, g, name))
	if err != nil {
		return err
	}
	_, err = x.Exec(`INSERT INTO credentials (system_id, grp, name, sealed, updated_at) VALUES (?,?,?,?,?)
		ON CONFLICT DO UPDATE SET sealed=excluded.sealed, updated_at=excluded.updated_at`, system, string(g), name, s, v.now().Unix())
	return err
}

// Get decrypts a credential for a plugin. No API route returns its result.
func (v *Vault) Get(system string, g Group, name string) (string, error) {
	k, err := v.key(g)
	if err != nil {
		return "", err
	}
	var s []byte
	err = v.db.QueryRow(`SELECT sealed FROM credentials WHERE system_id=? AND grp=? AND name=?`, system, string(g), name).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	p, err := open(k, s, aad(system, g, name))
	if err != nil {
		return "", errors.New("the credential can't be decrypted: the key file doesn't match this database")
	}
	return string(p), nil
}

func derive(pass string, w wrapped) []byte {
	return argon2.IDKey([]byte(pass), w.Salt, w.Time, w.Memory, w.Threads, chacha20poly1305.KeySize)
}

func (v *Vault) load() (wrapped, error) {
	var w wrapped
	var raw []byte
	err := v.db.QueryRow(`SELECT value FROM settings WHERE key=?`, settingKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return w, ErrNoPassphrase
	}
	if err != nil {
		return w, err
	}
	return w, json.Unmarshal(raw, &w)
}

func wrap(pass string, key []byte) ([]byte, error) {
	w := wrapped{Salt: random(16), Time: 3, Memory: 128 * 1024, Threads: 2}
	var err error
	if w.Sealed, err = seal(derive(pass, w), key, settingKey); err != nil {
		return nil, err
	}
	return json.Marshal(w)
}

// SetPassphrase creates the locked group. It fails if there already is one.
func (v *Vault) SetPassphrase(pass string) error {
	if len([]rune(pass)) < MinPassphrase {
		return ErrWeak
	}
	key := random(chacha20poly1305.KeySize)
	raw, err := wrap(pass, key)
	if err != nil {
		return err
	}
	res, err := v.db.Exec(`INSERT INTO settings (key, value) VALUES (?,?) ON CONFLICT DO NOTHING`, settingKey, raw)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrHasPassphrase
	}
	v.hold(key)
	return nil
}

func (v *Vault) unwrap(pass string) ([]byte, error) {
	w, err := v.load()
	if err != nil {
		return nil, err
	}
	key, err := open(derive(pass, w), w.Sealed, settingKey)
	if err != nil {
		return nil, ErrPassphrase
	}
	return key, nil
}

// ChangePassphrase re-wraps the same key, so stored credentials stay readable.
func (v *Vault) ChangePassphrase(old, next string) error {
	if len([]rune(next)) < MinPassphrase {
		return ErrWeak
	}
	key, err := v.unwrap(old)
	if err != nil {
		return err
	}
	raw, err := wrap(next, key)
	if err != nil {
		return err
	}
	_, err = v.db.Exec(`UPDATE settings SET value=? WHERE key=?`, raw, settingKey)
	return err
}

func (v *Vault) hold(key []byte) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.forget()
	v.locked, v.until = key, v.now().Add(UnlockFor)
	// Wipe the key when time is up, even if nobody asks for it again.
	time.AfterFunc(UnlockFor+time.Second, func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if !v.now().Before(v.until) {
			v.forget()
		}
	})
}

func (v *Vault) Unlock(pass string) error {
	key, err := v.unwrap(pass)
	if err != nil {
		return err
	}
	v.hold(key)
	return nil
}

func (v *Vault) Lock() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.forget()
}

type Status struct {
	HasPassphrase bool  `json:"hasPassphrase"`
	Unlocked      bool  `json:"unlocked"`
	Until         int64 `json:"until,omitempty"`
}

func (v *Vault) Status() (Status, error) {
	var s Status
	switch _, err := v.load(); {
	case err == nil:
		s.HasPassphrase = true
	case !errors.Is(err, ErrNoPassphrase):
		return s, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.locked != nil && v.now().Before(v.until) {
		s.Unlocked, s.Until = true, v.until.Unix()
	}
	return s, nil
}
