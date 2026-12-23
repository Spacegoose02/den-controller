// Package connections keeps the owner's saved SSH and SMB logins. All of their
// credentials are in the vault's locked group, because the controller can't
// prove that any of them is read-only.
package connections

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"

	"github.com/Spacegoose02/den-controller/internal/db"
	"github.com/Spacegoose02/den-controller/internal/sshx"
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

const (
	SSH = "ssh"
	SMB = "smb"

	keyFor  = 30 * time.Minute
	maxKeys = 20
)

func init() {
	db.Add("connections", `CREATE TABLE connections (
		id TEXT PRIMARY KEY,
		kind TEXT NOT NULL CHECK (kind IN ('ssh','smb')),
		name TEXT NOT NULL,
		host TEXT NOT NULL,
		port INTEGER NOT NULL,
		username TEXT NOT NULL,
		host_key TEXT NOT NULL DEFAULT '',
		auth TEXT NOT NULL,
		sealed BLOB NOT NULL,
		created_at INTEGER NOT NULL,
		UNIQUE (kind, name)
	)`)
}

var ErrNotFound = errors.New("connection not found")

func input(format string, a ...any) error {
	return systems.InputError{Err: fmt.Errorf(format, a...)}
}

type Connection struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Name string `json:"name"`
	Host string `json:"host"`
	Port int    `json:"port"`
	User string `json:"user"`
	// Auth is key or password.
	Auth string `json:"auth"`
	// Fingerprint is the trusted SSH host key's.
	Fingerprint string `json:"fingerprint,omitempty"`
	hostKey     string
}

// label ties the stored credential to everything that decides where it is
// sent. Someone who edits the database can't point it at another server.
func (c Connection) label() string {
	b, _ := json.Marshal([]any{"connection", c.ID, c.Kind, c.Host, c.Port, c.User, c.hostKey})
	return string(b)
}

// secret is what gets encrypted.
type secret struct {
	Key        string `json:"key,omitempty"`
	Passphrase string `json:"passphrase,omitempty"`
	Password   string `json:"password,omitempty"`
}

type Input struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	Host string `json:"host"`
	Port int    `json:"port"`
	User string `json:"user"`
	// HostKey is the SSH host key the owner accepted.
	HostKey string `json:"hostKey"`
	// One of these three: a private key, the ID of one made by NewKey, or a password.
	Key        string `json:"key"`
	Passphrase string `json:"passphrase"`
	Made       string `json:"made"`
	Password   string `json:"password"`
}

type Manager struct {
	db    *sql.DB
	vault *vault.Vault
	root  context.Context

	mu    sync.Mutex
	keys  map[string]madeKey
	terms map[string]*Terminal
	// opening counts terminals that are still connecting.
	opening int
}

// madeKey is a private key that waits for its public half to be installed.
type madeKey struct {
	key     string
	session int64
	until   time.Time
}

// New makes a manager. Its terminals end with ctx.
func New(ctx context.Context, d *sql.DB, v *vault.Vault) *Manager {
	return &Manager{db: d, vault: v, root: ctx, keys: map[string]madeKey{}, terms: map[string]*Terminal{}}
}

func newID(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (m *Manager) load(id string) ([]Connection, error) {
	rows, err := m.db.Query(`SELECT id,kind,name,host,port,username,host_key,auth FROM connections WHERE ?='' OR id=? ORDER BY name COLLATE NOCASE`, id, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Connection{}
	for rows.Next() {
		var c Connection
		if err := rows.Scan(&c.ID, &c.Kind, &c.Name, &c.Host, &c.Port, &c.User, &c.hostKey, &c.Auth); err != nil {
			return nil, err
		}
		if k, err := sshx.ParseHostKey(c.hostKey); err == nil {
			c.Fingerprint = k.Fingerprint
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (m *Manager) List() ([]Connection, error) { return m.load("") }

func (m *Manager) Get(id string) (Connection, error) {
	if id == "" {
		return Connection{}, ErrNotFound
	}
	list, err := m.load(id)
	if err != nil {
		return Connection{}, err
	}
	if len(list) == 0 {
		return Connection{}, ErrNotFound
	}
	return list[0], nil
}

// credential decrypts a connection's secret. It needs an open vault.
func (m *Manager) credential(id, kind string) (Connection, secret, error) {
	var s secret
	c, err := m.Get(id)
	if err != nil {
		return c, s, err
	}
	if c.Kind != kind {
		return c, s, ErrNotFound
	}
	if err := m.vault.Ready(); err != nil {
		return c, s, err
	}
	var sealed []byte
	if err := m.db.QueryRow(`SELECT sealed FROM connections WHERE id=?`, id).Scan(&sealed); err != nil {
		return c, s, err
	}
	raw, err := m.vault.OpenLocked(sealed, c.label())
	if errors.Is(err, vault.ErrLocked) {
		return c, s, err
	}
	if err != nil {
		return c, s, systems.InputError{Err: err}
	}
	defer clear(raw)
	return c, s, json.Unmarshal(raw, &s)
}

var hostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`)

// CleanHost accepts a host name or an address, and nothing else.
func CleanHost(raw string) (string, error) {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(raw), "[]"))
	if a, err := netip.ParseAddr(h); err == nil {
		return a.String(), nil
	}
	if len(h) > 253 || !hostName.MatchString(h) {
		return "", input("enter only the server's name or address, such as 192.168.1.10")
	}
	return h, nil
}

// CleanPort fills in the usual port for 0.
func CleanPort(kind string, port int) (int, error) {
	if port == 0 {
		return map[string]int{SSH: 22, SMB: 445}[kind], nil
	}
	if port < 0 || port > 65535 {
		return 0, input("the port is a number from 1 to 65535")
	}
	return port, nil
}

func printable(s string) bool {
	return !strings.ContainsFunc(s, unicode.IsControl)
}

func (in *Input) clean() (Connection, error) {
	c := Connection{Kind: in.Kind, Name: strings.TrimSpace(in.Name), User: strings.TrimSpace(in.User)}
	if c.Kind != SSH && c.Kind != SMB {
		return c, input("choose a type of connection")
	}
	if c.Name == "" || len(c.Name) > 64 || !printable(c.Name) {
		return c, input("give the connection a name of up to 64 characters")
	}
	if c.User == "" || len(c.User) > 128 || !printable(c.User) {
		return c, input("fill in the user name")
	}
	var err error
	if c.Host, err = CleanHost(in.Host); err != nil {
		return c, err
	}
	if c.Port, err = CleanPort(c.Kind, in.Port); err != nil {
		return c, err
	}
	if c.Kind == SSH {
		k, err := sshx.ParseHostKey(in.HostKey)
		if err != nil {
			return c, systems.InputError{Err: err}
		}
		c.hostKey, c.Fingerprint = k.Key, k.Fingerprint
	}
	return c, nil
}

// Save adds a connection, or replaces the one with this id. A credential is
// tried first and stored only if the login works.
func (m *Manager) Save(ctx context.Context, session int64, id string, in Input) (Connection, error) {
	c, err := in.clean()
	if err != nil {
		return c, err
	}
	given := in.Key != "" || in.Made != "" || in.Password != ""
	if id != "" {
		old, err := m.Get(id)
		if err != nil {
			return c, err
		}
		if c.Kind != old.Kind {
			return c, input("a connection can't change its type")
		}
		c.ID, c.Auth = old.ID, old.Auth
		if !given {
			// A stored credential only ever goes where it was entered for.
			if c.label() != old.label() {
				return c, input("the server or the user changed, so enter the credential again")
			}
			_, err = m.db.Exec(`UPDATE connections SET name=? WHERE id=?`, c.Name, id)
			return c, named(err)
		}
	} else {
		c.ID = newID(8)
	}
	s := secret{Password: in.Password}
	c.Auth = "password"
	if in.Key != "" || in.Made != "" {
		if c.Kind != SSH || in.Password != "" || in.Key != "" && in.Made != "" {
			return c, input("choose one way to sign in")
		}
		s, c.Auth = secret{Key: in.Key, Passphrase: in.Passphrase}, "key"
		if in.Made != "" {
			k, ok := m.made(in.Made, session)
			if !ok {
				return c, input("the key that was made for this has expired: make a new one")
			}
			s = secret{Key: k}
		}
	} else if in.Password == "" {
		return c, input("fill in the credential")
	}
	// Ask for the vault before trying the login, not after.
	if err := m.vault.Ready(); err != nil {
		return c, err
	}
	if c.Kind == SSH {
		cl, err := dialSSH(ctx, c, s)
		if err != nil {
			return c, err
		}
		cl.Close()
	} else {
		fs, err := dialSMB(ctx, c, s)
		if err != nil {
			return c, err
		}
		fs.Close()
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return c, err
	}
	defer clear(raw)
	sealed, err := m.vault.SealLocked(raw, c.label())
	if err != nil {
		return c, err
	}
	if id == "" {
		_, err = m.db.Exec(`INSERT INTO connections (id,kind,name,host,port,username,host_key,auth,sealed,created_at) VALUES (?,?,?,?,?,?,?,?,?,?)`,
			c.ID, c.Kind, c.Name, c.Host, c.Port, c.User, c.hostKey, c.Auth, sealed, time.Now().Unix())
	} else {
		_, err = m.db.Exec(`UPDATE connections SET name=?,host=?,port=?,username=?,host_key=?,auth=?,sealed=? WHERE id=?`,
			c.Name, c.Host, c.Port, c.User, c.hostKey, c.Auth, sealed, id)
	}
	if err == nil {
		m.mu.Lock()
		delete(m.keys, in.Made)
		m.mu.Unlock()
	}
	return c, named(err)
}

func named(err error) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return input("another connection already has that name")
	}
	return err
}

// Remove forgets a connection and ends its terminals.
func (m *Manager) Remove(id string) error {
	res, err := m.db.Exec(`DELETE FROM connections WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	m.endTerminals("the connection was removed", func(t *Terminal) bool { return t.Connection.ID == id })
	return nil
}

// NewKey makes a private key that never leaves the controller, and returns the
// public half for the owner to install. Save stores the key once it works.
func (m *Manager) NewKey(session int64) (id, public string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	b, err := ssh.MarshalPrivateKey(priv, "den-controller")
	if err != nil {
		return "", "", err
	}
	p, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for k, v := range m.keys {
		if now.After(v.until) {
			delete(m.keys, k)
		}
	}
	if len(m.keys) >= maxKeys {
		return "", "", input("too many new keys are waiting: use one of them or try again in half an hour")
	}
	id = newID(16)
	m.keys[id] = madeKey{key: string(pem.EncodeToMemory(b)), session: session, until: now.Add(keyFor)}
	return id, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(p))) + " den-controller", nil
}

func (m *Manager) made(id string, session int64) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.keys[id]
	return k.key, ok && k.session == session && time.Now().Before(k.until)
}

func dialSSH(ctx context.Context, c Connection, s secret) (*sshx.Client, error) {
	cl, err := sshx.Dial(ctx, sshx.Login{Host: c.Host, Port: c.Port, User: c.User, HostKey: c.hostKey,
		Key: s.Key, Passphrase: s.Passphrase, Password: s.Password})
	var changed *sshx.HostKeyError
	if errors.As(err, &changed) {
		return nil, input("%w. If you know why, open Change and accept the new key. If you don't, find out first", err)
	}
	if err != nil {
		return nil, systems.InputError{Err: err}
	}
	return cl, nil
}
