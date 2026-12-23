package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/Spacegoose02/den-controller/internal/auth"
)

// Adding a second factor signs other devices out, so a vault that one of them
// opened has to close too.
func TestNewFactorLocksVaultOfOthers(t *testing.T) {
	r := newRig(t)
	_, rec := r.ready()
	owner := r.c
	r.fresh()
	r.want(200, "POST", "/api/login", map[string]string{"name": "Sam", "password": pass, "code": rec[0].(string)})
	r.want(200, "POST", "/api/vault/passphrase", map[string]string{"old": "", "new": "a vault passphrase"})
	r.c = owner
	secret := r.want(200, "POST", "/api/account/totp/begin", nil)["secret"].(string)
	r.want(200, "POST", "/api/account/totp", map[string]string{"secret": secret, "code": code(secret, 0)})
	if r.want(200, "GET", "/api/vault", nil)["unlocked"] == true {
		t.Error("the vault stayed open after its device was signed out")
	}
}

// Chats, terminals and the open vault are kept by session number, so an old
// number must never belong to somebody new.
func TestSessionNumbersAreNotReused(t *testing.T) {
	r := newRig(t)
	_, rec := r.ready()
	id := func() float64 {
		t.Helper()
		l := r.want(200, "GET", "/api/account", nil)["sessions"].([]any)
		if len(l) != 1 {
			t.Fatal(l)
		}
		return l[0].(map[string]any)["id"].(float64)
	}
	old := id()
	r.want(200, "POST", "/api/logout", nil)
	r.want(200, "POST", "/api/login", map[string]string{"name": "Sam", "password": pass, "code": rec[0].(string)})
	if now := id(); now == old || now != float64(int64(now)) || now >= 1<<53 {
		t.Errorf("session %.0f came after %.0f", now, old)
	}
}

// Someone who knows the password could otherwise try codes from many addresses.
func TestCodesAreLimitedForTheAccount(t *testing.T) {
	r := newRig(t)
	_, rec := r.ready()
	r.fresh()
	login := func(ip, pw, c string) int {
		got, _ := r.call("POST", "/api/login", map[string]string{"name": "Sam", "password": pw, "code": c}, func(q *http.Request) { q.Header.Set("X-Forwarded-For", ip) })
		return got
	}
	r.trust("127.0.0.0/8")
	for _, ip := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.3", "192.0.2.4", "192.0.2.5", "192.0.2.6"} {
		if got := login(ip, "wrong password", "123456"); got != 403 {
			t.Fatal(got)
		}
	}
	if got := login("192.0.2.7", pass, rec[0].(string)); got != 200 {
		t.Fatal("wrong passwords from elsewhere locked the owner out:", got)
	}
	r.fresh()
	for _, ip := range []string{"192.0.2.11", "192.0.2.12", "192.0.2.13", "192.0.2.14", "192.0.2.15"} {
		if got := login(ip, pass, "nope"); got != 403 {
			t.Fatal(got)
		}
	}
	// The answer doesn't say that the password was right.
	got, out := r.call("POST", "/api/login", map[string]string{"name": "Sam", "password": pass, "code": rec[1].(string)}, func(q *http.Request) { q.Header.Set("X-Forwarded-For", "192.0.2.16") })
	if got != 403 || out["error"] != auth.ErrDenied.Error() {
		t.Error("a sixth code was tried:", got, out)
	}
	r.later(time.Minute)
	if got := login("192.0.2.17", pass, rec[1].(string)); got != 200 {
		t.Error("the right code after the wait got", got)
	}
}
