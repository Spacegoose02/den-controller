package health

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
)

const (
	remindEvery = 24 * time.Hour
	stale       = 24 * time.Hour // older news that never got out stays unsent
	maxWait     = 15 * time.Minute
	few         = 3 // more messages than this go out as one
)

// message is what arrives on the phone.
type message struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Level string `json:"level"` // bad, warn or ok
	Tag   string `json:"tag"`   // a later message with the same tag takes its place
}

// sent is how the last delivery went, for the settings card.
type sent struct {
	At    int64  `json:"at,omitempty"`
	Error string `json:"error,omitempty"` // ntfy's; each device keeps its own
}

func rank(level string) int { return map[string]int{"warn": 1, "bad": 2}[level] }

func compose(a Alert, kind string) message {
	on, from, title := " on "+a.System, " from "+a.System, a.System
	if a.System == "" {
		on, from, title = "", "", "Den Controller"
	}
	t := message{Body: a.Text, Level: a.Level, Tag: fmt.Sprintf("alert-%d", a.ID)}
	switch {
	case kind == "over":
		t.Title, t.Level = "Solved"+on, "ok"
		t.Body = "This is over: " + a.Text
	case kind == "missed":
		t.Title, t.Body = "Problem"+on+", now over", a.Text
	case kind == "still":
		t.Title = "Still a problem" + on
	case a.Level == "bad":
		t.Title = "Problem" + on
	case a.Level == "ok":
		t.Title = title
	default:
		t.Title = "Warning" + from
	}
	return t
}

type delivery struct {
	Alert
	msg message
}

// due lists what the phone should hear now. What the owner doesn't want is
// marked, so that it isn't sent when it ends.
func (m *Monitor) due() ([]delivery, error) {
	set, err := m.Settings()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	mutes, err := m.Mutes()
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	now := m.now()
	list, err := m.alerts(`(ended_at=0 OR told_end=0 AND ended_at>?) ORDER BY level<>'bad', id`, now.Add(-stale).Unix())
	if err != nil {
		return nil, err
	}
	var out []delivery
	add := func(a Alert, kind string) { out = append(out, delivery{a, compose(a, kind)}) }
	for _, a := range list {
		event := a.About == aboutEvent
		quiet := !event && (mutes[a.SystemID] > 0 || a.Snoozed > now.Unix())
		news := event && a.toldLevel == "" || rank(a.Level) > rank(a.toldLevel)
		if a.Ended > 0 && !event {
			switch {
			case a.toldLevel != "" && !a.silent:
				if set.Over && !quiet {
					add(a, "over")
					continue
				}
			case a.toldLevel == "" && a.Level == "bad" && !quiet && set.wants(a):
				add(a, "missed")
				continue
			}
			// Nothing to say about it any more.
			if _, err := m.db.Exec(`UPDATE health_alerts SET told_end=1 WHERE id=?`, a.ID); err != nil {
				return nil, err
			}
			continue
		}
		switch {
		case quiet || event && !news:
		case news && set.wants(a):
			add(a, "")
		case news:
			if _, err := m.db.Exec(`UPDATE health_alerts SET told_level=?,silent=1 WHERE id=?`, a.Level, a.ID); err != nil {
				return nil, err
			}
		case set.Remind && !a.silent && a.Level == "bad" && now.Unix()-a.toldAt >= int64(remindEvery.Seconds()):
			add(a, "still")
		}
	}
	return out, nil
}

// digest makes one message of many, so that a big outage doesn't ring thirty times.
func digest(list []delivery) message {
	out := message{Title: fmt.Sprintf("%d alerts", len(list)), Level: "ok", Tag: "digest"}
	var lines []string
	for i, d := range list {
		if rank(d.msg.Level) > rank(out.Level) {
			out.Level = d.msg.Level
		}
		if i < 8 {
			line := d.msg.Body
			if d.System != "" {
				line = d.System + ": " + line
			}
			lines = append(lines, line)
		}
	}
	if n := len(list) - len(lines); n > 0 {
		lines = append(lines, fmt.Sprintf("And %d more", n))
	}
	out.Body = strings.Join(lines, "\n")
	return out
}

// deliver sends what is due. When nothing gets through, it tries again later,
// at first after a minute.
func (m *Monitor) deliver(ctx context.Context) error {
	m.sending.Lock()
	defer m.sending.Unlock()
	m.mu.Lock()
	early := m.now().Before(m.retryAt)
	m.mu.Unlock()
	if early {
		return nil
	}
	list, err := m.due()
	if err != nil || len(list) == 0 {
		return err
	}
	msgs := []message{}
	for _, d := range list {
		msgs = append(msgs, d.msg)
	}
	if len(list) > few {
		msgs = []message{digest(list)}
	}
	ways, sentOne := 0, false
	for _, x := range msgs {
		n, err := m.send(ctx, x)
		ways = n
		if err == nil {
			sentOne = true
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	if ways > 0 && !sentOne {
		m.wait = min(max(2*m.wait, time.Minute), maxWait)
		m.mu.Lock()
		m.retryAt = m.now().Add(m.wait)
		m.mu.Unlock()
		return errors.New("no notification got through, trying again later: the Health page says why")
	}
	m.wait = 0
	for _, d := range list {
		end := d.Ended > 0
		// With nowhere to send it, the alert counts as told, so a phone added
		// next week doesn't start with a pile of old news.
		if _, err := m.db.Exec(`UPDATE health_alerts SET told_level=?,told_at=?,told_end=?,silent=? WHERE id=?`, d.Level, m.now().Unix(), end, false, d.ID); err != nil {
			return err
		}
	}
	return nil
}

var errNowhere = errors.New("add a phone or turn on ntfy first")

// send tries every way there is. It returns how many there are, and an error
// only if none of them worked.
func (m *Monitor) send(ctx context.Context, x message) (ways int, err error) {
	set, err := m.Settings()
	if err != nil {
		return 0, err
	}
	devices, err := m.devices()
	if err != nil {
		return 0, err
	}
	var errs []error
	ok := false
	if set.NtfyOn {
		ways++
		var n ntfy
		_, err := m.getSealed(keyNtfy, &n)
		if err == nil {
			err = m.post(ctx, n, m.link(set), hide(x, set.Private))
		}
		last := sent{At: m.now().Unix()}
		if err != nil {
			last.Error = err.Error()
			errs = append(errs, fmt.Errorf("ntfy: %w", err))
		} else {
			ok = true
		}
		m.mu.Lock()
		m.last = last
		m.mu.Unlock()
	}
	raw, _ := json.Marshal(cut(x))
	for _, d := range devices {
		ways++
		err := m.push(ctx, d, raw)
		if errors.Is(err, errGone) {
			ways--
			if _, err := m.db.Exec(`DELETE FROM health_devices WHERE id=?`, d.ID); err != nil {
				return ways, err
			}
			continue
		}
		text := ""
		if err != nil {
			text = err.Error()
			errs = append(errs, fmt.Errorf("%s: %w", d.Name, err))
		} else {
			ok = true
		}
		if _, err := m.db.Exec(`UPDATE health_devices SET error=?,sent_at=CASE WHEN ?='' THEN ? ELSE sent_at END WHERE id=?`, text, text, m.now().Unix(), d.ID); err != nil {
			return ways, err
		}
	}
	if ways == 0 {
		return 0, errNowhere
	}
	if ok {
		return ways, nil
	}
	return ways, errors.Join(errs...)
}

// Test sends a message now, to every phone.
func (m *Monitor) Test(ctx context.Context) error {
	m.sending.Lock()
	defer m.sending.Unlock()
	_, err := m.send(ctx, message{Title: "Den Controller", Body: "This is a test. Alerts will look like this.", Level: "ok", Tag: "test"})
	return err
}

// Last is how the last ntfy message went.
func (m *Monitor) Last() sent {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.last
}

// link is the address a tap on an ntfy message opens. It names the controller's
// host, so it is left out along with the details.
func (m *Monitor) link(s Settings) string {
	if m.origin == "" || s.Private {
		return ""
	}
	return m.origin + "/#/health"
}

func hide(x message, private bool) message {
	if !private {
		return x
	}
	x.Body = map[string]string{"bad": "Something has a problem.", "warn": "Something needs a look.", "ok": "Good news."}[x.Level] + " Open the controller to see what."
	x.Title = "Den Controller"
	return x
}

// cut keeps a message under the 4 KB that push services take.
func cut(x message) message {
	short := func(s string, n int) string {
		if r := []rune(s); len(r) > n {
			return string(r[:n]) + "…"
		}
		return s
	}
	x.Title, x.Body = short(x.Title, 120), short(x.Body, 700)
	return x
}

func postNtfy(ctx context.Context, n ntfy, link string, x message) error {
	x = cut(x)
	body, _ := json.Marshal(map[string]any{"topic": n.Topic, "title": x.Title, "message": x.Body, "click": link,
		"priority": map[string]int{"bad": 4, "warn": 3, "ok": 2}[x.Level],
		"tags":     []string{map[string]string{"bad": "rotating_light", "warn": "warning", "ok": "white_check_mark"}[x.Level]}})
	h := http.Header{"Content-Type": {"application/json"}}
	if n.Token != "" {
		h.Set("Authorization", "Bearer "+n.Token)
	}
	c := &plugin.Client{Base: n.URL, HTTP: plugin.NewHTTP("")}
	defer c.HTTP.CloseIdleConnections()
	_, err := c.Do(ctx, "POST", "/", h, bytes.NewReader(body))
	if errors.Is(err, plugin.ErrAuth) {
		return errors.New("the server doesn't allow publishing to this topic: check the access token")
	}
	return err
}
