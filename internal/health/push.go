package health

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
)

// Web Push sends a message through the push service of the phone's browser:
// Google's, Apple's, Mozilla's or Microsoft's. The message is encrypted for
// the one browser, so the service can't read it (RFC 8291).

// contact is who a push service can reach about this sender. It is the
// project's page, because the owner's name or address is nobody's business.
const contact = "https://github.com/Spacegoose02/den-controller"

var b64 = base64.RawURLEncoding

type device struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Created  int64  `json:"createdAt"`
	Sent     int64  `json:"sentAt,omitempty"`
	Error    string `json:"error,omitempty"`
	Mark     string `json:"mark"` // lets a browser find itself in the list
	endpoint string
	p256dh   []byte
	auth     []byte
}

func (m *Monitor) devices() ([]device, error) {
	rows, err := m.db.Query(`SELECT id,name,created_at,sent_at,error,endpoint,p256dh,auth FROM health_devices ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []device{}
	for rows.Next() {
		var d device
		if err := rows.Scan(&d.ID, &d.Name, &d.Created, &d.Sent, &d.Error, &d.endpoint, &d.p256dh, &d.auth); err != nil {
			return nil, err
		}
		sum := sha256.Sum256([]byte(d.endpoint))
		d.Mark = hex.EncodeToString(sum[:])
		out = append(out, d)
	}
	return out, rows.Err()
}

// Subscription is what a browser hands out when it allows notifications.
type Subscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// AddDevice stores a browser's subscription. The same browser takes the place of its old one.
func (m *Monitor) AddDevice(user int64, name string, s Subscription) error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(s.Endpoint) > 2000 {
		return bad("the browser gave an address that can't be used")
	}
	key, err1 := b64.DecodeString(strings.TrimRight(s.Keys.P256dh, "="))
	auth, err2 := b64.DecodeString(strings.TrimRight(s.Keys.Auth, "="))
	if _, err := ecdh.P256().NewPublicKey(key); err != nil || err1 != nil || err2 != nil || len(auth) != 16 {
		return bad("the browser gave a key that can't be used")
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		name = "Browser"
	}
	_, err = m.db.Exec(`INSERT INTO health_devices (user_id,name,endpoint,p256dh,auth,created_at) VALUES (?,?,?,?,?,?)
		ON CONFLICT (endpoint) DO UPDATE SET user_id=excluded.user_id,name=excluded.name,p256dh=excluded.p256dh,auth=excluded.auth,error=''`,
		user, name, s.Endpoint, key, auth, m.now().Unix())
	return err
}

// RemoveDevice forgets a device and returns its name.
func (m *Monitor) RemoveDevice(id int64) (string, error) {
	var name string
	err := m.db.QueryRow(`DELETE FROM health_devices WHERE id=? RETURNING name`, id).Scan(&name)
	return name, err
}

// sender loads the key that identifies this controller to push services, or makes it.
func (m *Monitor) sender() (*ecdsa.PrivateKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var der []byte
	found, err := m.getSealed(keyPush, &der)
	if err != nil {
		return nil, err
	}
	if found {
		k, err := x509.ParseECPrivateKey(der)
		return k, err
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	if der, err = x509.MarshalECPrivateKey(k); err != nil {
		return nil, err
	}
	return k, m.putSealed(keyPush, der)
}

// PushKey is the public half, which the browser asks for.
func (m *Monitor) PushKey() (string, error) {
	k, err := m.sender()
	if err != nil {
		return "", err
	}
	pub, err := k.PublicKey.ECDH()
	if err != nil {
		return "", err
	}
	return b64.EncodeToString(pub.Bytes()), nil
}

// token proves to the push service at aud who is sending (RFC 8292).
func token(k *ecdsa.PrivateKey, aud string, now time.Time) (string, error) {
	claims, _ := json.Marshal(map[string]any{"aud": aud, "exp": now.Add(12 * time.Hour).Unix(), "sub": contact})
	text := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64.EncodeToString(claims)
	sum := sha256.Sum256([]byte(text))
	r, s, err := ecdsa.Sign(rand.Reader, k, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return text + "." + b64.EncodeToString(sig), nil
}

const record = 4096

// encrypt seals text for one browser. from and salt are fresh for each message.
func encrypt(text, to, auth []byte, from *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	pub, err := ecdh.P256().NewPublicKey(to)
	if err != nil {
		return nil, err
	}
	shared, err := from.ECDH(pub)
	if err != nil {
		return nil, err
	}
	mine := from.PublicKey().Bytes()
	ikm, err := hkdf.Key(sha256.New, shared, auth, "WebPush: info\x00"+string(to)+string(mine), 32)
	if err != nil {
		return nil, err
	}
	key, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := append([]byte{}, salt...)
	out = binary.BigEndian.AppendUint32(out, record)
	out = append(out, byte(len(mine)))
	out = append(out, mine...)
	if len(out)+len(text)+1+gcm.Overhead() > record {
		return nil, errors.New("the message is too long")
	}
	// 2 marks the last record.
	return gcm.Seal(out, nonce, append(bytes.Clone(text), 2), nil), nil
}

var errGone = errors.New("the browser no longer takes notifications")

// pushHTTP reaches only the internet. A subscription's address comes from a
// browser, and must not become a way to poke at machines at home.
var pushHTTP = &http.Client{
	Timeout: plugin.Timeout,
	Transport: &http.Transport{
		DialContext: (&net.Dialer{Timeout: 7 * time.Second, Control: func(_, addr string, _ syscall.RawConn) error {
			a, err := netip.ParseAddrPort(addr)
			if err != nil || !public(a.Addr()) {
				return errors.New("this isn't the address of a push service")
			}
			return nil
		}}).DialContext,
		TLSHandshakeTimeout: 7 * time.Second,
		IdleConnTimeout:     time.Minute,
		ForceAttemptHTTP2:   true,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var shared = netip.MustParsePrefix("100.64.0.0/10") // carriers and Tailscale

func public(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !shared.Contains(a)
}

func (m *Monitor) pushTo(ctx context.Context, d device, text []byte) error {
	k, err := m.sender()
	if err != nil {
		return err
	}
	return push(ctx, pushHTTP, k, d, text, m.now())
}

func push(ctx context.Context, c *http.Client, k *ecdsa.PrivateKey, d device, text []byte, now time.Time) error {
	from, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	body, err := encrypt(text, d.p256dh, d.auth, from, salt)
	if err != nil {
		return err
	}
	u, err := url.Parse(d.endpoint)
	if err != nil {
		return err
	}
	t, err := token(k, u.Scheme+"://"+u.Host, now)
	if err != nil {
		return err
	}
	pub, err := k.PublicKey.ECDH()
	if err != nil {
		return err
	}
	r, err := http.NewRequestWithContext(ctx, "POST", d.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "vapid t="+t+", k="+b64.EncodeToString(pub.Bytes()))
	r.Header.Set("Content-Encoding", "aes128gcm")
	r.Header.Set("Content-Type", "application/octet-stream")
	r.Header.Set("TTL", "86400")
	r.Header.Set("Urgency", "high") // also wakes a phone that is dozing
	res, err := c.Do(r)
	if err != nil {
		return plugin.Explain(err)
	}
	defer res.Body.Close()
	why, _ := io.ReadAll(io.LimitReader(res.Body, 200))
	switch {
	case res.StatusCode == 404 || res.StatusCode == 410:
		return errGone
	case res.StatusCode < 200 || res.StatusCode > 299:
		return fmt.Errorf("%s answered with HTTP %d %s", u.Hostname(), res.StatusCode, strings.Join(strings.Fields(string(why)), " "))
	}
	return nil
}
