// Package sshx connects to servers over SSH. It only talks to a server whose
// host key the caller already trusts, and only uses the credential it is given.
package sshx

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	// connectFor limits connecting and signing in together.
	connectFor = 20 * time.Second
	// MaxOutput is how much of stdout, and of stderr, Run keeps.
	MaxOutput = 1 << 20
)

var (
	ErrLogin      = errors.New("the server refused the login: check the user name and the credential")
	ErrKey        = errors.New("this isn't a private key the controller can read: paste the whole file, including the BEGIN and END lines")
	ErrPassphrase = errors.New("this private key needs its passphrase, and the one given doesn't open it")
	// ErrDropped means the connection ended after a command was sent and before
	// its result came back. The command may have run: a server that powers off
	// often ends this way.
	ErrDropped = errors.New("the connection ended before the command's result came back")
)

// HostKeyError means the server showed another host key than the trusted one.
type HostKeyError struct{ Want, Got string } // fingerprints

func (e *HostKeyError) Error() string {
	return fmt.Sprintf("the server's host key changed: expected %s, got %s. Reinstalling a server changes it, but so does someone in between", e.Want, e.Got)
}

// HostKey is a server's public key.
type HostKey struct {
	// Key is the form to store and to pass as Login.HostKey, such as "ssh-ed25519 AAAA…".
	Key string `json:"key"`
	// Fingerprint is what ssh-keygen -l shows, such as "SHA256:…".
	Fingerprint string `json:"fingerprint"`
}

func describe(k ssh.PublicKey) HostKey {
	return HostKey{Key: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))), Fingerprint: ssh.FingerprintSHA256(k)}
}

// ParseHostKey checks a stored host key and works out its fingerprint.
func ParseHostKey(s string) (HostKey, error) {
	k, err := parseHostKey(s)
	if err != nil {
		return HostKey{}, err
	}
	return describe(k), nil
}

func parseHostKey(s string) (ssh.PublicKey, error) {
	k, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(s))
	if err != nil || len(options) > 0 || len(bytes.TrimSpace(rest)) > 0 {
		return nil, errors.New("the server's host key is missing or damaged")
	}
	return k, nil
}

// Login says where to connect and how to sign in. Give either Key or Password:
// with a Key, a password is never tried.
type Login struct {
	Host string
	Port int // 0 means 22
	User string
	// HostKey is the trusted key, as HostKey.Key from Scan.
	HostKey string
	// Key is a private key as text. Passphrase opens it if it is encrypted.
	Key, Passphrase string
	Password        string
}

func address(host string, port int) string {
	if port == 0 {
		port = 22
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// ParseKey reads a private key.
func ParseKey(key, passphrase string) (ssh.Signer, error) {
	pem := []byte(strings.TrimSpace(strings.ReplaceAll(key, "\r\n", "\n")) + "\n")
	s, err := ssh.ParsePrivateKey(pem)
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) {
		if passphrase == "" {
			return nil, ErrPassphrase
		}
		if s, err = ssh.ParsePrivateKeyWithPassphrase(pem, []byte(passphrase)); err != nil {
			return nil, ErrPassphrase
		}
	}
	if err != nil {
		return nil, ErrKey // the cause could quote the key
	}
	return s, nil
}

func (l Login) auth() ([]ssh.AuthMethod, error) {
	switch {
	case l.Key != "" && l.Password != "":
		return nil, errors.New("use either a private key or a password, not both")
	case l.Key != "":
		s, err := ParseKey(l.Key, l.Passphrase)
		if err != nil {
			return nil, err
		}
		return []ssh.AuthMethod{ssh.PublicKeys(s)}, nil
	case l.Password != "":
		// Some servers ask for the password as a question instead. Answer only
		// one hidden question, once, so nothing else is ever given the password.
		asked := false
		question := func(_, _ string, questions []string, echos []bool) ([]string, error) {
			if len(questions) == 0 {
				return nil, nil
			}
			if len(questions) != 1 || echos[0] || asked {
				return nil, errors.New("the server asks for more than a password")
			}
			asked = true
			return []string{l.Password}, nil
		}
		return []ssh.AuthMethod{ssh.Password(l.Password), ssh.KeyboardInteractive(question)}, nil
	}
	return nil, errors.New("a private key or a password is needed")
}

// algorithms makes the server show the key that is trusted, when it has several.
func algorithms(k ssh.PublicKey) []string {
	if k.Type() == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	return []string{k.Type()}
}

// connect dials and does the handshake, and gives up when ctx ends.
func connect(ctx context.Context, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, connectFor)
	defer cancel()
	conn, err := (&net.Dialer{KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("can't connect to %s: %w", addr, plain(err))
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if !stop() && err == nil {
		c.Close()
		err = ctx.Err()
	}
	if err != nil {
		conn.Close()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%s didn't finish the SSH handshake: %w", addr, ctx.Err())
		}
		return nil, err
	}
	return ssh.NewClient(c, chans, reqs), nil
}

// plain leaves out the address, which the message already has.
func plain(err error) error {
	var op *net.OpError
	if errors.As(err, &op) {
		return op.Err
	}
	return err
}

// Scan reads a server's host key without signing in, so that the owner can
// compare it before trusting it.
func Scan(ctx context.Context, host string, port int) (HostKey, error) {
	var got ssh.PublicKey
	seen := errors.New("seen")
	cfg := &ssh.ClientConfig{
		User: "den", // never sent: the handshake stops at the host key
		// Ask for the modern kinds first, so the key that is pinned is a strong one.
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256},
		HostKeyCallback:   func(_ string, _ net.Addr, k ssh.PublicKey) error { got = k; return seen },
	}
	addr := address(host, port)
	c, err := connect(ctx, addr, cfg)
	if c != nil {
		c.Close()
	}
	if got != nil {
		return describe(got), nil
	}
	if err == nil {
		err = errors.New("no host key")
	}
	return HostKey{}, fmt.Errorf("can't read the host key: %w", err)
}

// Client is a signed-in connection.
type Client struct{ c *ssh.Client }

// Dial connects and signs in. It sends no credential to a server that doesn't
// prove it has the trusted host key.
func Dial(ctx context.Context, l Login) (*Client, error) {
	want, err := parseHostKey(l.HostKey)
	if err != nil {
		return nil, err
	}
	auth, err := l.auth()
	if err != nil {
		return nil, err
	}
	var wrong *HostKeyError
	trusted := false
	cfg := &ssh.ClientConfig{User: l.User, Auth: auth, HostKeyAlgorithms: algorithms(want),
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			if subtle.ConstantTimeCompare(k.Marshal(), want.Marshal()) != 1 {
				wrong = &HostKeyError{Want: ssh.FingerprintSHA256(want), Got: ssh.FingerprintSHA256(k)}
				return wrong
			}
			trusted = true
			return nil
		}}
	c, err := connect(ctx, address(l.Host, l.Port), cfg)
	switch {
	case err == nil:
		return &Client{c}, nil
	case wrong != nil:
		return nil, wrong
	case trusted && strings.Contains(err.Error(), "unable to authenticate"):
		return nil, ErrLogin
	}
	// The server may no longer have a key of the trusted kind at all.
	var none *ssh.AlgorithmNegotiationError
	if errors.As(err, &none) && !trusted {
		if now, e := Scan(ctx, l.Host, l.Port); e == nil && now.Key != describe(want).Key {
			return nil, &HostKeyError{Want: ssh.FingerprintSHA256(want), Got: now.Fingerprint}
		}
	}
	return nil, err
}

// Close ends the connection and everything running in it.
func (c *Client) Close() error { return c.c.Close() }

// Result is what a command left behind.
type Result struct {
	Stdout, Stderr string
	Exit           int
	// Truncated is true when a stream was longer than MaxOutput.
	Truncated bool
}

// limited keeps the first MaxOutput bytes and drops the rest, so that a
// chatty command can neither fill the memory nor hang.
type limited struct {
	b    bytes.Buffer
	over bool
}

func (l *limited) Write(p []byte) (int, error) {
	n := min(len(p), MaxOutput-l.b.Len())
	l.b.Write(p[:n])
	l.over = l.over || n < len(p)
	return len(p), nil
}

// Run runs a command without a terminal or input, and waits for it. A command
// that ran and failed is not an error: look at Exit. If ctx ends first, the
// command's session is closed, but the server may let it finish.
//
// The server's shell reads command, so never build it from outside input.
func (c *Client) Run(ctx context.Context, command string) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	// Opening the session waits for the server too, so ctx covers it.
	type opened struct {
		s   *ssh.Session
		err error
	}
	ch := make(chan opened, 1)
	go func() { s, err := c.c.NewSession(); ch <- opened{s, err} }()
	var s *ssh.Session
	select {
	case o := <-ch:
		if o.err != nil {
			return Result{}, fmt.Errorf("can't start a session: %w", o.err)
		}
		s = o.s
	case <-ctx.Done():
		go func() {
			if o := <-ch; o.s != nil {
				o.s.Close()
			}
		}()
		return Result{}, ctx.Err()
	}
	var out, errs limited
	s.Stdout, s.Stderr = &out, &errs
	done := make(chan error, 1)
	go func() { defer s.Close(); done <- s.Run(command) }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		// Not reading out here: the session may still be writing to it.
		go s.Close()
		return Result{}, ctx.Err()
	}
	r := Result{Stdout: out.b.String(), Stderr: errs.b.String(), Truncated: out.over || errs.over}
	var exit *ssh.ExitError
	var missing *ssh.ExitMissingError
	switch {
	case err == nil:
		return r, nil
	case errors.As(err, &exit):
		r.Exit = exit.ExitStatus()
		return r, nil
	case errors.As(err, &missing), errors.Is(err, io.EOF), errors.Is(err, net.ErrClosed):
		return r, ErrDropped
	}
	return r, fmt.Errorf("the server didn't run the command: %w", err)
}
