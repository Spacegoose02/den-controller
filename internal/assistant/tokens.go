package assistant

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"slices"
	"strings"

	"github.com/Spacegoose02/den-controller/internal/systems"
)

// Token lets one outside AI app use the MCP server. Only its hash is stored.
type Token struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Suggest bool   `json:"suggest"`
	Hash    string `json:"hash,omitempty"`
	MadeAt  int64  `json:"madeAt"`
	UsedAt  int64  `json:"usedAt,omitempty"`
}

const (
	tokensKey   = "assistant.tokens"
	tokenPrefix = "den_mcp_"
	maxTokens   = 20
)

func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// Tokens lists the connected apps, without the hashes.
func (a *Assistant) Tokens() []Token {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := []Token{}
	for _, t := range a.tokens {
		t.Hash = ""
		out = append(out, t)
	}
	return out
}

// NewToken returns the secret, which can't be shown again.
func (a *Assistant) NewToken(name string, suggest bool) (Token, string, error) {
	name = line(name, 200)
	if name == "" || len([]rune(name)) > 40 {
		return Token{}, "", systems.InputError{Err: errors.New("give the app a name of up to 40 characters")}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.tokens) >= maxTokens {
		return Token{}, "", systems.InputError{Err: errors.New("remove an app first: 20 is the most")}
	}
	if slices.ContainsFunc(a.tokens, func(t Token) bool { return strings.EqualFold(t.Name, name) }) {
		return Token{}, "", systems.InputError{Err: errors.New("another app already has that name")}
	}
	secret := tokenPrefix + rand.Text() + rand.Text()
	t := Token{ID: rand.Text(), Name: name, Suggest: suggest, Hash: hash(secret), MadeAt: a.now().Unix()}
	next := append(slices.Clone(a.tokens), t)
	if err := a.put(tokensKey, next); err != nil {
		return Token{}, "", err
	}
	a.tokens = next
	t.Hash = ""
	return t, secret, nil
}

func (a *Assistant) DropToken(id string) (Token, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	i := slices.IndexFunc(a.tokens, func(t Token) bool { return t.ID == id })
	if i < 0 {
		return Token{}, systems.ErrNotFound
	}
	gone := a.tokens[i]
	next := slices.Delete(slices.Clone(a.tokens), i, i+1)
	if err := a.put(tokensKey, next); err != nil {
		return Token{}, err
	}
	a.tokens = next
	gone.Hash = ""
	return gone, nil
}

// token finds the app that a secret belongs to.
func (a *Assistant) token(secret string) (Token, bool) {
	if !strings.HasPrefix(secret, tokenPrefix) {
		return Token{}, false
	}
	h := []byte(hash(secret))
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, t := range a.tokens {
		if subtle.ConstantTimeCompare([]byte(t.Hash), h) != 1 {
			continue
		}
		// Saved once an hour, since it only helps to spot a forgotten app.
		if now := a.now().Unix(); now-t.UsedAt > 3600 {
			next := slices.Clone(a.tokens)
			next[i].UsedAt = now
			if a.put(tokensKey, next) == nil {
				a.tokens = next
			}
		}
		return t, true
	}
	return Token{}, false
}
