package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
)

// shell is a stand-in SSH server. Its shell repeats what is typed, reports new
// sizes, and ends on "x".
func shell(t *testing.T) (port int, install func(string)) {
	t.Helper()
	_, k, _ := ed25519.GenerateKey(rand.Reader)
	host, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	allowed := make(chan string, 1)
	allowed <- ""
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			if string(p) != "ssh-secret" {
				return nil, errors.New("no")
			}
			return nil, nil
		},
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			a := <-allowed
			allowed <- a
			if a == "" || !strings.HasPrefix(a, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))) {
				return nil, errors.New("no")
			}
			return nil, nil
		},
	}
	cfg.AddHostKey(host)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for n := range chans {
					ch, rs, _ := n.Accept()
					go func() {
						for r := range rs {
							r.Reply(true, nil)
							if r.Type == "window-change" {
								io.WriteString(ch, "resized")
							}
							if r.Type == "shell" {
								go func() {
									io.WriteString(ch, "welcome")
									b := make([]byte, 100)
									for {
										n, err := ch.Read(b)
										if err != nil || string(b[:n]) == "x" {
											ch.Close()
											return
										}
										ch.Write(b[:n])
									}
								}()
							}
						}
					}()
				}
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, func(pub string) { <-allowed; allowed <- pub }
}

func (r *rig) attach(id, origin string) (*websocket.Conn, error) {
	h := http.Header{}
	if origin != "" {
		h.Set("Origin", origin)
	}
	ctx, cancel := context.WithTimeout(r.t.Context(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, r.ts.URL+"/api/terminals/"+id, &websocket.DialOptions{HTTPClient: r.c, HTTPHeader: h})
	return ws, err
}

// expect reads until the terminal has shown want.
func expect(t *testing.T, ws *websocket.Conn, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got := ""
	for !strings.Contains(got, want) {
		_, b, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("got %q, want %q: %v", got, want, err)
		}
		got += string(b)
	}
}

// closed waits for the terminal to end and returns the reason the page gets.
func closed(t *testing.T, ws *websocket.Conn) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for {
		if _, _, err := ws.Read(ctx); err != nil {
			var e websocket.CloseError
			if !errors.As(err, &e) {
				t.Fatalf("closed without a reason: %v", err)
			}
			return e.Reason
		}
	}
}

func TestTerminal(t *testing.T) {
	r := newRig(t)
	r.ready()
	port, install := shell(t)
	key := r.want(200, "POST", "/api/connections/scan", map[string]any{"host": "127.0.0.1", "port": port})["key"].(string)
	conn := func(more map[string]any) map[string]any {
		in := map[string]any{"kind": "ssh", "name": "Tower", "host": "127.0.0.1", "port": port, "user": "root", "hostKey": key}
		for k, v := range more {
			in[k] = v
		}
		return in
	}
	pw := conn(map[string]any{"password": "ssh-secret"})
	if out := r.want(403, "POST", "/api/connections", pw); out["code"] != "no_passphrase" {
		t.Errorf("saved without a vault: %v", out)
	}
	unlock := map[string]string{"passphrase": "a vault passphrase"}
	r.want(200, "POST", "/api/vault/passphrase", map[string]string{"old": "", "new": "a vault passphrase"})
	r.want(422, "POST", "/api/connections", conn(map[string]any{"password": "wrong"}))
	r.want(422, "POST", "/api/connections", conn(map[string]any{"password": "ssh-secret", "key": "both"}))
	r.want(422, "POST", "/api/connections", conn(map[string]any{"password": "ssh-secret", "hostKey": ""}))
	saved := r.want(200, "POST", "/api/connections", pw)
	id := saved["id"].(string)

	// A key made here works once its public half is on the server.
	made := r.want(200, "POST", "/api/connections/key", nil)
	keyed := conn(map[string]any{"name": "Keyed", "made": made["id"]})
	r.want(422, "POST", "/api/connections", keyed)
	install(made["public"].(string))
	r.want(200, "POST", "/api/connections", keyed)
	r.want(422, "POST", "/api/connections", keyed) // each key is for one connection

	// Nothing the API returns has a credential in it.
	if _, out := r.call("GET", "/api/connections", nil); strings.Contains(out["raw"].(string), "secret") || strings.Contains(out["raw"].(string), "PRIVATE") {
		t.Errorf("a credential came back: %v", out)
	}

	at := "/api/connections/" + id + "/terminal"
	size := map[string]int{"cols": 80, "rows": 24}
	open := func() string { t.Helper(); return r.want(200, "POST", at, size)["id"].(string) }
	r.want(200, "POST", "/api/vault/lock", nil)
	if out := r.want(403, "POST", at, size); out["code"] != "locked" {
		t.Errorf("got %v", out)
	}
	r.want(200, "POST", "/api/vault/unlock", unlock)

	// Only our own page, and only once.
	term := open()
	for _, o := range []string{"", "https://evil.example.com", "null"} {
		if _, err := r.attach(term, o); err == nil {
			t.Fatalf("attached from origin %q", o)
		}
		if o != "" {
			term = open() // a refused page uses the terminal up
		}
	}
	ws, err := r.attach(term, r.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.attach(term, r.ts.URL); err == nil {
		t.Error("attached twice")
	}
	expect(t, ws, "welcome")
	ws.Write(t.Context(), websocket.MessageBinary, []byte("hello"))
	expect(t, ws, "hello")
	ws.Write(t.Context(), websocket.MessageText, []byte(`{"cols":100,"rows":30}`))
	expect(t, ws, "resized")
	ws.Write(t.Context(), websocket.MessageBinary, []byte("x"))
	if why := closed(t, ws); why != "the shell ended" {
		t.Errorf("ended: %s", why)
	}

	// Without the sign-in that opened it, a terminal's ID is useless.
	term = open()
	r.want(200, "POST", "/api/logout", nil)
	r.fresh()
	if _, err := r.attach(term, r.ts.URL); err == nil {
		t.Error("attached without a sign-in")
	}
}

// Each way of losing the right to a terminal ends the ones that are open.
func TestTerminalEnds(t *testing.T) {
	r := newRig(t)
	r.ready()
	port, _ := shell(t)
	key := r.want(200, "POST", "/api/connections/scan", map[string]any{"host": "127.0.0.1", "port": port})["key"]
	r.want(200, "POST", "/api/vault/passphrase", map[string]string{"old": "", "new": "a vault passphrase"})
	in := map[string]any{"kind": "ssh", "name": "Tower", "host": "127.0.0.1", "port": port, "user": "root", "hostKey": key, "password": "ssh-secret"}
	id := r.want(200, "POST", "/api/connections", in)["id"].(string)
	open := func() *websocket.Conn {
		t.Helper()
		ws, err := r.attach(r.want(200, "POST", "/api/connections/"+id+"/terminal", map[string]int{"cols": 80, "rows": 24})["id"].(string), r.ts.URL)
		if err != nil {
			t.Fatal(err)
		}
		expect(t, ws, "welcome")
		return ws
	}
	is := func(ws *websocket.Conn, want string) {
		t.Helper()
		if got := closed(t, ws); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	ws := open()
	r.want(200, "POST", "/api/vault/lock", nil)
	is(ws, "the vault was locked")
	r.want(200, "POST", "/api/vault/unlock", map[string]string{"passphrase": "a vault passphrase"})

	var many []*websocket.Conn
	for range 8 {
		many = append(many, open())
	}
	r.want(422, "POST", "/api/connections/"+id+"/terminal", map[string]int{"cols": 80, "rows": 24})
	r.want(200, "DELETE", "/api/connections/"+id, nil)
	for _, ws := range many {
		is(ws, "the connection was removed")
	}

	id = r.want(200, "POST", "/api/connections", in)["id"].(string)
	ws = open()
	r.want(200, "POST", "/api/logout", nil)
	is(ws, "you were signed out")

	list, err := r.s.Audit.List(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	for _, e := range list {
		n[e.Action]++
		if strings.Contains(e.Detail+e.Target, "secret") {
			t.Errorf("a credential is in the log: %+v", e)
		}
	}
	if n["Open terminal"] != 11 || n["Close terminal"] < 9 {
		t.Errorf("log: %v", n)
	}
}

// slow takes longer to read than the server allows for a whole request.
type slow struct{ left int }

func (s *slow) Read(p []byte) (int, error) {
	if s.left == 0 {
		return 0, io.EOF
	}
	time.Sleep(50 * time.Millisecond)
	s.left--
	return copy(p, "piece"), nil
}

func TestSlowDownload(t *testing.T) {
	done := make(chan error, 1)
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := send(w, &slow{20})
		done <- errors.Join(err, r.Context().Err())
	}))
	ts.Config.ReadTimeout, ts.Config.WriteTimeout = 200*time.Millisecond, 300*time.Millisecond
	ts.Start()
	defer ts.Close()
	res, err := http.Get(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if e := <-done; e != nil || err != nil || len(b) != 100 {
		t.Errorf("got %d bytes, %v, %v", len(b), err, e)
	}
}
