package sshx

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func newKey(t *testing.T, passphrase string) (ssh.Signer, string) {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b, err := ssh.MarshalPrivateKey(k, "")
	if passphrase != "" {
		b, err = ssh.MarshalPrivateKeyWithPassphrase(k, "", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return s, string(pem.EncodeToMemory(b))
}

// server is a small SSH server that counts the logins tried on it.
type server struct {
	port   int
	host   ssh.Signer
	logins atomic.Int32
}

func serve(t *testing.T, user ssh.Signer, questions bool) *server {
	t.Helper()
	host, _ := newKey(t, "")
	s := &server{host: host}
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			s.logins.Add(1)
			if string(k.Marshal()) == string(user.PublicKey().Marshal()) {
				return nil, nil
			}
			return nil, errors.New("no")
		},
	}
	check := func(p string) error {
		s.logins.Add(1)
		if p != "secret" {
			return errors.New("no")
		}
		return nil
	}
	if questions {
		cfg.KeyboardInteractiveCallback = func(_ ssh.ConnMetadata, ask ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			a, err := ask("", "", []string{"Password: "}, []bool{false})
			if err != nil || len(a) != 1 {
				return nil, errors.New("no answer")
			}
			return nil, check(a[0])
		}
	} else {
		cfg.PasswordCallback = func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) { return nil, check(string(p)) }
	}
	cfg.AddHostKey(host)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	s.port = l.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go handle(c, cfg)
		}
	}()
	return s
}

func handle(c net.Conn, cfg *ssh.ServerConfig) {
	defer c.Close()
	_, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for n := range chans {
		ch, rs, err := n.Accept()
		if err != nil {
			return
		}
		go func() {
			for r := range rs {
				var in struct{ Command string }
				ssh.Unmarshal(r.Payload, &in)
				exit := func(code uint32) {
					ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{code}))
					ch.Close()
				}
				switch {
				case r.Type != "exec" || in.Command == "refused":
					r.Reply(false, nil)
				case in.Command == "poweroff":
					r.Reply(true, nil)
					time.Sleep(20 * time.Millisecond)
					c.Close()
				case in.Command == "poweroff at once":
					c.Close()
				case in.Command == "sleep":
					r.Reply(true, nil)
				case in.Command == "loud":
					r.Reply(true, nil)
					io.WriteString(ch, strings.Repeat("x", MaxOutput+5000))
					exit(0)
				default:
					r.Reply(true, nil)
					io.WriteString(ch, "out")
					io.WriteString(ch.Stderr(), "err")
					exit(3)
				}
			}
		}()
	}
}

func (s *server) login() Login {
	return Login{Host: "127.0.0.1", Port: s.port, User: "root", HostKey: describe(s.host.PublicKey()).Key}
}

func TestLogin(t *testing.T) {
	ctx := t.Context()
	user, key := newKey(t, "")
	_, other := newKey(t, "")
	s := serve(t, user, false)
	try := func(want error, edit func(*Login)) {
		t.Helper()
		l := s.login()
		edit(&l)
		c, err := Dial(ctx, l)
		if c != nil {
			c.Close()
		}
		if !errors.Is(err, want) {
			t.Errorf("got %v, want %v", err, want)
		}
	}
	try(nil, func(l *Login) { l.Key = strings.ReplaceAll(key, "\n", "\r\n") })
	try(nil, func(l *Login) { l.Password = "secret" })
	try(ErrLogin, func(l *Login) { l.Key = other })
	try(ErrLogin, func(l *Login) { l.Password = "wrong" })
	try(ErrKey, func(l *Login) { l.Key = "nonsense" })

	locked, sealed := newKey(t, "open")
	s = serve(t, locked, true)
	try(nil, func(l *Login) { l.Key, l.Passphrase = sealed, "open" })
	try(ErrPassphrase, func(l *Login) { l.Key = sealed })
	try(ErrPassphrase, func(l *Login) { l.Key, l.Passphrase = sealed, "wrong" })
	try(nil, func(l *Login) { l.Password = "secret" }) // asked as a question
	try(ErrLogin, func(l *Login) { l.Password = "wrong" })
}

func TestHostKey(t *testing.T) {
	ctx := t.Context()
	user, key := newKey(t, "")
	s := serve(t, user, false)
	got, err := Scan(ctx, "127.0.0.1", s.port)
	if err != nil || got != describe(s.host.PublicKey()) {
		t.Fatalf("scan: %v %v", got, err)
	}
	if s.logins.Load() != 0 {
		t.Error("scanning tried to sign in")
	}

	// A server with another key, of the same kind or not, never sees a login.
	stranger, _ := newKey(t, "")
	ecdsa := "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBGsX0fLhLEJH+Lzm5WOkQPJ3A32BLeszoPShOUXYmMKWT+NC4v4af5uO5+tKfA+eFivOM1drMV7Oy7ZAaDe/UfU="
	for _, pin := range []string{describe(stranger.PublicKey()).Key, ecdsa} {
		for _, l := range []Login{{Key: key}, {Password: "secret"}} {
			l.Host, l.Port, l.User, l.HostKey = "127.0.0.1", s.port, "root", pin
			_, err := Dial(ctx, l)
			var changed *HostKeyError
			if !errors.As(err, &changed) || changed.Got != got.Fingerprint {
				t.Errorf("got %v, want a host key error", err)
			}
		}
	}
	l := s.login()
	l.Password = "secret"
	for _, bad := range []string{"", "nonsense", `command="x" ` + got.Key} {
		l.HostKey = bad
		if _, err := Dial(ctx, l); err == nil {
			t.Errorf("connected with host key %q", bad)
		}
	}
	if s.logins.Load() != 0 {
		t.Error("a credential was sent to a server that isn't trusted")
	}
}

func TestRun(t *testing.T) {
	user, key := newKey(t, "")
	s := serve(t, user, false)
	dial := func() *Client {
		t.Helper()
		l := s.login()
		l.Key = key
		c, err := Dial(t.Context(), l)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	c := dial()
	r, err := c.Run(t.Context(), "fail")
	if err != nil || r != (Result{Stdout: "out", Stderr: "err", Exit: 3}) {
		t.Errorf("got %+v %v", r, err)
	}
	if r, err := c.Run(t.Context(), "loud"); err != nil || !r.Truncated || len(r.Stdout) != MaxOutput {
		t.Errorf("loud: %d bytes, truncated %v, %v", len(r.Stdout), r.Truncated, err)
	}
	if _, err := c.Run(t.Context(), "refused"); err == nil || errors.Is(err, ErrDropped) {
		t.Errorf("refused: %v", err)
	}
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Run(short, "sleep"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("sleep: %v", err)
	}
	for _, cmd := range []string{"poweroff", "poweroff at once"} {
		if _, err := dial().Run(t.Context(), cmd); !errors.Is(err, ErrDropped) {
			t.Errorf("%s: %v", cmd, err)
		}
	}
}

// A server that accepts the connection and then says nothing must not hang.
func TestSilentServer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := Scan(ctx, "127.0.0.1", l.Addr().(*net.TCPAddr).Port); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
}
