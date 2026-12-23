package health

import (
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/systems"
)

// How much of a topic reaches the phone.
const (
	TellAll = "all" // warnings too
	TellBad = "bad" // only real problems
	TellOff = "off"
)

// Settings say what reaches the phone. Every alert is on the Health page either way.
type Settings struct {
	Tell      map[string]string `json:"tell"`      // by what an alert is about
	DownAfter int               `json:"downAfter"` // minutes before a system counts as unreachable
	Over      bool              `json:"over"`      // also tell when a problem is over
	Remind    bool              `json:"remind"`    // tell again each day while a problem lasts
	Private   bool              `json:"private"`   // leave names and details out of ntfy messages
	NtfyOn    bool              `json:"ntfyOn"`
}

var defaults = Settings{
	Tell: map[string]string{plugin.AboutState: TellAll, plugin.AboutDisk: TellAll, plugin.AboutTemp: TellBad, plugin.AboutSpace: TellAll,
		plugin.AboutUPS: TellAll, plugin.AboutGuest: TellAll, aboutLoad: TellOff, plugin.AboutOther: TellBad},
	DownAfter: 2, Over: true, Remind: true,
}

// wants reports whether the owner wants an alert on the phone.
func (s Settings) wants(a Alert) bool {
	if a.About == aboutEvent {
		return true
	}
	t, ok := s.Tell[a.About]
	return !ok && a.Level == "bad" || t == TellAll || t == TellBad && a.Level == "bad"
}

// ntfy is where messages go when ntfy is on. It is kept encrypted, because
// anyone who knows the topic of a public server can read it.
type ntfy struct {
	URL   string `json:"url"`
	Topic string `json:"topic"`
	Token string `json:"token"`
}

const (
	keySettings = "health.settings"
	keyNtfy     = "health.ntfy"
	keyPush     = "health.push"
	keyMutes    = "health.mutes"
)

func (m *Monitor) get(key string, v any) (found bool, err error) {
	var raw []byte
	err = m.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, v)
}

func (m *Monitor) put(key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = m.db.Exec(`INSERT INTO settings (key,value) VALUES (?,?) ON CONFLICT DO UPDATE SET value=excluded.value`, key, raw)
	return err
}

// getSealed and putSealed do the same for a value that only the key file opens.
func (m *Monitor) getSealed(key string, v any) (found bool, err error) {
	var sealed []byte
	if found, err = m.get(key, &sealed); !found || err != nil {
		return false, err
	}
	raw, err := m.vault.Open(sealed, key)
	if err != nil {
		return false, errors.New("the notification settings can't be decrypted: the key file doesn't match this database")
	}
	return true, json.Unmarshal(raw, v)
}

func (m *Monitor) putSealed(key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	sealed, err := m.vault.Seal(raw, key)
	if err != nil {
		return err
	}
	return m.put(key, sealed)
}

func (m *Monitor) Settings() (Settings, error) {
	s := defaults
	s.Tell = map[string]string{}
	if _, err := m.get(keySettings, &s); err != nil {
		return s, err
	}
	// Topics added after the settings were saved get their default.
	for k, v := range defaults.Tell {
		if _, ok := s.Tell[k]; !ok {
			s.Tell[k] = v
		}
	}
	return s, nil
}

// Input is what the settings form sends.
type Input struct {
	Settings
	NtfyURL   string `json:"ntfyUrl"`
	NtfyTopic string `json:"ntfyTopic"`
	NtfyToken string `json:"ntfyToken"` // empty keeps the stored one
	DropToken bool   `json:"dropToken"`
}

var topicOK = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func bad(text string) error { return systems.InputError{Err: errors.New(text)} }

// Save checks and stores the settings.
func (m *Monitor) Save(in Input) error {
	for k, v := range in.Tell {
		if _, ok := defaults.Tell[k]; !ok || v != TellAll && v != TellBad && v != TellOff {
			return bad("choose what to be told about")
		}
	}
	if in.DownAfter < 1 || in.DownAfter > 60 {
		return bad("choose 1 to 60 minutes")
	}
	var old ntfy
	if _, err := m.getSealed(keyNtfy, &old); err != nil {
		return err
	}
	n := ntfy{Topic: strings.TrimSpace(in.NtfyTopic), Token: strings.TrimSpace(in.NtfyToken)}
	if in.NtfyOn || n.Topic != "" {
		var err error
		if n.URL, err = systems.CleanURL(in.NtfyURL); err != nil {
			return systems.InputError{Err: err}
		}
		if !topicOK.MatchString(n.Topic) {
			return bad("the topic can have up to 64 letters, digits, dashes and underscores")
		}
		if strings.ContainsAny(n.Token, "\r\n") || len(n.Token) > 200 {
			return bad("that doesn't look like an ntfy access token")
		}
		if n.Token == "" && old.Token != "" && !in.DropToken {
			// A stored secret only ever goes to the address it was entered for.
			if n.URL != old.URL {
				return bad("the server changed, so enter the access token again, or remove it")
			}
			n.Token = old.Token
		}
	}
	if err := m.putSealed(keyNtfy, n); err != nil {
		return err
	}
	m.mu.Lock()
	m.retryAt = time.Time{} // the change may be what was missing
	m.mu.Unlock()
	return m.put(keySettings, in.Settings)
}

// Mutes gives the systems that stay off the phone, and until when.
func (m *Monitor) Mutes() (map[string]int64, error) {
	all := map[string]int64{}
	if _, err := m.get(keyMutes, &all); err != nil {
		return nil, err
	}
	for id, until := range all {
		if until <= m.now().Unix() {
			delete(all, id)
		}
	}
	return all, nil
}

// Mute keeps a system's alerts off the phone for a while, for example while
// it is shut down on purpose. Zero ends it. Problems that are still there
// when it ends are told then.
func (m *Monitor) Mute(system string, d time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	all, err := m.Mutes()
	if err != nil {
		return err
	}
	delete(all, system)
	if d > 0 {
		all[system] = m.now().Add(d).Unix()
	}
	return m.put(keyMutes, all)
}

// View is what the settings card shows. It never holds the token.
type View struct {
	Settings
	NtfyURL   string   `json:"ntfyUrl"`
	NtfyTopic string   `json:"ntfyTopic"`
	HasToken  bool     `json:"hasToken"`
	Last      sent     `json:"last"` // how the last ntfy message went
	Devices   []device `json:"devices"`
	PushKey   string   `json:"pushKey"`
}

func (m *Monitor) View() (v View, err error) {
	if v.Settings, err = m.Settings(); err != nil {
		return v, err
	}
	var n ntfy
	if _, err = m.getSealed(keyNtfy, &n); err != nil {
		return v, err
	}
	v.NtfyURL, v.NtfyTopic, v.HasToken, v.Last = n.URL, n.Topic, n.Token != "", m.Last()
	if v.Devices, err = m.devices(); err != nil {
		return v, err
	}
	v.PushKey, err = m.PushKey()
	return v, err
}
