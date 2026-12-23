package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"den.example.com":                     "https://den.example.com",
		" https://Den.Example.com/#/updates ": "https://den.example.com",
		"https://den.example.com:443/":        "https://den.example.com",
		"192.168.1.10:8430":                   "https://192.168.1.10:8430",
		"https://[2001:db8::1]:8430":          "https://[2001:db8::1]:8430",
		"http://localhost:8420":               "http://localhost:8420",
		"http://127.0.0.1:8420":               "http://127.0.0.1:8420",
	} {
		if got, err := normalize(in); err != nil || got != want {
			t.Errorf("normalize(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "http://den.example.com", "ftp://den.example.com", "javascript:alert(1)", "https://", "https://me:pw@den.example.com", "den example.com", "--app=x y"} {
		if got, err := normalize(in); err == nil {
			t.Errorf("normalize(%q) = %q, want an error", in, got)
		}
	}
}

func TestProbe(t *testing.T) {
	status, body := 200, `{"needsSetup":false,"passkeys":true}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status" {
			t.Errorf("asked for %s", r.URL.Path)
		}
		if status == 302 {
			w.Header().Set("Location", "/login")
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	defer srv.Close()
	trust := srv.Client().Transport.(*http.Transport).TLSClientConfig
	check := func(tc *tls.Config, url, want string) {
		t.Helper()
		if got := probe(context.Background(), tc, url); got.State != want || (want != "ok" && got.Message == "") {
			t.Errorf("%d %q: got %+v, want %s", status, body, got, want)
		}
	}
	check(trust, srv.URL, "ok")
	if !probe(context.Background(), trust, srv.URL).Passkeys {
		t.Error("passkeys not reported")
	}
	check(nil, srv.URL, "cert")
	for code, want := range map[int]string{302: "other", 403: "refused", 421: "refused", 404: "other", 502: "offline"} {
		status = code
		check(trust, srv.URL, want)
	}
	status, body = 200, "<html>a router</html>"
	check(trust, srv.URL, "other")
	body = "{}"
	check(trust, srv.URL, "other")

	plain := httptest.NewServer(http.NotFoundHandler())
	check(nil, strings.Replace(plain.URL, "http:", "https:", 1), "other")
	plain.Close()
	check(nil, plain.URL, "offline")
}

func TestPage(t *testing.T) {
	den := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"needsSetup":true}`) }))
	defer den.Close()
	var opened []string
	p := &page{file: filepath.Join(t.TempDir(), "sub", "app.json"), base: "/secret", left: make(chan struct{}, 1),
		open: func(u string) (bool, error) { opened = append(opened, u); return true, nil }}
	srv := httptest.NewServer(p.handler())
	defer srv.Close()
	p.host = strings.TrimPrefix(srv.URL, "http://")

	do := func(method, path, host, kind, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if host != "" {
			req.Host = host
		}
		if kind != "" {
			req.Header.Set("Content-Type", kind)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	if c, b := do("GET", "/secret/", "", "", ""); c != 200 || !strings.Contains(b, "page.js") {
		t.Errorf("page: %d %s", c, b)
	}
	if c, _ := do("GET", "/state", "", "", ""); c != 404 {
		t.Errorf("without the secret path: %d", c)
	}
	if c, _ := do("GET", "/secret/state", "evil.example.com", "", ""); c != 421 {
		t.Errorf("another host name: %d", c)
	}
	good := `{"address":"` + den.URL + `"}`
	// A form on another site can only send types like this one.
	if c, _ := do("POST", "/secret/connect", "", "text/plain", good); c != 400 {
		t.Errorf("wrong content type: %d", c)
	}
	state := func(body string) string {
		c, b := do("POST", "/secret/connect", "", "application/json", body)
		var r result
		if err := json.Unmarshal([]byte(b), &r); c != 200 || err != nil {
			t.Fatalf("connect: %d %s", c, b)
		}
		return r.State
	}
	if s := state(`{"address":"http://127.0.0.1:1"}`); s != "offline" || len(opened) != 0 {
		t.Errorf("nothing there: %s, opened %v", s, opened)
	}
	if s := state(`{"address":"http://den.example.com","anyway":true}`); s != "error" || len(opened) != 0 {
		t.Errorf("plain http: %s, opened %v", s, opened)
	}
	if s := state(good); s != "ok" || len(opened) != 1 || opened[0] != den.URL {
		t.Errorf("connect: %s, opened %v", s, opened)
	}
	if c, err := loadConfig(p.file); err != nil || c.Address != den.URL {
		t.Errorf("saved %+v, %v", c, err)
	}
	if s := state(`{"address":"127.0.0.1:1","anyway":true}`); s != "ok" || len(opened) != 2 {
		t.Errorf("anyway: %s, opened %v", s, opened)
	}
}

func TestAlive(t *testing.T) {
	p := &page{base: "/s", left: make(chan struct{}, 1)}
	srv := httptest.NewServer(p.handler())
	defer srv.Close()
	p.host = strings.TrimPrefix(srv.URL, "http://")
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/s/alive", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	res.Body.Close()
	select {
	case <-p.left:
	case <-time.After(5 * time.Second):
		t.Fatal("closing the window went unnoticed")
	}
}
