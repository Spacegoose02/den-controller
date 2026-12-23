// Package auth handles the owner's account, second factors and sessions.
package auth

import (
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/Spacegoose02/den-controller/internal/vault"
)

const (
	// The owner chose a full day without being asked again. The cookie ends
	// sooner, when the browser closes.
	SessionFor = 24 * time.Hour
	IdleFor    = SessionFor
	ConfirmFor = SessionFor
	// RecentFor is for changes to the sign-in itself, which could lock the
	// owner out if someone else made them on an open browser.
	RecentFor   = 5 * time.Minute
	MinPassword = 12
)

var (
	ErrDenied = errors.New("wrong name, password or code")
	// ErrHeld is for the activity log only: it says that the password was right.
	ErrHeld      = errors.New("the password was right, but there were too many wrong codes, so this one wasn't tried. If that wasn't you, change your password")
	ErrPasskey   = errors.New("that passkey wasn't accepted")
	ErrNoSession = errors.New("sign in first")
	ErrSetupCode = errors.New("wrong setup code: it is in the container's log")
	ErrSetupDone = errors.New("setup is already finished")
	ErrWeak      = fmt.Errorf("the password needs at least %d characters", MinPassword)
	ErrLast      = errors.New("this is your only second factor: add another one first")
	ErrNoRP      = errors.New("passkeys need the controller to be opened by a domain name over HTTPS")
)

// WaitError means too many failures came from this address.
type WaitError struct{ For time.Duration }

func (e WaitError) Error() string {
	return fmt.Sprintf("too many tries: wait %d seconds", int(e.For.Seconds())+1)
}

type Auth struct {
	db        *sql.DB
	vault     *vault.Vault
	wa        *webauthn.WebAuthn // nil when passkeys can't work at this address
	limit     *throttle
	now       func() time.Time
	mu        sync.Mutex
	setupCode string
	pending   map[string]ceremony
}

// ceremony is a passkey exchange that has begun and not finished.
type ceremony struct {
	kind    string // "register", "login" or "confirm"
	from    string // who began a login
	session int64
	name    string
	data    webauthn.SessionData
	until   time.Time
}

type User struct {
	ID       int64
	Handle   []byte
	Name     string
	password string
	totp     []byte
	totpStep int64
	creds    []webauthn.Credential
}

func (u *User) WebAuthnID() []byte                         { return u.Handle }
func (u *User) WebAuthnName() string                       { return u.Name }
func (u *User) WebAuthnDisplayName() string                { return u.Name }
func (u *User) WebAuthnCredentials() []webauthn.Credential { return u.creds }

// HasFactor reports whether a second factor protects the account.
func (u *User) HasFactor() bool { return u.totp != nil || len(u.creds) > 0 }
func (u *User) HasTOTP() bool   { return u.totp != nil }

type Session struct {
	ID          int64
	User        *User
	ConfirmedAt time.Time
}

// New sets up authentication. rpID and origin are empty when the controller
// has no domain name.
func New(db *sql.DB, v *vault.Vault, rpID, origin string) (*Auth, error) {
	a := &Auth{db: db, vault: v, limit: newThrottle(), now: time.Now, pending: map[string]ceremony{}}
	if rpID != "" {
		w, err := webauthn.New(&webauthn.Config{
			RPID: rpID, RPDisplayName: "Den Controller", RPOrigins: []string{origin},
			AuthenticatorSelection: protocol.AuthenticatorSelection{
				ResidentKey: protocol.ResidentKeyRequirementRequired, UserVerification: protocol.VerificationRequired,
			},
		})
		if err != nil {
			return nil, err
		}
		a.wa = w
	}
	need, err := a.NeedsSetup()
	if err != nil {
		return nil, err
	}
	if need {
		a.setupCode = recoveryCode()
	}
	return a, nil
}

func (a *Auth) PasskeysAvailable() bool { return a.wa != nil }

// AnyPasskey reports whether a passkey has been added.
func (a *Auth) AnyPasskey() (bool, error) {
	var ok bool
	err := a.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM passkeys)`).Scan(&ok)
	return ok, err
}

// SetupCode is the one-time code printed to the log, or "" once set up.
func (a *Auth) SetupCode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.setupCode
}

func (a *Auth) NeedsSetup() (bool, error) {
	var n int
	err := a.db.QueryRow(`SELECT count(*) FROM users`).Scan(&n)
	return n == 0, err
}

func (a *Auth) gate(ip string) error {
	if d := a.limit.begin(ip); d > 0 {
		return WaitError{d}
	}
	return nil
}

// Setup creates the owner's account.
func (a *Auth) Setup(ip, code, name, password string) (*User, error) {
	if err := a.gate(ip); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.setupCode == "" {
		return nil, ErrSetupDone
	}
	if subtle.ConstantTimeCompare([]byte(cleanCode(code)), []byte(cleanCode(a.setupCode))) != 1 {
		return nil, ErrSetupCode
	}
	a.limit.clear(ip)
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return nil, errors.New("choose a name of up to 64 characters")
	}
	if len([]rune(password)) < MinPassword {
		return nil, ErrWeak
	}
	_, err := a.db.Exec(`INSERT INTO users (handle,name,password,created_at) VALUES (?,?,?,?)`,
		randomBytes(32), name, hashPassword(password), a.now().Unix())
	if err != nil {
		return nil, err
	}
	a.setupCode = ""
	return a.user(`name=?`, name)
}

func (a *Auth) user(where string, arg any) (*User, error) {
	u := &User{}
	var sealed []byte
	err := a.db.QueryRow(`SELECT id,handle,name,password,totp,totp_step FROM users WHERE `+where, arg).
		Scan(&u.ID, &u.Handle, &u.Name, &u.password, &sealed, &u.totpStep)
	if err != nil {
		return nil, err
	}
	if sealed != nil {
		if u.totp, err = a.vault.Open(sealed, fmt.Sprintf("totp|%d", u.ID)); err != nil {
			return nil, fmt.Errorf("the authenticator secret can't be decrypted: %w", err)
		}
	}
	rows, err := a.db.Query(`SELECT credential FROM passkeys WHERE user_id=?`, u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var c webauthn.Credential
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, err
		}
		u.creds = append(u.creds, c)
	}
	return u, rows.Err()
}

// dummy is checked when the name is unknown, so timing doesn't reveal it.
var dummy = sync.OnceValue(func() string { return hashPassword("no such account") })

// Login checks a name, a password and a second factor together. Which of
// them was wrong is never said.
func (a *Auth) Login(ip, name, password, code string) (*User, error) {
	if err := a.gate(ip); err != nil {
		return nil, err
	}
	u, err := a.user(`name=?`, strings.TrimSpace(name))
	if errors.Is(err, sql.ErrNoRows) {
		checkPassword(dummy(), password)
		return nil, ErrDenied
	}
	if err != nil {
		return nil, err
	}
	if !checkPassword(u.password, password) {
		return nil, ErrDenied
	}
	// Setup was interrupted before a second factor was added: let the owner
	// in, but the API allows nothing except adding one.
	account := fmt.Sprintf("codes of account %d", u.ID)
	if u.HasFactor() {
		// Whoever has the password could try codes from many addresses, so
		// they are counted for the account too. Only the right password gets
		// this far, so a stranger can't lock the owner out with it.
		if a.limit.begin(account) > 0 {
			return nil, ErrHeld
		}
		ok, err := a.factor(u, code)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrDenied
		}
	}
	a.limit.clear(account)
	a.limit.clear(ip)
	return u, nil
}

// factor uses up an authenticator code or a recovery code.
func (a *Auth) factor(u *User, code string) (bool, error) {
	code = cleanCode(code)
	if len(code) == 6 && u.totp != nil {
		step, ok := totpMatch(u.totp, code, a.now(), u.totpStep)
		if !ok {
			return false, nil
		}
		// The WHERE makes a code work once, even for two requests at a time.
		res, err := a.db.Exec(`UPDATE users SET totp_step=? WHERE id=? AND totp_step<?`, step, u.ID, step)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		return n == 1, err
	}
	if len(code) != 16 {
		return false, nil
	}
	res, err := a.db.Exec(`DELETE FROM recovery_codes WHERE user_id=? AND hash=?`, u.ID, sha(code))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// StartSession returns the secret for the cookie. Only its hash is stored.
func (a *Auth) StartSession(u *User, ip, agent string) (string, error) {
	tok := base64.RawURLEncoding.EncodeToString(randomBytes(32))
	if len(agent) > 200 {
		agent = agent[:200]
	}
	// Chats, terminals and the open vault go by this number, so it must not be
	// used twice, as SQLite's own numbers can be. JavaScript takes 53 bits.
	id := int64(binary.BigEndian.Uint64(randomBytes(8))>>11) | 1
	now := a.now().Unix()
	if _, err := a.db.Exec(`DELETE FROM sessions WHERE seen_at<? OR created_at<?`, now-int64(IdleFor.Seconds()), now-int64(SessionFor.Seconds())); err != nil {
		return "", err
	}
	_, err := a.db.Exec(`INSERT INTO sessions (id,hash,user_id,agent,ip,created_at,seen_at,confirmed_at) VALUES (?,?,?,?,?,?,?,?)`,
		id, sha(tok), u.ID, agent, ip, now, now, now)
	return tok, err
}

// Mark is what a browser may remember about its session after the session's
// own cookie is gone. It can't be used to sign in.
func Mark(tok string) string { return mark(sha(tok)) }

func mark(hash []byte) string { return hex.EncodeToString(sha("mark:" + string(hash))) }

// EndMarked ends the user's session with this mark, if there is one.
func (a *Auth) EndMarked(u *User, m string) error {
	rows, err := a.db.Query(`SELECT id,hash FROM sessions WHERE user_id=?`, u.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var found int64
	for rows.Next() {
		var id int64
		var hash []byte
		if err := rows.Scan(&id, &hash); err != nil {
			return err
		}
		if mark(hash) == m {
			found = id
		}
	}
	if err := rows.Err(); err != nil || found == 0 {
		return err
	}
	rows.Close()
	return a.EndSession(found)
}

// Alive reports whether a session still exists.
func (a *Auth) Alive(id int64) bool {
	var n int
	now := a.now().Unix()
	return a.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE id=? AND seen_at>=? AND created_at>=?`, id,
		now-int64(IdleFor.Seconds()), now-int64(SessionFor.Seconds())).Scan(&n) == nil && n > 0
}

// Check finds the session for a cookie. active is false for the page's own
// refreshes, which must not keep an unattended session alive.
func (a *Auth) Check(tok string, active bool) (*Session, error) {
	var id, uid, created, seen, confirmed int64
	err := a.db.QueryRow(`SELECT id,user_id,created_at,seen_at,confirmed_at FROM sessions WHERE hash=?`, sha(tok)).
		Scan(&id, &uid, &created, &seen, &confirmed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoSession
	}
	if err != nil {
		return nil, err
	}
	now := a.now()
	if now.Sub(time.Unix(seen, 0)) > IdleFor || now.Sub(time.Unix(created, 0)) > SessionFor {
		a.db.Exec(`DELETE FROM sessions WHERE id=?`, id)
		return nil, ErrNoSession
	}
	if active && now.Unix() > seen {
		if _, err := a.db.Exec(`UPDATE sessions SET seen_at=? WHERE id=?`, now.Unix(), id); err != nil {
			return nil, err
		}
	}
	u, err := a.user(`id=?`, uid)
	if err != nil {
		return nil, err
	}
	return &Session{ID: id, User: u, ConfirmedAt: time.Unix(confirmed, 0)}, nil
}

// Confirmed reports whether the owner proved who they are within a day, by
// signing in or by confirming.
func (a *Auth) Confirmed(s *Session) bool { return a.now().Sub(s.ConfirmedAt) < ConfirmFor }

// Recent reports whether that was only minutes ago.
func (a *Auth) Recent(s *Session) bool { return a.now().Sub(s.ConfirmedAt) < RecentFor }

func (a *Auth) markConfirmed(s *Session) error {
	_, err := a.db.Exec(`UPDATE sessions SET confirmed_at=? WHERE id=?`, a.now().Unix(), s.ID)
	return err
}

// Confirm re-checks the password and a code for a risky action.
func (a *Auth) Confirm(s *Session, ip, password, code string) error {
	u, err := a.Login(ip, s.User.Name, password, code)
	if err != nil {
		return err
	}
	if u.ID != s.User.ID {
		return ErrDenied
	}
	return a.markConfirmed(s)
}

func (a *Auth) EndSession(id int64) error {
	_, err := a.db.Exec(`DELETE FROM sessions WHERE id=?`, id)
	return err
}

func (a *Auth) endOthers(s *Session) error {
	_, err := a.db.Exec(`DELETE FROM sessions WHERE user_id=? AND id<>?`, s.User.ID, s.ID)
	return err
}

type SessionInfo struct {
	ID        int64  `json:"id"`
	Agent     string `json:"agent"`
	IP        string `json:"ip"`
	CreatedAt int64  `json:"createdAt"`
	SeenAt    int64  `json:"seenAt"`
	Current   bool   `json:"current"`
}

func (a *Auth) Sessions(s *Session) ([]SessionInfo, error) {
	now := a.now().Unix()
	rows, err := a.db.Query(`SELECT id,agent,ip,created_at,seen_at FROM sessions WHERE user_id=? AND seen_at>=? AND created_at>=? ORDER BY seen_at DESC`,
		s.User.ID, now-int64(IdleFor.Seconds()), now-int64(SessionFor.Seconds()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionInfo{}
	for rows.Next() {
		var x SessionInfo
		if err := rows.Scan(&x.ID, &x.Agent, &x.IP, &x.CreatedAt, &x.SeenAt); err != nil {
			return nil, err
		}
		x.Current = x.ID == s.ID
		out = append(out, x)
	}
	return out, rows.Err()
}

func (a *Auth) ChangePassword(s *Session, next string) error {
	if len([]rune(next)) < MinPassword {
		return ErrWeak
	}
	if _, err := a.db.Exec(`UPDATE users SET password=? WHERE id=?`, hashPassword(next), s.User.ID); err != nil {
		return err
	}
	return a.endOthers(s)
}

// NewTOTP makes a secret for the owner to scan. Nothing is saved until
// EnableTOTP sees a code made from it.
func NewTOTP() string { return b32.EncodeToString(randomBytes(20)) }

// EnableTOTP saves the secret, and returns recovery codes if this is the
// account's first second factor.
func (a *Auth) EnableTOTP(s *Session, secret, code string) ([]string, error) {
	raw, err := b32.DecodeString(secret)
	if err != nil || len(raw) != 20 {
		return nil, errors.New("the authenticator secret is damaged: start again")
	}
	step, ok := totpMatch(raw, cleanCode(code), a.now(), 0)
	if !ok {
		return nil, errors.New("that code doesn't match: check that the clocks on your phone and the server are right")
	}
	sealed, err := a.vault.Seal(raw, fmt.Sprintf("totp|%d", s.User.ID))
	if err != nil {
		return nil, err
	}
	if _, err := a.db.Exec(`UPDATE users SET totp=?, totp_step=? WHERE id=?`, sealed, step, s.User.ID); err != nil {
		return nil, err
	}
	return a.afterFactor(s)
}

func (a *Auth) afterFactor(s *Session) ([]string, error) {
	if err := a.endOthers(s); err != nil {
		return nil, err
	}
	if s.User.HasFactor() {
		return nil, nil
	}
	return a.NewRecoveryCodes(s)
}

func (a *Auth) DisableTOTP(s *Session) error {
	if len(s.User.creds) == 0 {
		return ErrLast
	}
	_, err := a.db.Exec(`UPDATE users SET totp=NULL WHERE id=?`, s.User.ID)
	return err
}

// NewRecoveryCodes replaces the owner's recovery codes.
func (a *Auth) NewRecoveryCodes(s *Session) ([]string, error) {
	tx, err := a.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM recovery_codes WHERE user_id=?`, s.User.ID); err != nil {
		return nil, err
	}
	var out []string
	for range 10 {
		c := recoveryCode()
		if _, err := tx.Exec(`INSERT INTO recovery_codes (user_id,hash) VALUES (?,?)`, s.User.ID, sha(cleanCode(c))); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, tx.Commit()
}

func (a *Auth) RecoveryLeft(s *Session) (n int, err error) {
	err = a.db.QueryRow(`SELECT count(*) FROM recovery_codes WHERE user_id=?`, s.User.ID).Scan(&n)
	return
}

type PasskeyInfo struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	CreatedAt int64  `json:"createdAt"`
	UsedAt    int64  `json:"usedAt"`
}

func (a *Auth) Passkeys(s *Session) ([]PasskeyInfo, error) {
	rows, err := a.db.Query(`SELECT id,name,created_at,used_at FROM passkeys WHERE user_id=? ORDER BY id`, s.User.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PasskeyInfo{}
	for rows.Next() {
		var p PasskeyInfo
		if err := rows.Scan(&p.ID, &p.Name, &p.CreatedAt, &p.UsedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (a *Auth) RemovePasskey(s *Session, id int64) error {
	if len(s.User.creds) == 1 && s.User.totp == nil {
		return ErrLast
	}
	_, err := a.db.Exec(`DELETE FROM passkeys WHERE id=? AND user_id=?`, id, s.User.ID)
	return err
}

// Anyone can begin a sign-in, so only this many are kept, for one address and
// in all.
const (
	maxPendingEach = 20
	maxPending     = 1000
)

func (a *Auth) remember(c ceremony) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	var all, same []string
	for k, v := range a.pending {
		switch {
		case now.After(v.until):
			delete(a.pending, k)
		case v.kind == "login":
			all = append(all, k)
			if v.from == c.from {
				same = append(same, k)
			}
		}
	}
	if c.kind == "login" {
		drop := same
		if len(same) < maxPendingEach {
			drop = all
		}
		if len(same) >= maxPendingEach || len(all) >= maxPending {
			delete(a.pending, slices.MinFunc(drop, func(x, y string) int { return a.pending[x].until.Compare(a.pending[y].until) }))
		}
	}
	c.until = now.Add(5 * time.Minute)
	id := base64.RawURLEncoding.EncodeToString(randomBytes(24))
	a.pending[id] = c
	return id
}

func (a *Auth) take(id, kind string, session int64) (ceremony, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	c, ok := a.pending[id]
	delete(a.pending, id)
	return c, ok && c.kind == kind && c.session == session && a.now().Before(c.until)
}

func (a *Auth) BeginPasskey(s *Session, name string) (id string, options any, err error) {
	if a.wa == nil {
		return "", nil, ErrNoRP
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Passkey"
	}
	if len(name) > 64 {
		return "", nil, errors.New("use a name of up to 64 characters")
	}
	opt, data, err := a.wa.BeginRegistration(s.User, webauthn.WithExclusions(webauthn.Credentials(s.User.creds).CredentialDescriptors()))
	if err != nil {
		return "", nil, err
	}
	return a.remember(ceremony{kind: "register", session: s.ID, name: name, data: *data}), opt, nil
}

func (a *Auth) FinishPasskey(s *Session, id string, r *http.Request) ([]string, error) {
	c, ok := a.take(id, "register", s.ID)
	if !ok {
		return nil, ErrPasskey
	}
	cred, err := a.wa.FinishRegistration(s.User, c.data, r)
	if err != nil {
		return nil, ErrPasskey
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		return nil, err
	}
	if _, err := a.db.Exec(`INSERT INTO passkeys (user_id,name,credential_id,credential,created_at) VALUES (?,?,?,?,?)`,
		s.User.ID, c.name, cred.ID, string(raw), a.now().Unix()); err != nil {
		return nil, err
	}
	return a.afterFactor(s)
}

// BeginAssertion starts a sign-in (s is nil) or a confirmation of a risky action.
func (a *Auth) BeginAssertion(s *Session, ip string) (id string, options any, err error) {
	if a.wa == nil {
		return "", nil, ErrNoRP
	}
	c := ceremony{kind: "login", from: bucket(ip)}
	var opt *protocol.CredentialAssertion
	var data *webauthn.SessionData
	if s == nil {
		opt, data, err = a.wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	} else {
		c.kind, c.session = "confirm", s.ID
		opt, data, err = a.wa.BeginLogin(s.User, webauthn.WithUserVerification(protocol.VerificationRequired))
	}
	if err != nil {
		return "", nil, err
	}
	c.data = *data
	return a.remember(c), opt, nil
}

func (a *Auth) FinishAssertion(s *Session, ip, id string, r *http.Request) (*User, error) {
	if err := a.gate(ip); err != nil {
		return nil, err
	}
	kind, sid := "login", int64(0)
	if s != nil {
		kind, sid = "confirm", s.ID
	}
	c, ok := a.take(id, kind, sid)
	if !ok {
		return nil, ErrPasskey
	}
	var u *User
	var cred *webauthn.Credential
	var err error
	if s != nil {
		u = s.User
		cred, err = a.wa.FinishLogin(u, c.data, r)
	} else {
		_, cred, err = a.wa.FinishPasskeyLogin(func(_, handle []byte) (webauthn.User, error) {
			var e error
			u, e = a.user(`handle=?`, handle)
			return u, e
		}, c.data, r)
	}
	if err != nil || cred.Authenticator.CloneWarning {
		return nil, ErrPasskey
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		return nil, err
	}
	if _, err := a.db.Exec(`UPDATE passkeys SET credential=?, used_at=? WHERE credential_id=? AND user_id=?`, string(raw), a.now().Unix(), cred.ID, u.ID); err != nil {
		return nil, err
	}
	a.limit.clear(ip)
	if s != nil {
		return u, a.markConfirmed(s)
	}
	return u, nil
}

// Gate throttles another secret check, such as the vault passphrase, along
// with sign-ins. Call the returned function when the secret was right.
func (a *Auth) Gate(ip string) (ok func(), err error) {
	if err := a.gate(ip); err != nil {
		return nil, err
	}
	return func() { a.limit.clear(ip) }, nil
}

// SetClock replaces the clock in tests.
func (a *Auth) SetClock(now func() time.Time) {
	a.now = now
	a.limit.mu.Lock()
	defer a.limit.mu.Unlock()
	a.limit.now = now
}
