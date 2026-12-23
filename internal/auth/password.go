package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	argonTime    = 3
	argonMemory  = 64 * 1024
	argonThreads = 2
)

// hashing limits how many password checks run at once, so a burst of sign-in
// attempts can't use up the machine's memory.
var hashing = make(chan struct{}, 2)

func argon(pass string, salt []byte, t, m uint32, p uint8) []byte {
	hashing <- struct{}{}
	defer func() { <-hashing }()
	return argon2.IDKey([]byte(pass), salt, t, m, p, 32)
}

func hashPassword(pass string) string {
	salt := randomBytes(16)
	h := argon(pass, salt, argonTime, argonMemory, argonThreads)
	e := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", argonMemory, argonTime, argonThreads, e.EncodeToString(salt), e.EncodeToString(h))
}

func checkPassword(stored, pass string) bool {
	var m, t uint32
	var p uint8
	parts := strings.Split(stored, "$")
	if len(parts) != 6 {
		return false
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil {
		return false
	}
	return subtle.ConstantTimeCompare(argon(pass, salt, t, m, p), want) == 1
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func sha(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// totpCode is RFC 6238 with the settings every authenticator app supports:
// SHA-1, 30 seconds, 6 digits.
func totpCode(secret []byte, step int64) string {
	var c [8]byte
	binary.BigEndian.PutUint64(c[:], uint64(step))
	h := hmac.New(sha1.New, secret)
	h.Write(c[:])
	s := h.Sum(nil)
	o := s[len(s)-1] & 0xf
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(s[o:o+4])&0x7fffffff)%1_000_000)
}

// totpMatch returns the time step code belongs to, allowing one step either
// way for clock drift and never a step at or before last.
func totpMatch(secret []byte, code string, now time.Time, last int64) (int64, bool) {
	cur := now.Unix() / 30
	for s := cur - 1; s <= cur+1; s++ {
		if s > last && subtle.ConstantTimeCompare([]byte(totpCode(secret, s)), []byte(code)) == 1 {
			return s, true
		}
	}
	return 0, false
}

// recoveryCode has 80 random bits, so a plain SHA-256 of it is safe to store.
func recoveryCode() string {
	s := strings.ToLower(b32.EncodeToString(randomBytes(10)))
	return s[:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:]
}

func cleanCode(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' {
			return -1
		}
		return r
	}, strings.ToLower(s))
}
