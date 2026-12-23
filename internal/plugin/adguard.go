package plugin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

func init() {
	Register(AdGuard)
	dnsKinds[AdGuard.ID] = DNS{Read: adguardRead, Do: adguardDo}
}

// AdGuard Home has one kind of login, and it can change everything. So
// watching uses no login at all, and only the control credential has one.
var AdGuard = Kind{
	ID: "adguard", Name: "AdGuard Home", Example: "http://192.168.1.53",
	Setup: []string{
		"AdGuard Home has no read-only login, so the controller watches it without one: it asks it a DNS question every 30 seconds.",
		"Enter the address of the machine it runs on, with the port of its web page. The address of a reverse proxy doesn't work, because DNS doesn't go through it.",
		"It has to answer DNS on port 53. If you limit which devices may ask, allow the controller's host.",
	},
	Fields: []Field{},
	Control: &Control{
		Does: "pause blocking, change local names, and block or allow domains",
		Setup: []string{
			"AdGuard Home has no limited logins, so this needs the one you sign in with. It could change every setting in AdGuard Home.",
			"The controller uses it only for the actions on this page, and only while your vault is open.",
		},
		Fields: []Field{{Name: "user", Label: "User name", Help: "The one you sign in to AdGuard Home with"}, {Name: "password", Label: "Password", Help: "", Secret: true}},
		Check:  adguardCheck,
	},
	ReadOnly: adguardLook,
	Fetch:    adguardFetch,
	Updates: func(context.Context, *Client, bool) (*Updates, error) {
		u := &Updates{}
		u.note("AdGuard Home shows its version and updates only to its full login, so look for them in AdGuard Home itself.")
		return u, nil
	},
}

func adguard(ctx context.Context, c *Client, method, path string, in, out any) error {
	user, err := c.Secret("user")
	if err != nil {
		return err
	}
	pass, err := c.Secret("password")
	if err != nil {
		return err
	}
	h := http.Header{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))}}
	var body bytes.Buffer
	if in != nil {
		// It refuses a content type without a body.
		h.Set("Content-Type", "application/json")
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			return err
		}
	}
	b, err := c.Do(ctx, method, "/control/"+path, h, &body)
	if err != nil || out == nil {
		return err
	}
	if json.Unmarshal(b, out) != nil {
		return errors.New("this doesn't look like AdGuard Home")
	}
	return nil
}

type adguardStatus struct {
	Version                    string
	Running                    *bool
	ProtectionEnabled          *bool `json:"protection_enabled"`
	ProtectionDisabledDuration int64 `json:"protection_disabled_duration"` // milliseconds left
}

func adguardCheck(ctx context.Context, c *Client) error {
	var s adguardStatus
	if err := adguard(ctx, c, "GET", "status", nil, &s); err != nil {
		return err
	}
	if s.ProtectionEnabled == nil {
		return errors.New("this doesn't look like AdGuard Home")
	}
	return nil
}

// adguardOpen asks for the status without a login, which AdGuard Home should
// refuse. open is true when it has no password.
func adguardOpen(ctx context.Context, c *Client) (open bool, err error) {
	b, err := c.Do(ctx, "GET", "/control/status", nil, nil)
	if errors.Is(err, ErrAuth) {
		return false, nil
	}
	var s adguardStatus
	if err == nil && (json.Unmarshal(b, &s) != nil || s.ProtectionEnabled == nil) {
		err = errors.New("this doesn't look like AdGuard Home")
	}
	return err == nil, err
}

// dnsPort is a variable for the tests.
var dnsPort = "53"

// adguardOwn is a name that AdGuard Home and other filters answer themselves,
// so it works while the internet is down. The answer is that it doesn't exist.
const adguardOwn = "use-application-dns.net."

// ask sends one DNS question to the system itself.
func ask(ctx context.Context, c *Client, name string) (time.Duration, error) {
	u, err := url.Parse(c.Base)
	if err != nil {
		return 0, err
	}
	var d net.Dialer
	r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return d.DialContext(ctx, network, net.JoinHostPort(u.Hostname(), dnsPort))
	}}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	at := time.Now()
	_, err = r.LookupNetIP(ctx, "ip4", name)
	return time.Since(at), err
}

// silent reports that nothing answered, as opposed to a bad answer.
func silent(err error) bool {
	var d *net.DNSError
	return errors.As(err, &d) && (d.IsTimeout || strings.Contains(d.Err, "refused") || strings.Contains(d.Err, "no route") || strings.Contains(d.Err, "unreachable"))
}

func adguardLook(ctx context.Context, c *Client) error {
	if _, err := adguardOpen(ctx, c); err != nil {
		return err
	}
	if _, err := ask(ctx, c, adguardOwn); silent(err) {
		return errors.New("the web page is there, but nothing answers DNS on port 53 at this address. Enter the address of the machine AdGuard Home runs on, not of a reverse proxy")
	}
	return nil
}

func adguardFetch(ctx context.Context, c *Client) (*Snapshot, error) {
	open, err := adguardOpen(ctx, c)
	if err != nil {
		return nil, err
	}
	s := &Snapshot{}
	if open {
		s.Warn("AdGuard Home has no password, so anyone on your network can change it")
	}
	if _, err := ask(ctx, c, adguardOwn); silent(err) {
		s.Bad("The web page works, but DNS doesn't answer")
		return s, nil
	}
	switch took, err := ask(ctx, c, "example.com."); {
	case err != nil:
		s.Bad("It can't look up internet names, or it doesn't accept questions from the controller")
	default:
		s.Summary = fmt.Sprintf("Answered in %d ms", max(1, took.Milliseconds()))
	}
	return s, nil
}

type adguardRewrite struct {
	Domain  string `json:"domain"`
	Answer  string `json:"answer"`
	Enabled *bool  `json:"enabled,omitempty"`
}

type adguardFilters struct {
	Enabled   bool
	UserRules []string `json:"user_rules"`
}

// adguardRule reads the two plain kinds of rule: ||name^ and @@||name^.
func adguardRule(rule string) (name string, allow, plain bool) {
	rule = strings.TrimSpace(rule)
	rule, allow = strings.CutPrefix(rule, "@@")
	name, a := strings.CutPrefix(rule, "||")
	name, b := strings.CutSuffix(name, "^")
	name = strings.ToLower(name)
	return name, allow, a && b && hostname(name, false)
}

func adguardRead(ctx context.Context, c *Client) (*DNSState, error) {
	var st adguardStatus
	if err := adguard(ctx, c, "GET", "status", nil, &st); err != nil {
		return nil, err
	}
	if st.ProtectionEnabled == nil {
		return nil, errors.New("this doesn't look like AdGuard Home")
	}
	s := &DNSState{Version: strings.TrimPrefix(st.Version, "v"), Blocking: "off", Queries: -1,
		Can: []string{DNSPause, DNSResume, DNSFlush, DNSAdd, DNSEdit, DNSRemove, DNSBlock, DNSUnblock, DNSAllow, DNSUnallow}}
	if *st.ProtectionEnabled {
		s.Blocking = "on"
	} else if st.ProtectionDisabledDuration > 0 {
		s.Blocking, s.Until = "paused", until(st.ProtectionDisabledDuration)
	}
	var f adguardFilters
	if err := adguard(ctx, c, "GET", "filtering/status", nil, &f); err != nil {
		return nil, err
	}
	if !f.Enabled {
		s.note("Filtering is switched off in AdGuard Home's settings, so its block lists and the domains below have no effect.")
	}
	other := 0
	for _, r := range f.UserRules {
		name, allow, plain := adguardRule(r)
		switch {
		case plain && allow:
			s.Allowed = append(s.Allowed, name)
		case plain:
			s.Blocked = append(s.Blocked, name)
		case strings.TrimSpace(r) != "" && !strings.HasPrefix(r, "!") && !strings.HasPrefix(r, "#"):
			other++
		}
	}
	if other > 0 {
		s.note("Custom filtering rules of other kinds: %d. The controller leaves them as they are.", other)
	}
	var list []adguardRewrite
	if err := adguard(ctx, c, "GET", "rewrite/list", nil, &list); err != nil {
		return nil, err
	}
	for _, r := range list {
		n := DNSName{Name: domain(r.Domain), Value: r.Answer, Type: "CNAME", Off: r.Enabled != nil && !*r.Enabled}
		if a, err := netip.ParseAddr(r.Answer); err == nil && a.Is4() {
			n.Type = "A"
		} else if err == nil {
			n.Type = "AAAA"
		}
		// Such as the special answer "A", or spelling that a change must repeat exactly.
		n.Fixed = value(n.Type, n.Value) != nil || r.Answer == "A" || r.Answer == "AAAA" || n.Name != r.Domain
		s.Names = append(s.Names, n)
	}
	// Older versions have no such switch.
	var rs struct{ Enabled *bool }
	if adguard(ctx, c, "GET", "rewrite/settings", nil, &rs) == nil && rs.Enabled != nil && !*rs.Enabled {
		s.note("DNS rewrites are switched off in AdGuard Home, so the names below have no effect.")
	}
	var stats struct {
		Queries int64 `json:"num_dns_queries"`
		Blocked int64 `json:"num_blocked_filtering"`
	}
	if adguard(ctx, c, "GET", "stats", nil, &stats) == nil {
		s.Queries, s.Stopped = stats.Queries, stats.Blocked
	}
	return s, nil
}

func adguardDo(ctx context.Context, c *Client, x DNSChange) error {
	post := func(path string, in any) error { return adguard(ctx, c, "POST", path, in, nil) }
	switch x.Do {
	case DNSPause:
		return post("protection", map[string]any{"enabled": false, "duration": x.Minutes * 60_000})
	case DNSResume:
		return post("protection", map[string]any{"enabled": true})
	case DNSFlush:
		return post("cache_clear", nil)
	case DNSAdd:
		return post("rewrite/add", adguardRewrite{Domain: x.Name, Answer: x.Value})
	case DNSRemove:
		return post("rewrite/delete", adguardRewrite{Domain: x.Name, Answer: x.Value})
	case DNSEdit:
		return adguard(ctx, c, "PUT", "rewrite/update", map[string]adguardRewrite{
			"target": {Domain: x.Name, Answer: x.Value}, "update": {Domain: x.Name, Answer: x.New}}, nil)
	}
	// The rules can only be replaced as a whole, so read them right before.
	var f adguardFilters
	if err := adguard(ctx, c, "GET", "filtering/status", nil, &f); err != nil {
		return err
	}
	allow := x.Do == DNSAllow || x.Do == DNSUnallow
	rules := []string{}
	for _, r := range f.UserRules {
		if name, a, plain := adguardRule(r); (x.Do == DNSUnblock || x.Do == DNSUnallow) && plain && a == allow && name == x.Name {
			continue
		}
		rules = append(rules, r)
	}
	if x.Do == DNSBlock || x.Do == DNSAllow {
		rules = append(rules, map[bool]string{true: "@@"}[allow]+"||"+x.Name+"^")
	}
	return post("filtering/set_rules", map[string]any{"rules": rules})
}
