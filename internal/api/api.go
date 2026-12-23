// Package api serves the web app and its JSON API.
package api

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"rsc.io/qr"

	"github.com/Spacegoose02/den-controller/internal/assistant"
	"github.com/Spacegoose02/den-controller/internal/audit"
	"github.com/Spacegoose02/den-controller/internal/auth"
	"github.com/Spacegoose02/den-controller/internal/health"
	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/shutdown"
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

type Server struct {
	// Ctx ends when the controller shuts down. DB is for features with their own tables.
	Ctx     context.Context
	DB      *sql.DB
	Auth    *auth.Auth
	Vault   *vault.Vault
	Audit   *audit.Log
	Systems *systems.Manager
	Health  *health.Monitor // set by Handler; other features can send alerts with it
	AI      *assistant.Assistant
	Web     fs.FS
	Version string
	// Origin is the address set with DEN_URL, or "".
	Origin string
	// Proxies may say who the real visitor is with X-Forwarded-For.
	Proxies []netip.Prefix

	shutdown *shutdown.Manager // set by its feature; updates.go uses its list of servers
	routes   map[string]level
	// onLock runs when the owner locks the vault by hand.
	onLock []func()
	// opener is the session that opened the vault. See lockOrphan.
	opener atomic.Int64
}

type ctxKey struct{}

func session(r *http.Request) *auth.Session {
	s, _ := r.Context().Value(ctxKey{}).(*auth.Session)
	return s
}

type level int

const (
	open      level = iota // anyone
	enrolling              // signed in, second factor may still be missing
	member                 // signed in with a second factor set up
	confirmed              // and proved it, there or since, within a day
	recent                 // and proved it in the last few minutes, for changes to the sign-in itself
)

type apiError struct {
	Status int    `json:"-"`
	Code   string `json:"code"`
	Msg    string `json:"error"`
}

func (e *apiError) Error() string { return e.Msg }

func fail(status int, code, msg string) error { return &apiError{status, code, msg} }

type handler func(http.ResponseWriter, *http.Request) (any, error)

// features add routes from their own files, so that nobody has to edit
// Handler: func init() { feature(func(s *Server, h route) { h("GET /api/x", member, ...) }) }
var features []func(*Server, route)

type route func(pattern string, l level, f handler)

func feature(f func(*Server, route)) { features = append(features, f) }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.routes = map[string]level{}
	h := func(pattern string, l level, f handler) {
		s.routes[pattern] = l
		mux.HandleFunc(pattern, s.wrap(l, f))
	}
	for _, f := range features {
		f(s, h)
	}

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	h("GET /api/status", open, s.status)
	h("POST /api/setup", open, s.setup)
	h("POST /api/login", open, s.login)
	h("POST /api/login/passkey/begin", open, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return ceremony(s.Auth.BeginAssertion(nil, s.clientIP(r)))
	})
	h("POST /api/login/passkey/finish", open, s.passkeyLogin)
	h("POST /api/logout", enrolling, s.logout)

	h("POST /api/confirm", member, s.confirm)
	h("POST /api/confirm/passkey/begin", member, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return ceremony(s.Auth.BeginAssertion(session(r), s.clientIP(r)))
	})
	h("POST /api/confirm/passkey/finish", member, s.confirmPasskey)

	h("GET /api/account", enrolling, s.account)
	// The first second factor is added right after setup; later ones need a
	// fresh confirmation, which factorGuard checks.
	h("POST /api/account/totp/begin", enrolling, s.factorGuard(s.totpBegin))
	h("POST /api/account/totp", enrolling, s.factorGuard(s.totpEnable))
	h("POST /api/account/passkeys/begin", enrolling, s.factorGuard(s.passkeyBegin))
	h("POST /api/account/passkeys/finish", enrolling, s.factorGuard(s.passkeyFinish))
	h("DELETE /api/account/totp", recent, s.totpDisable)
	h("DELETE /api/account/passkeys/{id}", recent, s.passkeyRemove)
	h("POST /api/account/recovery", recent, s.recovery)
	h("POST /api/account/password", recent, s.password)
	h("DELETE /api/account/sessions/{id}", member, s.endSession)

	h("GET /api/systems", member, func(http.ResponseWriter, *http.Request) (any, error) { return s.Systems.List() })
	h("GET /api/systems/{id}", member, func(_ http.ResponseWriter, r *http.Request) (any, error) { return s.Systems.Get(r.PathValue("id")) })
	h("GET /api/kinds", member, func(http.ResponseWriter, *http.Request) (any, error) { return plugin.Kinds(), nil })
	h("POST /api/systems/{id}/refresh", member, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, s.Systems.Refresh(r.PathValue("id"))
	})
	h("GET /api/updates", member, func(http.ResponseWriter, *http.Request) (any, error) { return s.Systems.AllUpdates() })
	h("POST /api/updates/check", member, func(http.ResponseWriter, *http.Request) (any, error) {
		s.Systems.CheckUpdates()
		return nil, nil
	})
	h("POST /api/probe", confirmed, s.probe)
	h("POST /api/systems", confirmed, s.saveSystem)
	h("PUT /api/systems/{id}", confirmed, s.saveSystem)
	h("DELETE /api/systems/{id}", confirmed, s.removeSystem)

	// Controls need the vault's passphrase, which opens it for a day.
	h("PUT /api/systems/{id}/control", confirmed, s.setControl)
	h("DELETE /api/systems/{id}/control", confirmed, s.dropControl)
	h("POST /api/systems/{id}/actions", member, s.act)

	h("GET /api/vault", member, func(http.ResponseWriter, *http.Request) (any, error) { return s.Vault.Status() })
	h("POST /api/vault/passphrase", confirmed, s.vaultPassphrase)
	h("POST /api/vault/unlock", member, s.vaultUnlock)
	h("POST /api/vault/lock", member, s.vaultLock)

	mux.Handle("/mcp", s.AI.MCP(s.Version)) // for outside AI apps, each with its own token

	h("GET /api/audit", member, s.auditList)
	h("GET /api/audit/verify", member, func(http.ResponseWriter, *http.Request) (any, error) {
		id, err := s.Audit.Verify()
		return map[string]any{"ok": id == 0, "brokenAt": id}, err
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) { reply(w, 404, fail(404, "not_found", "not found")) })
	mux.HandleFunc("/", s.web)
	return s.guard(mux)
}

// guard applies the rules every request must pass.
func (s *Server) guard(next http.Handler) http.Handler {
	cross := http.NewCrossOriginProtection()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if s.https() {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if r.URL.Path != "/healthz" && !s.hostAllowed(r.Host) {
			reply(w, 421, fail(421, "host", "The controller doesn't answer to this name. Use its address, or set DEN_URL to this one."))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
			if r.Method != "GET" && r.Method != "HEAD" {
				// Two separate checks that a request comes from our own page.
				if cross.Check(r) != nil || r.Header.Get("X-Den") != "1" {
					reply(w, 403, fail(403, "cross_site", "this request didn't come from the controller's own page"))
					return
				}
			}
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		next.ServeHTTP(w, r)
	})
}

func (s *Server) https() bool { return strings.HasPrefix(s.Origin, "https://") }

// hostAllowed stops DNS rebinding, where a web page points its own name at
// this server to get around the same-origin rule.
func (s *Server) hostAllowed(host string) bool {
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	name = strings.ToLower(strings.Trim(name, "[]"))
	if u, err := url.Parse(s.Origin); err == nil && u.Hostname() != "" && name == strings.ToLower(u.Hostname()) {
		return true
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return true
	}
	return name == "localhost"
}

func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	trusted := func(ip string) bool {
		a, err := netip.ParseAddr(ip)
		if err != nil {
			return false
		}
		for _, p := range s.Proxies {
			if p.Contains(a.Unmap()) {
				return true
			}
		}
		return false
	}
	// Walk back from the nearest hop; the first one we don't trust is the visitor.
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0 && trusted(host); i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		host = a.Unmap().String()
	}
	return host
}

// secure reports whether this visit is encrypted, here or at a trusted proxy.
func (s *Server) secure(r *http.Request) bool {
	return r.TLS != nil || s.https() && r.Header.Get("X-Forwarded-Proto") == "https"
}

func (s *Server) cookieName(r *http.Request) string {
	if s.secure(r) {
		return "__Host-den"
	}
	return "den"
}

func (s *Server) setCookie(w http.ResponseWriter, r *http.Request, name, v string, age int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: v, Path: "/", MaxAge: age, HttpOnly: true, Secure: s.secure(r), SameSite: http.SameSiteStrictMode})
}

func (s *Server) wrap(l level, f handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(s.cookieName(r)); err == nil {
			ses, err := s.Auth.Check(c.Value, r.Header.Get("X-Den-Background") == "")
			if err == nil {
				r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, ses))
			} else if !errors.Is(err, auth.ErrNoSession) {
				reply(w, 500, err)
				return
			}
		}
		ses := session(r)
		var err error
		switch {
		case l >= enrolling && ses == nil:
			err = fail(401, "sign_in", auth.ErrNoSession.Error())
		case l >= member && !ses.User.HasFactor():
			err = fail(403, "add_factor", "add a passkey or an authenticator app first")
		case l >= confirmed && !s.Auth.Confirmed(ses):
			err = fail(403, "confirm", "confirm that it's you")
		case l >= recent && !s.Auth.Recent(ses):
			err = fail(403, "confirm", "confirm that it's you")
		}
		if err != nil {
			reply(w, 0, err)
			return
		}
		v, err := f(w, r)
		if err != nil {
			reply(w, 0, err)
			return
		}
		if v != handled {
			reply(w, 200, v)
		}
	}
}

// handled is what a handler returns when it has written the answer itself.
var handled any = new(int)

func reply(w http.ResponseWriter, status int, v any) {
	if err, ok := v.(error); ok {
		var e *apiError
		var wait auth.WaitError
		var in systems.InputError
		switch {
		case errors.As(err, &e):
		case errors.As(err, &wait):
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.For.Seconds())+1))
			e = &apiError{429, "wait", wait.Error()}
		case errors.Is(err, systems.ErrHTTP):
			e = &apiError{422, "http", err.Error()}
		case errors.Is(err, plugin.ErrUnverified):
			e = &apiError{422, "unverified", err.Error()}
		case errors.As(err, &in):
			e = &apiError{422, "input", in.Error()}
		case errors.Is(err, vault.ErrLocked):
			e = &apiError{403, "locked", err.Error()}
		case errors.Is(err, vault.ErrNoPassphrase):
			e = &apiError{403, "no_passphrase", err.Error()}
		case errors.Is(err, systems.ErrNotFound):
			e = &apiError{404, "not_found", err.Error()}
		case errors.Is(err, auth.ErrDenied), errors.Is(err, auth.ErrPasskey), errors.Is(err, auth.ErrSetupCode), errors.Is(err, vault.ErrPassphrase):
			e = &apiError{403, "denied", err.Error()}
		case errors.Is(err, auth.ErrSetupDone), errors.Is(err, auth.ErrLast), errors.Is(err, auth.ErrNoRP), errors.Is(err, auth.ErrWeak),
			errors.Is(err, vault.ErrWeak), errors.Is(err, vault.ErrHasPassphrase):
			e = &apiError{422, "input", err.Error()}
		default:
			log.Printf("error: %v", err)
			e = &apiError{500, "server", "something went wrong: the container's log has the details"}
		}
		status, v = e.Status, e
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v == nil {
		v = map[string]bool{"ok": true}
	}
	json.NewEncoder(w).Encode(v)
}

func read(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return fail(400, "input", "the request isn't valid")
	}
	return nil
}

// note writes to the audit log. A change that can't be recorded is reported
// in the server log, since by then it has already happened.
func (s *Server) note(r *http.Request, actor, action, target string, err error, detail string) {
	if ses := session(r); actor == "" && ses != nil {
		actor = ses.User.Name
	}
	res := "ok"
	if err != nil {
		res, detail = "failed", err.Error()
	}
	if e := s.Audit.Add(audit.Entry{Actor: actor, IP: s.clientIP(r), Action: action, Target: target, Result: res, Detail: detail}); e != nil {
		log.Printf("audit: could not record %s: %v", action, e)
	}
}

func (s *Server) status(_ http.ResponseWriter, r *http.Request) (any, error) {
	need, err := s.Auth.NeedsSetup()
	if err != nil {
		return nil, err
	}
	out := map[string]any{"needsSetup": need, "signedIn": false, "secure": s.secure(r),
		// Passkeys only work when the page was opened at the configured name.
		"passkeys": s.Auth.PasskeysAvailable() && s.atOrigin(r)}
	// The sign-in page offers a passkey only once there is one.
	some, err := s.Auth.AnyPasskey()
	if err != nil {
		return nil, err
	}
	out["passkeyLogin"] = some && out["passkeys"] == true
	if ses := session(r); ses != nil {
		out["signedIn"], out["name"], out["needsFactor"], out["version"] = true, ses.User.Name, !ses.User.HasFactor(), s.Version
		out["passkeySetup"] = s.Auth.PasskeysAvailable()
	}
	return out, nil
}

func (s *Server) atOrigin(r *http.Request) bool {
	u, err := url.Parse(s.Origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

func (s *Server) begin(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	// A browser that signs in again has closed since the last time, so end the
	// session it had then.
	last := s.cookieName(r) + "-last"
	if c, err := r.Cookie(last); err == nil {
		if err := s.Auth.EndMarked(u, c.Value); err != nil {
			return err
		}
	}
	s.lockOrphan()
	tok, err := s.Auth.StartSession(u, s.clientIP(r), r.UserAgent())
	if err != nil {
		return err
	}
	// Without an age, the browser drops the cookie when it closes.
	s.setCookie(w, r, s.cookieName(r), tok, 0)
	s.setCookie(w, r, last, auth.Mark(tok), int(auth.SessionFor/time.Second))
	return nil
}

// lockOrphan locks the vault when the session that opened it is gone. The
// controller can't see a browser close, only that it signs in again.
func (s *Server) lockOrphan() {
	if id := s.opener.Load(); id != 0 && !s.Auth.Alive(id) {
		s.opener.Store(0)
		s.Vault.Lock()
	}
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Code, Name, Password string }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	u, err := s.Auth.Setup(s.clientIP(r), in.Code, in.Name, in.Password)
	if err != nil {
		var wait auth.WaitError
		if !errors.As(err, &wait) {
			s.note(r, "setup", "Set up the controller", "", err, "")
		}
		if _, known := errors.AsType[*apiError](err); !known && !isKnown(err) {
			return nil, fail(422, "input", err.Error())
		}
		return nil, err
	}
	s.note(r, u.Name, "Set up the controller", "", nil, "")
	return nil, s.begin(w, r, u)
}

func isKnown(err error) bool {
	var wait auth.WaitError
	return errors.As(err, &wait) || errors.Is(err, auth.ErrSetupCode) || errors.Is(err, auth.ErrSetupDone) || errors.Is(err, auth.ErrWeak)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Name, Password, Code string }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	u, err := s.Auth.Login(s.clientIP(r), in.Name, in.Password, in.Code)
	if err != nil {
		// The typed name isn't recorded: people sometimes type a password there.
		if errors.Is(err, auth.ErrDenied) || errors.Is(err, auth.ErrHeld) {
			s.note(r, "unknown", "Sign in", "", err, "")
			err = auth.ErrDenied
		}
		return nil, err
	}
	how := "password and authenticator code"
	if len(strings.TrimSpace(in.Code)) > 7 {
		how = "password and recovery code"
	} else if !u.HasFactor() {
		how = "password only, second factor not set up yet"
	}
	s.note(r, u.Name, "Sign in", "", nil, how)
	return nil, s.begin(w, r, u)
}

func ceremony(id string, opt any, err error) (any, error) {
	return map[string]any{"id": id, "options": opt}, err
}

func (s *Server) passkeyLogin(w http.ResponseWriter, r *http.Request) (any, error) {
	u, err := s.Auth.FinishAssertion(nil, s.clientIP(r), r.URL.Query().Get("id"), r)
	if err != nil {
		if errors.Is(err, auth.ErrPasskey) {
			s.note(r, "unknown", "Sign in", "", err, "")
		}
		return nil, err
	}
	s.note(r, u.Name, "Sign in", "", nil, "passkey")
	return nil, s.begin(w, r, u)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) (any, error) {
	err := s.Auth.EndSession(session(r).ID)
	s.opener.Store(0)
	s.Vault.Lock()
	s.AI.Forget(session(r).ID)
	s.setCookie(w, r, s.cookieName(r), "", -1)
	s.note(r, "", "Sign out", "", err, "")
	return nil, err
}

func (s *Server) confirm(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Password, Code string }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	err := s.Auth.Confirm(session(r), s.clientIP(r), in.Password, in.Code)
	if errors.Is(err, auth.ErrDenied) || errors.Is(err, auth.ErrHeld) {
		s.note(r, "", "Confirm identity", "", err, "")
		return nil, fail(403, "denied", "wrong password or code")
	}
	return nil, err
}

func (s *Server) confirmPasskey(_ http.ResponseWriter, r *http.Request) (any, error) {
	_, err := s.Auth.FinishAssertion(session(r), s.clientIP(r), r.URL.Query().Get("id"), r)
	if errors.Is(err, auth.ErrPasskey) {
		s.note(r, "", "Confirm identity", "", err, "")
	}
	return nil, err
}

func (s *Server) account(_ http.ResponseWriter, r *http.Request) (any, error) {
	ses := session(r)
	keys, err := s.Auth.Passkeys(ses)
	if err != nil {
		return nil, err
	}
	list, err := s.Auth.Sessions(ses)
	if err != nil {
		return nil, err
	}
	left, err := s.Auth.RecoveryLeft(ses)
	return map[string]any{"name": ses.User.Name, "totp": ses.User.HasTOTP(), "passkeys": keys, "sessions": list, "recoveryLeft": left}, err
}

func (s *Server) factorGuard(f handler) handler {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		if ses := session(r); ses.User.HasFactor() && !s.Auth.Recent(ses) {
			return nil, fail(403, "confirm", "confirm that it's you")
		}
		return f(w, r)
	}
}

func (s *Server) totpBegin(_ http.ResponseWriter, r *http.Request) (any, error) {
	secret := auth.NewTOTP()
	label := url.PathEscape("Den Controller:" + session(r).User.Name)
	code, err := qr.Encode("otpauth://totp/"+label+"?secret="+secret+"&issuer=Den%20Controller", qr.M)
	if err != nil {
		return nil, err
	}
	return map[string]string{"secret": secret, "qr": "data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG())}, nil
}

func (s *Server) totpEnable(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Secret, Code string }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	codes, err := s.Auth.EnableTOTP(session(r), in.Secret, in.Code)
	s.lockOrphan()
	if err != nil {
		return nil, fail(422, "input", err.Error())
	}
	s.note(r, "", "Add authenticator app", "", nil, "other devices were signed out")
	return map[string]any{"recovery": codes}, nil
}

func (s *Server) totpDisable(_ http.ResponseWriter, r *http.Request) (any, error) {
	err := s.Auth.DisableTOTP(session(r))
	s.note(r, "", "Remove authenticator app", "", err, "")
	return nil, err
}

func (s *Server) passkeyBegin(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Name string }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	return ceremony(s.Auth.BeginPasskey(session(r), in.Name))
}

func (s *Server) passkeyFinish(_ http.ResponseWriter, r *http.Request) (any, error) {
	codes, err := s.Auth.FinishPasskey(session(r), r.URL.Query().Get("id"), r)
	s.lockOrphan()
	s.note(r, "", "Add passkey", "", err, "other devices were signed out")
	return map[string]any{"recovery": codes}, err
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, fail(404, "not_found", "not found")
	}
	return id, nil
}

func (s *Server) passkeyRemove(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	err = s.Auth.RemovePasskey(session(r), id)
	s.note(r, "", "Remove passkey", "", err, "")
	return nil, err
}

func (s *Server) recovery(_ http.ResponseWriter, r *http.Request) (any, error) {
	codes, err := s.Auth.NewRecoveryCodes(session(r))
	s.note(r, "", "Make new recovery codes", "", err, "the old ones stopped working")
	return map[string]any{"recovery": codes}, err
}

func (s *Server) password(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Password string }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	err := s.Auth.ChangePassword(session(r), in.Password)
	s.lockOrphan()
	s.note(r, "", "Change password", "", err, "other devices were signed out")
	return nil, err
}

func (s *Server) endSession(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	err = s.Auth.EndSession(id)
	s.lockOrphan()
	s.note(r, "", "Sign out a device", "", err, "")
	return nil, err
}

func (s *Server) probe(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ URL string }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	u, err := systems.CleanURL(in.URL)
	if err != nil {
		return nil, systems.InputError{Err: err}
	}
	if strings.HasPrefix(u, "http://") {
		return map[string]any{"url": u}, nil
	}
	c, err := plugin.Probe(r.Context(), u)
	if err != nil {
		return nil, systems.InputError{Err: err}
	}
	return map[string]any{"url": u, "cert": c}, nil
}

func (s *Server) saveSystem(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in systems.Input
	if err := read(r, &in); err != nil {
		return nil, err
	}
	id, action := r.PathValue("id"), "Add system"
	before := ""
	if id != "" {
		action = "Change system"
		old, err := s.Systems.Get(id)
		if err != nil {
			return nil, err
		}
		before = "was " + old.Name + " at " + old.URL
	}
	out, err := s.Systems.Save(r.Context(), id, in)
	if errors.Is(err, plugin.ErrUnverified) || errors.Is(err, systems.ErrHTTP) {
		return nil, err // a question for the owner, not an attempt that failed
	}
	target := strings.TrimSpace(in.Name)
	detail := strings.Join(strings.Fields(in.Kind+" "+out.URL+" "+before), " ")
	if err == nil && !out.Verified {
		detail += ", read-only not verified"
	}
	s.note(r, "", action, target, err, detail)
	return out, err
}

func (s *Server) removeSystem(_ http.ResponseWriter, r *http.Request) (any, error) {
	old, err := s.Systems.Get(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	err = s.Systems.Remove(old.ID)
	s.note(r, "", "Remove system", old.Name, err, old.Kind+" "+old.URL)
	return nil, err
}

func (s *Server) setControl(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Secrets map[string]string }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	sys, err := s.Systems.Get(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	err = s.Systems.SetControl(r.Context(), sys.ID, in.Secrets)
	if errors.Is(err, vault.ErrLocked) || errors.Is(err, vault.ErrNoPassphrase) {
		return nil, err // a question for the owner, not an attempt that failed
	}
	does := "start, stop and restart"
	for _, k := range plugin.Kinds() {
		if k.ID == sys.Kind && k.Control != nil && k.Control.Does != "" {
			does = k.Control.Does
		}
	}
	s.note(r, "", "Turn on controls", sys.Name, err, does)
	return nil, err
}

func (s *Server) dropControl(_ http.ResponseWriter, r *http.Request) (any, error) {
	sys, err := s.Systems.Get(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	err = s.Systems.DropControl(sys.ID)
	s.note(r, "", "Turn off controls", sys.Name, err, "")
	return nil, err
}

func (s *Server) act(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Guest, Action string }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	return nil, s.start(r, r.PathValue("id"), in.Guest, in.Action, "")
}

func (s *Server) vaultPassphrase(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Old, New string }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	st, err := s.Vault.Status()
	if err != nil {
		return nil, err
	}
	if !st.HasPassphrase {
		if err = s.Vault.SetPassphrase(in.New); err == nil {
			s.opener.Store(session(r).ID)
		}
		s.note(r, "", "Set vault passphrase", "", err, "")
		return nil, err
	}
	ok, err := s.Auth.Gate(s.clientIP(r))
	if err != nil {
		return nil, err
	}
	if err = s.Vault.ChangePassphrase(in.Old, in.New); err == nil {
		ok()
	}
	s.note(r, "", "Change vault passphrase", "", err, "")
	return nil, err
}

func (s *Server) vaultUnlock(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Passphrase string }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	ok, err := s.Auth.Gate(s.clientIP(r))
	if err != nil {
		return nil, err
	}
	if err = s.Vault.Unlock(in.Passphrase); err == nil {
		s.opener.Store(session(r).ID)
		ok()
	}
	s.note(r, "", "Unlock vault", "", err, "for a day, or until the browser signs in again")
	return nil, err
}

func (s *Server) vaultLock(_ http.ResponseWriter, r *http.Request) (any, error) {
	s.opener.Store(0)
	s.Vault.Lock()
	for _, f := range s.onLock {
		f()
	}
	s.note(r, "", "Lock vault", "", nil, "")
	return nil, nil
}

func (s *Server) auditList(_ http.ResponseWriter, r *http.Request) (any, error) {
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	return s.Audit.List(before, 100)
}

// web serves the app's files, and index.html for the app's own pages.
func (s *Server) web(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "HEAD" {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if st, err := fs.Stat(s.Web, p); p == "" || err != nil || st.IsDir() {
		if path.Ext(p) != "" {
			http.NotFound(w, r)
			return
		}
		p = "index.html"
	}
	if strings.HasPrefix(p, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeFileFS(w, r, s.Web, p)
}
