// Command den runs the controller.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Spacegoose02/den-controller/internal/api"
	"github.com/Spacegoose02/den-controller/internal/assistant"
	"github.com/Spacegoose02/den-controller/internal/audit"
	"github.com/Spacegoose02/den-controller/internal/auth"
	"github.com/Spacegoose02/den-controller/internal/db"
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
	"github.com/Spacegoose02/den-controller/web"
)

var version = "dev"

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	if len(os.Args) > 1 && os.Args[1] == "health" {
		os.Exit(health())
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

// health is the container's health check; the image has no shell or curl.
func health() int {
	_, port, _ := net.SplitHostPort(env("DEN_LISTEN", ":8420"))
	scheme := "https"
	if env("DEN_HTTP", "") == "1" {
		scheme = "http"
	}
	c := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	r, err := c.Get(scheme + "://127.0.0.1:" + port + "/healthz")
	if err != nil || r.StatusCode != 200 {
		fmt.Fprintln(os.Stderr, "unhealthy:", err)
		return 1
	}
	return 0
}

// site works out the passkey settings from DEN_URL.
func site(raw string) (origin, rpID string, err error) {
	if raw == "" {
		return "", "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || strings.Trim(u.Path, "/") != "" {
		return "", "", fmt.Errorf("DEN_URL %q should look like https://admin.example.com", raw)
	}
	origin = u.Scheme + "://" + strings.ToLower(u.Host)
	host := strings.ToLower(u.Hostname())
	_, ipErr := netip.ParseAddr(host)
	// Browsers allow passkeys on https with a real name, or on localhost.
	if ipErr != nil && (u.Scheme == "https" || host == "localhost") {
		rpID = host
	}
	return origin, rpID, nil
}

// writable makes sure a folder can be used, because a bind mount often belongs
// to another account and the plain error doesn't say what to do.
func writable(dir string) error {
	err := os.MkdirAll(dir, 0o700)
	if err == nil {
		var f *os.File
		if f, err = os.CreateTemp(dir, ".check-*"); err == nil {
			f.Close()
			return os.Remove(f.Name())
		}
	}
	return fmt.Errorf("can't write to %s: %w. Give the folder to user %d and group %d, or run the container as the folder's owner", dir, err, os.Getuid(), os.Getgid())
}

func run() error {
	data := env("DEN_DATA", "/data")
	keys := env("DEN_KEYS", "/keys")
	listen := env("DEN_LISTEN", ":8420")
	origin, rpID, err := site(env("DEN_URL", ""))
	if err != nil {
		return err
	}
	var proxies []netip.Prefix
	for _, p := range strings.FieldsFunc(env("DEN_TRUSTED_PROXIES", ""), func(r rune) bool { return r == ',' || r == ' ' }) {
		if a, err := netip.ParseAddr(p); err == nil {
			proxies = append(proxies, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		x, err := netip.ParsePrefix(p)
		if err != nil {
			return fmt.Errorf("DEN_TRUSTED_PROXIES: %q is not an address or a range", p)
		}
		proxies = append(proxies, x)
	}
	for _, dir := range []string{data, keys} {
		if err := writable(dir); err != nil {
			return err
		}
	}
	d, err := db.Open(filepath.Join(data, "den.db"))
	if err != nil {
		return err
	}
	defer d.Close()
	v, err := vault.Open(d, filepath.Join(keys, "always-on.key"), data)
	if err != nil {
		return err
	}
	al, err := audit.New(d, env("DEN_AUDIT_COPY", ""))
	if err != nil {
		return err
	}
	a, err := auth.New(d, v, rpID, origin)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	sys, err := systems.New(ctx, d, v)
	if err != nil {
		return err
	}
	// Actions still running at shutdown record their result before the database closes.
	defer func() { stop(); sys.Wait() }()
	ai, err := assistant.New(ctx, d, v, sys, al)
	if err != nil {
		return err
	}
	app := &api.Server{Ctx: ctx, DB: d, Auth: a, Vault: v, Audit: al, Systems: sys, AI: ai, Web: web.Files(), Version: version, Origin: origin, Proxies: proxies}
	srv := &http.Server{Addr: listen, Handler: app.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 90 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10}

	plain := env("DEN_HTTP", "") == "1"
	if !plain {
		get, err := certificate(env("DEN_TLS_CERT", ""), env("DEN_TLS_KEY", ""), keys, origin)
		if err != nil {
			return err
		}
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: get}
	}
	log.Printf("Den Controller %s, listening on %s", version, listen)
	if c := a.SetupCode(); c != "" {
		log.Printf("First start. Open the controller in a browser and enter this setup code: %s", c)
	}
	if rpID == "" {
		log.Print("Passkeys are off: set DEN_URL to an https address with a domain name to use them")
	}
	done := make(chan error, 1)
	go func() {
		if plain {
			done <- srv.ListenAndServe()
		} else {
			done <- srv.ListenAndServeTLS("", "")
		}
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(c); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return nil
	}
}

// certificate loads the given files again whenever they change, so a renewed
// certificate needs no restart. Without files it makes a self-signed one.
func certificate(certFile, keyFile, dir, origin string) (func(*tls.ClientHelloInfo) (*tls.Certificate, error), error) {
	if (certFile == "") != (keyFile == "") {
		return nil, errors.New("set both DEN_TLS_CERT and DEN_TLS_KEY, or neither")
	}
	if certFile == "" {
		certFile, keyFile = filepath.Join(dir, "self-signed.crt"), filepath.Join(dir, "self-signed.key")
		if err := selfSigned(certFile, keyFile, origin); err != nil {
			return nil, err
		}
	}
	load := func() (*tls.Certificate, time.Time, error) {
		st, err := os.Stat(certFile)
		if err != nil {
			return nil, time.Time{}, err
		}
		c, err := tls.LoadX509KeyPair(certFile, keyFile)
		return &c, st.ModTime(), err
	}
	cur, mod, err := load()
	if err != nil {
		return nil, err
	}
	type state struct {
		c   *tls.Certificate
		mod time.Time
	}
	ch := make(chan state, 1)
	ch <- state{cur, mod}
	return func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		s := <-ch
		defer func() { ch <- s }()
		if st, err := os.Stat(certFile); err == nil && !st.ModTime().Equal(s.mod) {
			if c, m, err := load(); err == nil {
				s = state{c, m}
			} else {
				log.Printf("the new certificate can't be used yet: %v", err)
			}
		}
		return s.c, nil
	}, nil
}

func selfSigned(certFile, keyFile, origin string) error {
	if b, err := os.ReadFile(certFile); err == nil {
		if p, _ := pem.Decode(b); p != nil {
			if c, err := x509.ParseCertificate(p.Bytes); err == nil && time.Until(c.NotAfter) > 30*24*time.Hour {
				return nil
			}
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return err
	}
	names := []string{"localhost"}
	if u, err := url.Parse(origin); err == nil && u.Hostname() != "" {
		names = append(names, u.Hostname())
	}
	t := x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "Den Controller"}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, &t, &t, key.Public(), key)
	if err != nil {
		return err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		return err
	}
	return os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
}
