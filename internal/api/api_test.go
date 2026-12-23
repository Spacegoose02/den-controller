package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Spacegoose02/den-controller/internal/assistant"
	"github.com/Spacegoose02/den-controller/internal/audit"
	"github.com/Spacegoose02/den-controller/internal/auth"
	"github.com/Spacegoose02/den-controller/internal/db"
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

const pass = "a good long password"

type rig struct {
	t  *testing.T
	s  *Server
	ts *httptest.Server
	c  *http.Client
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "den.db"))
	if err != nil {
		t.Fatal(err)
	}
	v, err := vault.Open(d, filepath.Join(t.TempDir(), "k"), dir)
	if err != nil {
		t.Fatal(err)
	}
	al, _ := audit.New(d, "")
	a, err := auth.New(d, v, "", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	m, err := systems.New(ctx, d, v)
	if err != nil {
		t.Fatal(err)
	}
	ai, err := assistant.New(ctx, d, v, m, al)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Ctx: ctx, DB: d, Auth: a, Vault: v, Audit: al, Systems: m, AI: ai, Web: fstest.MapFS{"index.html": {Data: []byte("<!doctype html>app")}}}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() { ts.Close(); cancel(); d.Close() })
	r := &rig{t: t, s: s, ts: ts}
	r.fresh()
	return r
}

// fresh forgets the cookies, like opening another browser.
func (r *rig) fresh() {
	jar, _ := cookiejar.New(nil)
	r.c = &http.Client{Jar: jar}
}

func (r *rig) call(method, path string, body any, edit ...func(*http.Request)) (int, map[string]any) {
	r.t.Helper()
	b, _ := json.Marshal(body)
	q, _ := http.NewRequest(method, r.ts.URL+path, bytes.NewReader(b))
	q.Header.Set("X-Den", "1")
	for _, f := range edit {
		f(q)
	}
	res, err := r.c.Do(q)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out map[string]any
	json.Unmarshal(raw, &out)
	if out == nil {
		out = map[string]any{"raw": string(raw)}
	}
	return res.StatusCode, out
}

func (r *rig) want(status int, method, path string, body any, edit ...func(*http.Request)) map[string]any {
	r.t.Helper()
	got, out := r.call(method, path, body, edit...)
	if got != status {
		r.t.Fatalf("%s %s: got %d, want %d: %v", method, path, got, status, out)
	}
	return out
}

// trust makes these addresses proxies that name the visitor.
func (r *rig) trust(nets ...string) {
	for _, n := range nets {
		r.s.Proxies = append(r.s.Proxies, netip.MustParsePrefix(n))
	}
}

func (r *rig) later(d time.Duration) {
	r.s.Auth.SetClock(func() time.Time { return time.Now().Add(d) })
}

func code(secret string, offset int64) string {
	k, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	var c [8]byte
	binary.BigEndian.PutUint64(c[:], uint64(time.Now().Unix()/30+offset))
	h := hmac.New(sha1.New, k)
	h.Write(c[:])
	s := h.Sum(nil)
	o := s[19] & 0xf
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(s[o:])&0x7fffffff)%1_000_000)
}

// ready sets up the account with an authenticator and returns its secret and
// the recovery codes.
func (r *rig) ready() (secret string, recovery []any) {
	r.t.Helper()
	r.want(200, "POST", "/api/setup", map[string]string{"code": r.s.Auth.SetupCode(), "name": "Sam", "password": pass})
	secret = r.want(200, "POST", "/api/account/totp/begin", nil)["secret"].(string)
	// Using the previous step's code leaves the current one free for the test.
	out := r.want(200, "POST", "/api/account/totp", map[string]string{"secret": secret, "code": code(secret, -1)})
	return secret, out["recovery"].([]any)
}

func TestSetup(t *testing.T) {
	r := newRig(t)
	setup := func(want int, code, pw string) {
		t.Helper()
		r.want(want, "POST", "/api/setup", map[string]string{"code": code, "name": "Sam", "password": pw})
	}
	c := r.s.Auth.SetupCode()
	setup(403, "wrong", pass)
	setup(422, c, "short")
	setup(200, c, pass)
	// Until a second factor exists, nothing else opens.
	if out := r.want(403, "GET", "/api/systems", nil); out["code"] != "add_factor" {
		t.Errorf("got %v", out)
	}
	setup(422, c, pass)
	setup(422, "", pass)
}

func TestLogin(t *testing.T) {
	r := newRig(t)
	sec, rec := r.ready()
	if len(rec) != 10 {
		t.Fatalf("%d recovery codes", len(rec))
	}
	r.want(200, "GET", "/api/systems", nil)
	r.fresh()
	login := func(want int, pw, c string) {
		t.Helper()
		r.want(want, "POST", "/api/login", map[string]string{"name": "Sam", "password": pw, "code": c})
	}
	login(403, pass, "")
	now := code(sec, 0)
	login(403, "wrong password", now)
	login(200, pass, now)
	r.fresh()
	login(403, pass, now) // each code works once
	login(200, pass, rec[0].(string))
	r.fresh()
	login(403, pass, rec[0].(string))
}

func TestLoginThrottle(t *testing.T) {
	r := newRig(t)
	_, rec := r.ready()
	r.fresh()
	last := 0
	for range 6 {
		last, _ = r.call("POST", "/api/login", map[string]string{"name": "Sam", "password": "nope", "code": "123456"})
	}
	if last != 429 {
		t.Errorf("sixth wrong try got %d", last)
	}
	if got, _ := r.call("POST", "/api/login", map[string]string{"name": "Sam", "password": pass, "code": rec[0].(string)}); got != 429 {
		t.Errorf("the right password during the wait got %d", got)
	}
}

func TestEveryRouteNeedsSignIn(t *testing.T) {
	r := newRig(t)
	r.ready()
	r.fresh()
	if len(r.s.routes) < 30 {
		t.Fatalf("only %d routes", len(r.s.routes))
	}
	for x, l := range r.s.routes {
		if l == open {
			// Everything here can be reached by anyone on the network.
			if !strings.HasPrefix(x, "POST /api/login") && x != "GET /api/status" && x != "POST /api/setup" {
				t.Errorf("%s needs no sign-in", x)
			}
			continue
		}
		x = strings.NewReplacer("{", "", "}", "").Replace(x)
		m, p, _ := strings.Cut(x, " ")
		if got, _ := r.call(m, p, nil); got != 401 {
			t.Errorf("%s: got %d", x, got)
		}
	}
}

func TestOldConfirmationIsNotEnough(t *testing.T) {
	r := newRig(t)
	_, rec := r.ready()
	probe := map[string]string{"url": "http://192.0.2.1"}
	r.want(200, "POST", "/api/probe", probe)
	r.later(auth.RecentFor + time.Second)
	r.want(200, "POST", "/api/probe", probe) // signing in is enough for a day
	for _, x := range []string{"DELETE /api/account/totp", "DELETE /api/account/passkeys/1", "POST /api/account/recovery", "POST /api/account/password",
		"POST /api/account/totp/begin", "POST /api/account/totp", "POST /api/account/passkeys/begin", "POST /api/account/passkeys/finish"} {
		m, p, _ := strings.Cut(x, " ")
		if got, out := r.call(m, p, nil); got != 403 || out["code"] != "confirm" {
			t.Errorf("%s: got %d %v", x, got, out)
		}
	}
	r.want(403, "POST", "/api/confirm", map[string]string{"password": pass, "code": "nope"})
	r.want(200, "POST", "/api/confirm", map[string]string{"password": pass, "code": rec[1].(string)})
	r.want(200, "POST", "/api/account/recovery", nil)
}

func TestSignedInForADay(t *testing.T) {
	r := newRig(t)
	r.ready()
	r.later(23 * time.Hour) // without any use
	r.want(200, "GET", "/api/systems", nil)
	r.later(25 * time.Hour)
	r.want(401, "GET", "/api/systems", nil)
}

// The cookie has no age, so it goes when the browser closes. The vault then
// locks when that browser signs in again, but not when another device does.
func TestVaultLocksAfterBrowserCloses(t *testing.T) {
	r := newRig(t)
	_, rec := r.ready()
	open := func() bool { return r.want(200, "GET", "/api/vault", nil)["unlocked"] == true }
	agent := func(a string) func(*http.Request) { return func(q *http.Request) { q.Header.Set("User-Agent", a) } }
	// closed drops the cookies that a browser drops when it closes.
	closed := func() {
		t.Helper()
		u, _ := url.Parse(r.ts.URL)
		var kept []*http.Cookie
		for _, c := range r.c.Jar.Cookies(u) {
			if strings.HasSuffix(c.Name, "-last") {
				kept = append(kept, c)
			}
		}
		if len(kept) != 1 {
			t.Fatalf("kept %v", kept)
		}
		r.fresh()
		r.c.Jar.SetCookies(u, kept)
		r.want(401, "GET", "/api/systems", nil)
	}
	n := 1
	signIn := func(a string) {
		t.Helper()
		r.want(200, "POST", "/api/login", map[string]string{"name": "Sam", "password": pass, "code": rec[n].(string)}, agent(a))
		n++
	}
	r.fresh()
	signIn("computer")
	r.want(200, "POST", "/api/vault/passphrase", map[string]string{"old": "", "new": "a vault passphrase"})
	computer := r.c
	r.fresh()
	signIn("phone")
	if !open() {
		t.Error("signing in on another device locked the vault")
	}
	phone := r.c
	r.c = computer
	closed()
	signIn("computer")
	if open() {
		t.Error("the vault stayed open after the browser closed")
	}
	again := r.c
	r.c = computer
	r.want(401, "GET", "/api/systems", nil)

	// Signing out the device that opened it from another one locks it too.
	r.c = phone
	r.want(200, "POST", "/api/vault/unlock", map[string]string{"passphrase": "a vault passphrase"})
	r.c = again
	for _, s := range r.want(200, "GET", "/api/account", nil)["sessions"].([]any) {
		if x := s.(map[string]any); x["agent"] == "phone" {
			r.want(200, "DELETE", fmt.Sprintf("/api/account/sessions/%.0f", x["id"]), nil)
		}
	}
	if open() {
		t.Error("the vault stayed open after its device was signed out")
	}
}

func TestSessionCookieHasNoAge(t *testing.T) {
	r := newRig(t)
	w := httptest.NewRecorder()
	r.s.setCookie(w, httptest.NewRequest("GET", "/", nil), "den", "x", 0)
	if c := w.Result().Cookies()[0]; c.MaxAge != 0 || !c.Expires.IsZero() || !c.HttpOnly {
		t.Errorf("%+v", c)
	}
}

func TestLongSessionEnds(t *testing.T) {
	r := newRig(t)
	r.ready()
	for d := time.Duration(0); d < auth.SessionFor; d += 20 * time.Minute {
		r.later(d)
		r.want(200, "GET", "/api/systems", nil)
	}
	r.later(auth.SessionFor + time.Minute)
	r.want(401, "GET", "/api/systems", nil)
}

func TestRequestsFromOtherSites(t *testing.T) {
	r := newRig(t)
	r.ready()
	r.want(403, "POST", "/api/vault/lock", nil, func(q *http.Request) { q.Header.Del("X-Den") })
	r.want(403, "POST", "/api/vault/lock", nil, func(q *http.Request) { q.Header.Set("Origin", "https://evil.example") })
	r.want(403, "POST", "/api/vault/lock", nil, func(q *http.Request) { q.Header.Set("Sec-Fetch-Site", "cross-site") })
	r.want(421, "GET", "/api/status", nil, func(q *http.Request) { q.Host = "evil.example" })
	r.want(200, "POST", "/api/vault/lock", nil)
}

func TestClientIP(t *testing.T) {
	s := &Server{Proxies: []netip.Prefix{netip.MustParsePrefix("172.17.0.1/32")}}
	for _, x := range []struct{ remote, fwd, want string }{
		{"192.0.2.9:1", "198.51.100.1", "192.0.2.9"}, // not a trusted proxy
		{"172.17.0.1:1", "198.51.100.1, 192.0.2.5", "192.0.2.5"},
		{"172.17.0.1:1", "", "172.17.0.1"},
		{"172.17.0.1:1", "junk", "172.17.0.1"},
	} {
		q := httptest.NewRequest("GET", "/", nil)
		q.RemoteAddr = x.remote
		q.Header.Set("X-Forwarded-For", x.fwd)
		if got := s.clientIP(q); got != x.want {
			t.Errorf("%+v: got %s", x, got)
		}
	}
}

// pve is a stand-in Proxmox server; perms decides what the token may do.
func pve(t *testing.T, perms string, tls bool) *httptest.Server {
	h := http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Header.Get("Authorization") != "PVEAPIToken=den@pve!c=tok-secret" {
			w.WriteHeader(401)
			return
		}
		switch q.URL.Path {
		case "/api2/json/access/permissions":
			fmt.Fprintf(w, `{"data":{"/":{%s}}}`, perms)
		case "/api2/json/version":
			io.WriteString(w, `{"data":{"version":"9.2.1"}}`)
		case "/api2/json/cluster/resources":
			io.WriteString(w, `{"data":[{"type":"node","node":"n1","status":"online","cpu":0.25,"maxcpu":8,"mem":50,"maxmem":100,"uptime":60},
				{"type":"qemu","vmid":100,"name":"web","node":"n1","status":"running"},{"type":"qemu","vmid":9,"name":"tpl","node":"n1","status":"stopped","template":1},
				{"type":"storage","storage":"local","node":"n1","status":"available","disk":96,"maxdisk":100}]}`)
		default:
			w.WriteHeader(404)
		}
	})
	s := httptest.NewUnstartedServer(h)
	if tls {
		s.StartTLS()
	} else {
		s.Start()
	}
	t.Cleanup(s.Close)
	return s
}

func TestSystems(t *testing.T) {
	r := newRig(t)
	r.ready()
	good := pve(t, `"VM.Audit":1,"Sys.Audit":1`, true)
	strong := pve(t, `"VM.Audit":1,"VM.PowerMgmt":1`, false)
	in := func(url, pin string) map[string]any {
		return map[string]any{"kind": "proxmox", "name": "Lab", "url": url, "pin": pin, "secrets": map[string]string{"tokenId": "den@pve!c", "token": "tok-secret"}}
	}
	x := in(strong.URL, "")
	if out := r.want(422, "POST", "/api/systems", x); out["code"] != "http" {
		t.Errorf("plain http: %v", out)
	}
	// A credential that can change things is refused.
	x["allowHttp"] = true
	if out := r.want(422, "POST", "/api/systems", x); !strings.Contains(out["error"].(string), "needs the read-only one") {
		t.Errorf("powerful token: %v", out)
	}
	// An unknown certificate is refused until it is pinned.
	r.want(422, "POST", "/api/systems", in(good.URL, ""))
	cert := r.want(200, "POST", "/api/probe", map[string]string{"url": good.URL})["cert"].(map[string]any)
	if cert["trusted"] != false {
		t.Error("a self-signed certificate counts as trusted")
	}
	pin := cert["fingerprint"].(string)
	r.want(422, "POST", "/api/systems", in(good.URL, strings.Repeat("ab", 32)))
	out := r.want(200, "POST", "/api/systems", in(good.URL, pin))
	if out["verified"] != true || strings.Contains(fmt.Sprint(out), "tok-secret") {
		t.Errorf("saved system: %v", out)
	}
	id := out["id"].(string)

	var st map[string]any
	for range 100 {
		st = r.want(200, "GET", "/api/systems/"+id, nil)["status"].(map[string]any)
		if st["state"] != "checking" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if s := fmt.Sprint(st); st["state"] != "bad" || !strings.Contains(s, "Storage local on n1 is 96% full") || !strings.Contains(s, "1 of 1 guests running") {
		t.Errorf("status: %v", st)
	}

	// The stored secret must not follow the system to a new address.
	moved := in(strong.URL, "")
	moved["secrets"], moved["allowHttp"] = map[string]string{}, true
	if out := r.want(422, "PUT", "/api/systems/"+id, moved); !strings.Contains(out["error"].(string), "enter the credential again") {
		t.Errorf("moved: %v", out)
	}
	renamed := in(good.URL, pin)
	renamed["name"], renamed["secrets"] = "Lab 2", map[string]string{}
	r.want(200, "PUT", "/api/systems/"+id, renamed)
	r.want(200, "DELETE", "/api/systems/"+id, nil)
	r.want(404, "GET", "/api/systems/"+id, nil)

	_, log := r.call("GET", "/api/audit", nil)
	for _, w := range []string{"Add system", "Change system", "Remove system"} {
		if !strings.Contains(log["raw"].(string), w) {
			t.Errorf("the audit log lacks %q", w)
		}
	}
	if s := log["raw"].(string); strings.Contains(s, "tok-secret") || strings.Contains(s, pass) {
		t.Error("the audit log contains a secret")
	}
}
