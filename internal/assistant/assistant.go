// Package assistant lets an AI look at the connected systems and suggest what
// to do, in the web app's chat or from outside AI apps over MCP.
//
// Whatever an AI reads here can carry text that somebody else wrote, such as a
// container's name, so an AI is never trusted with a change. Its tools read what
// the controller already knows, without credentials and addresses, and put
// suggestions in front of the owner. Approving one takes the same path as
// pressing the button on the system's page.
package assistant

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Spacegoose02/den-controller/internal/audit"
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

// The kinds of model the chat can use.
const (
	Claude     = "claude"
	Compatible = "compatible" // Ollama, LM Studio and anything else that speaks OpenAI's chat API
)

const (
	configKey = "assistant.model"
	claudeURL = "https://api.anthropic.com"
)

type Assistant struct {
	Systems *systems.Manager
	Audit   *audit.Log

	db    *sql.DB
	vault *vault.Vault
	root  context.Context
	now   func() time.Time
	tools []Tool

	mu          sync.Mutex
	conf        stored
	tokens      []Token
	suggestions []*Suggestion
	chats       map[int64]*chat // by sign-in session
}

type stored struct {
	Provider string `json:"provider"`
	URL      string `json:"url"`
	Model    string `json:"model"`
	Key      []byte `json:"key,omitempty"` // sealed for this URL
}

// Config is what the web app may know about the chosen model.
type Config struct {
	Provider string `json:"provider"` // "" while the chat is off
	URL      string `json:"url"`
	Model    string `json:"model"`
	HasKey   bool   `json:"hasKey"`
}

type Input struct {
	Provider string `json:"provider"`
	URL      string `json:"url"`
	Model    string `json:"model"`
	Key      string `json:"key"` // empty keeps the stored one
	// AllowHTTP accepts sending chats, and a key, unencrypted.
	AllowHTTP bool `json:"allowHttp"`
}

func New(ctx context.Context, db *sql.DB, v *vault.Vault, s *systems.Manager, l *audit.Log) (*Assistant, error) {
	a := &Assistant{Systems: s, Audit: l, db: db, vault: v, root: ctx, now: time.Now, chats: map[int64]*chat{}}
	if err := errors.Join(a.get(configKey, &a.conf), a.get(tokensKey, &a.tokens)); err != nil {
		return nil, err
	}
	for _, t := range a.builtin() {
		a.Add(t)
	}
	return a, nil
}

func (a *Assistant) get(key string, v any) error {
	var raw []byte
	err := a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

func (a *Assistant) put(key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = a.db.Exec(`INSERT INTO settings (key, value) VALUES (?,?) ON CONFLICT DO UPDATE SET value=excluded.value`, key, raw)
	return err
}

func (a *Assistant) Config() Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	return Config{Provider: a.conf.Provider, URL: a.conf.URL, Model: a.conf.Model, HasKey: a.conf.Key != nil}
}

func input(s string) error { return systems.InputError{Err: errors.New(s)} }

// keyLabel ties the key to the address it was entered for.
func keyLabel(url string) string { return "assistant|" + url }

func cleanBase(raw string, allowHTTP bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Scheme != "https" && u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", input("enter an address such as http://192.168.1.10:11434")
	}
	if u.Scheme == "http" && !allowHTTP {
		return "", systems.InputError{Err: systems.ErrHTTP}
	}
	p := strings.TrimRight(u.EscapedPath(), "/")
	if p == "" {
		p = "/v1"
	}
	return u.Scheme + "://" + strings.ToLower(u.Host) + p, nil
}

// prepare checks the form and finds the key to use.
func (a *Assistant) prepare(in Input) (c stored, key string, err error) {
	c = stored{Provider: in.Provider, Model: strings.TrimSpace(in.Model)}
	switch in.Provider {
	case Claude:
		c.URL = claudeURL
	case Compatible:
		if c.URL, err = cleanBase(in.URL, in.AllowHTTP); err != nil {
			return c, "", err
		}
	default:
		return c, "", input("choose what the chat should use")
	}
	key = strings.TrimSpace(in.Key)
	if len(key) > 4096 || strings.ContainsAny(key, "\r\n") {
		return c, "", input("the key isn't valid")
	}
	if key == "" {
		a.mu.Lock()
		old := a.conf
		a.mu.Unlock()
		if old.Key != nil && old.Provider == c.Provider && old.URL == c.URL {
			b, err := a.vault.Open(old.Key, keyLabel(old.URL))
			if err != nil {
				return c, "", input("the stored key can't be read: enter it again")
			}
			key = string(b)
		}
	}
	if key == "" && c.Provider == Claude {
		return c, "", input("enter an API key")
	}
	return c, key, nil
}

// Models asks the service which models it has.
func (a *Assistant) Models(ctx context.Context, in Input) ([]string, error) {
	c, key, err := a.prepare(in)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	list, err := newEngine(c, key, nil).models(ctx)
	if err != nil {
		return nil, systems.InputError{Err: err}
	}
	return list, nil
}

// SetConfig stores the choice after trying it. Open chats start over, because
// another service shouldn't get what was said to this one.
func (a *Assistant) SetConfig(ctx context.Context, in Input) error {
	c, key, err := a.prepare(in)
	if err != nil {
		return err
	}
	if c.Model == "" || len(c.Model) > 200 {
		return input("choose a model")
	}
	list, err := a.Models(ctx, in)
	if err != nil && !errors.Is(err, errNoList) {
		return err
	}
	if err == nil && !slices.Contains(list, c.Model) {
		return input("the service has no model called " + line(c.Model, 80))
	}
	if key != "" {
		if c.Key, err = a.vault.Seal([]byte(key), keyLabel(c.URL)); err != nil {
			return err
		}
	}
	return a.change(c)
}

// Off forgets the model and its key.
func (a *Assistant) Off() error { return a.change(stored{}) }

func (a *Assistant) change(c stored) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.put(configKey, c); err != nil {
		return err
	}
	a.conf = c
	for id, x := range a.chats {
		x.stop()
		delete(a.chats, id)
	}
	return nil
}
