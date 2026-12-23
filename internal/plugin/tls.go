package plugin

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"time"
)

// PinError means a system showed a different certificate than the one the
// owner accepted.
type PinError struct{ Got string }

func (e *PinError) Error() string {
	return "the system's certificate has changed since you accepted it"
}

func fingerprint(c *x509.Certificate) string {
	h := sha256.Sum256(c.Raw)
	return hex.EncodeToString(h[:])
}

// NewHTTP returns a client for one system. With a pin, only that exact
// certificate is accepted. Without one, normal certificate checks apply.
func NewHTTP(pin string) *http.Client {
	conf := &tls.Config{MinVersion: tls.VersionTLS12}
	if pin != "" {
		// The usual checks are replaced, not dropped: VerifyConnection runs on
		// every handshake and accepts one certificate.
		conf.InsecureSkipVerify = true
		conf.VerifyConnection = func(s tls.ConnectionState) error {
			got := fingerprint(s.PeerCertificates[0])
			if subtle.ConstantTimeCompare([]byte(got), []byte(pin)) != 1 {
				return &PinError{Got: got}
			}
			return nil
		}
	}
	return &http.Client{
		Timeout: Timeout,
		Transport: &http.Transport{
			// No proxy: these are machines on the owner's own network.
			DialContext:         (&net.Dialer{Timeout: 7 * time.Second}).DialContext,
			TLSClientConfig:     conf,
			TLSHandshakeTimeout: 7 * time.Second,
			MaxIdleConns:        4,
			IdleConnTimeout:     90 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Cert is what a system shows before anything secret is sent to it.
type Cert struct {
	Fingerprint string `json:"fingerprint"`
	Subject     string `json:"subject"`
	Expires     int64  `json:"expires"`
	Trusted     bool   `json:"trusted"` // passes normal checks, no pin needed
}

// Probe reads a system's certificate without sending it anything.
func Probe(ctx context.Context, base string) (*Cert, error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	addr := net.JoinHostPort(u.Hostname(), port)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	d := tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true, ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, Explain(err)
	}
	defer conn.Close()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	c := certs[0]
	out := &Cert{Fingerprint: fingerprint(c), Subject: c.Subject.String(), Expires: c.NotAfter.Unix()}
	pool := x509.NewCertPool()
	for _, x := range certs[1:] {
		pool.AddCert(x)
	}
	_, err = c.Verify(x509.VerifyOptions{DNSName: u.Hostname(), Intermediates: pool})
	out.Trusted = err == nil
	return out, nil
}
