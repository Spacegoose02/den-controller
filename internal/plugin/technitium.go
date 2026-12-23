package plugin

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

func init() {
	Register(Technitium)
	dnsKinds[Technitium.ID] = DNS{Read: technitiumRead, Do: technitiumDo}
}

var Technitium = Kind{
	ID: "technitium", Name: "Technitium DNS", Example: "http://192.168.1.53:5380",
	Setup: []string{
		"In Technitium, open Administration → Users and add a user named den-look with a long random password. Don't add it to any group.",
		"Open Administration → Sessions, choose Create Token, and pick that user.",
		"Copy the token: Technitium shows it once.",
	},
	Fields: []Field{{Name: "token", Label: "API token", Help: "64 letters and digits", Secret: true}},
	Control: &Control{
		Does: "pause blocking, change local names, and block or allow domains",
		Setup: []string{
			"In Technitium, add a second user named den-change, also without groups.",
			"Open Administration → Permissions and click Allowed. Under Add User, pick den-change. Technitium adds it with nothing ticked, so tick View, Modify and Delete, then Save. Do the same for Blocked and Cache.",
			"To pause blocking from here, add it to Settings too, with only View and Modify. Technitium has nothing narrower, so this token could change other settings too. Leave it out if you don't need the pause.",
			"To change local names, open each zone, choose Options → Permissions, and add den-change with View, Modify and Delete ticked.",
			"Open Administration → Sessions and choose Create Token. Change the user name from admin to den-change.",
		},
		Fields: []Field{{Name: "token", Label: "API token", Help: "64 letters and digits", Secret: true}},
		Check:  technitiumCheck,
		Auto:   technitiumAuto,
	},
	ReadOnly: technitiumReadOnly,
	Fetch:    technitiumFetch,
	Updates:  technitiumUpdates,
}

// errDenied means the token is fine, but may not do this.
var errDenied = errors.New("Technitium doesn't allow this token to do that")

func technitiumRaw(ctx context.Context, c *Client, path string, args url.Values) ([]byte, error) {
	tok, err := c.Secret("token")
	if err != nil {
		return nil, err
	}
	return c.Do(ctx, "POST", "/api/"+path, http.Header{
		"Authorization": {"Bearer " + tok}, "Content-Type": {"application/x-www-form-urlencoded"},
	}, strings.NewReader(args.Encode()))
}

// technitium calls the API. It answers with HTTP 200 even when a call fails.
func technitium(ctx context.Context, c *Client, path string, args url.Values, out any) error {
	b, err := technitiumRaw(ctx, c, path, args)
	if err != nil {
		return err
	}
	if err := technitiumError(b); err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

func technitiumError(b []byte) error {
	var r struct{ Status, ErrorMessage string }
	if json.Unmarshal(b, &r) != nil || r.Status == "" {
		return errors.New("this doesn't look like a Technitium DNS server")
	}
	switch {
	case r.Status == "ok":
		return nil
	case r.Status == "invalid-token":
		return ErrAuth
	case r.Status == "2fa-required":
		return errors.New("this account needs its authenticator code too")
	case strings.HasPrefix(r.ErrorMessage, "Access was denied"):
		return errDenied
	}
	return fmt.Errorf("Technitium said: %s", short(r.ErrorMessage))
}

type technitiumRight struct{ CanView, CanModify, CanDelete bool }

type technitiumSession struct {
	Username string
	Info     struct {
		Version         string
		Uptimestamp     time.Time
		DNSServerDomain string
		Permissions     map[string]technitiumRight
	}
}

type technitiumZone struct {
	Name, Type string
	Internal   bool
	Disabled   bool
}

// technitiumZones lists the zones with records of their own that the token may see.
func technitiumZones(ctx context.Context, c *Client) ([]technitiumZone, error) {
	var r struct {
		Response struct{ Zones []technitiumZone }
	}
	if err := technitium(ctx, c, "zones/list", nil, &r); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(r.Response.Zones, func(z technitiumZone) bool {
		return z.Internal || z.Name == "" || z.Type != "Primary" && z.Type != "Forwarder"
	}), nil
}

// technitiumMay reports whether the token may change or delete a zone's
// records. The session doesn't list rights on single zones, so this asks to
// change a record that doesn't exist, which never changes anything.
func technitiumMay(ctx context.Context, c *Client, zone string) (change, remove bool, err error) {
	name := "den-check-" + strings.ToLower(rand.Text()) + "." + zone
	try := func(verb string) (bool, error) {
		err := technitium(ctx, c, "zones/records/"+verb, url.Values{"domain": {name}, "zone": {zone}, "type": {"A"},
			"ipAddress": {"192.0.2.1"}, "newIpAddress": {"192.0.2.2"}}, nil)
		switch {
		case errors.Is(err, errDenied):
			return false, nil
		case err != nil && (strings.Contains(err.Error(), "does not exist") || strings.Contains(err.Error(), "no such record")):
			return true, nil
		case err == nil:
			return true, nil
		}
		return false, err
	}
	if change, err = try("update"); err != nil {
		return
	}
	remove, err = try("delete")
	return
}

func technitiumReadOnly(ctx context.Context, c *Client) error {
	var s technitiumSession
	if err := technitium(ctx, c, "user/session/get", nil, &s); err != nil {
		return err
	}
	if len(s.Info.Permissions) == 0 {
		return ErrUnverified
	}
	for name, p := range s.Info.Permissions {
		if p.CanModify || p.CanDelete {
			return fmt.Errorf("%w: its user may change %s. Make a user without groups", ErrTooPowerful, name)
		}
	}
	zones, err := technitiumZones(ctx, c)
	if errors.Is(err, errDenied) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, z := range zones {
		change, remove, err := technitiumMay(ctx, c, z.Name)
		if err != nil {
			return fmt.Errorf("%w (zone %s: %v)", ErrUnverified, z.Name, err)
		}
		if change || remove {
			return fmt.Errorf("%w: its user may change the zone %s", ErrTooPowerful, z.Name)
		}
	}
	return nil
}

// technitiumMost is the most a control token may have besides rights on zones.
var technitiumMost = map[string]technitiumRight{
	"Settings": {CanModify: true}, // for pausing; deleting would allow restoring a backup
	"Allowed":  {CanModify: true, CanDelete: true},
	"Blocked":  {CanModify: true, CanDelete: true},
	"Cache":    {CanModify: true, CanDelete: true},
}

func technitiumCheck(ctx context.Context, c *Client) error {
	var s technitiumSession
	if err := technitium(ctx, c, "user/session/get", nil, &s); err != nil {
		return err
	}
	able := false
	for name, p := range s.Info.Permissions {
		most := technitiumMost[name]
		if p.CanModify && !most.CanModify || p.CanDelete && !most.CanDelete {
			return fmt.Errorf("%w: its user, %s, has too many rights on %s. Use a token made for den-change", ErrTooMuch, s.Username, name)
		}
		able = able || p.CanModify || p.CanDelete
	}
	if able {
		return nil
	}
	zones, err := technitiumZones(ctx, c)
	if err != nil {
		return err
	}
	var unsure error
	for _, z := range zones {
		change, _, err := technitiumMay(ctx, c, z.Name)
		if change {
			return nil
		}
		if err != nil {
			unsure = fmt.Errorf("%w (zone %s: %v)", ErrUnverified, z.Name, err)
		}
	}
	if unsure != nil {
		return unsure
	}
	if s.Username != technitiumUser {
		return fmt.Errorf("%w: it belongs to the user %s, who may only look. Make a token for den-change instead", ErrReadOnly, s.Username)
	}
	return fmt.Errorf("%w: den-change has no rights yet. In Technitium, open Administration → Permissions → Allowed, add den-change, tick View, Modify and Delete, and click Save. "+
		"Do the same for Blocked and Cache. This token then works", ErrReadOnly)
}

type technitiumStats struct {
	Response struct {
		Stats struct{ TotalQueries, TotalBlocked int64 }
	}
}

func technitiumFetch(ctx context.Context, c *Client) (*Snapshot, error) {
	var ses technitiumSession
	if err := technitium(ctx, c, "user/session/get", nil, &ses); err != nil {
		return nil, err
	}
	s := &Snapshot{Version: ses.Info.Version, Summary: "Answering"}
	var st technitiumStats
	if err := technitium(ctx, c, "dashboard/stats/get", url.Values{"type": {"LastDay"}, "utc": {"true"}}, &st); err == nil {
		s.Summary = share(st.Response.Stats.TotalBlocked, st.Response.Stats.TotalQueries)
	} else if errors.Is(err, ErrAuth) {
		return nil, err
	} else {
		s.Warn("Technitium didn't return its statistics")
	}
	// The web page can work while DNS itself doesn't, so ask it a question.
	err := technitium(ctx, c, "dnsClient/healthCheck", nil, nil)
	switch {
	case errors.Is(err, errDenied):
		s.Warn("The token may not run Technitium's health check, so the controller can't tell whether DNS works")
	case err != nil:
		s.Bad("The web page works, but DNS doesn't answer")
	default:
		err = technitium(ctx, c, "dnsClient/healthCheck", url.Values{"domain": {"example.com"}}, nil)
		// A server that only answers for its own zones refuses this.
		if err != nil && !strings.Contains(err.Error(), "Refused") {
			s.Bad("It can't look up internet names")
		}
	}
	return s, nil
}

func technitiumUpdates(ctx context.Context, c *Client, _ bool) (*Updates, error) {
	u := &Updates{}
	var r struct {
		Response struct {
			DNSServerEnableCheckForUpdate *bool
			UpdateAvailable               bool
			UpdateVersion, CurrentVersion string
		}
	}
	if err := technitium(ctx, c, "user/checkForUpdate", nil, &r); err != nil {
		if errors.Is(err, ErrAuth) {
			return nil, err
		}
		u.note("Technitium couldn't look for a new version: %v.", err)
	}
	if p := r.Response.DNSServerEnableCheckForUpdate; p != nil && !*p {
		u.note("Looking for updates is switched off in Technitium's settings.")
	}
	if r.Response.UpdateAvailable {
		u.Items = append(u.Items, Update{ID: "os/technitium", Kind: "os", Name: "Technitium DNS", From: r.Response.CurrentVersion, To: r.Response.UpdateVersion})
	}
	var apps struct {
		Response struct {
			Apps []struct {
				Name, Version, UpdateVersion string
				UpdateAvailable              bool
			}
		}
	}
	if err := technitium(ctx, c, "apps/list", nil, &apps); err != nil {
		u.note("Technitium didn't list its DNS apps, so their updates are unknown.")
	}
	for _, a := range apps.Response.Apps {
		if a.UpdateAvailable {
			u.Items = append(u.Items, Update{ID: "plugin/" + a.Name, Kind: "plugin", Name: a.Name, From: a.Version, To: a.UpdateVersion})
		}
	}
	return u, nil
}

func technitiumRead(ctx context.Context, c *Client) (*DNSState, error) {
	var ses technitiumSession
	if err := technitium(ctx, c, "user/session/get", nil, &ses); err != nil {
		return nil, err
	}
	may := ses.Info.Permissions
	s := &DNSState{Version: ses.Info.Version, Blocking: "unknown", Queries: -1}

	var set struct {
		Response struct {
			EnableBlocking               *bool
			TemporaryDisableBlockingTill *time.Time
		}
	}
	if err := technitium(ctx, c, "settings/get", nil, &set); err == nil && set.Response.EnableBlocking != nil {
		till := set.Response.TemporaryDisableBlockingTill
		switch {
		case *set.Response.EnableBlocking:
			s.Blocking = "on"
		case till != nil && till.After(time.Now()):
			s.Blocking, s.Until = "paused", till.Unix()
		default:
			s.Blocking = "off"
		}
		if may["Settings"].CanModify {
			s.Can = append(s.Can, DNSPause, DNSResume)
		}
	} else if err != nil && !errors.Is(err, errDenied) {
		return nil, err
	}
	if may["Cache"].CanDelete {
		s.Can = append(s.Can, DNSFlush)
	}
	var st technitiumStats
	if technitium(ctx, c, "dashboard/stats/get", url.Values{"type": {"LastDay"}, "utc": {"true"}}, &st) == nil {
		s.Queries, s.Stopped = st.Response.Stats.TotalQueries, st.Response.Stats.TotalBlocked
	}

	for _, x := range []struct {
		section, path string
		into          *[]string
		add, drop     string
	}{{"Blocked", "blocked", &s.Blocked, DNSBlock, DNSUnblock}, {"Allowed", "allowed", &s.Allowed, DNSAllow, DNSUnallow}} {
		p := may[x.section]
		if !p.CanView {
			continue
		}
		b, err := technitiumRaw(ctx, c, x.path+"/export", nil)
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(strings.TrimSpace(string(b)), "{") {
			if err := technitiumError(b); err != nil {
				return nil, err
			}
		}
		for _, l := range strings.Fields(string(b)) {
			*x.into = append(*x.into, domain(l))
		}
		if p.CanModify {
			s.Can = append(s.Can, x.add)
		}
		if p.CanDelete {
			s.Can = append(s.Can, x.drop)
		}
	}

	zones, err := technitiumZones(ctx, c)
	if err != nil && !errors.Is(err, errDenied) {
		return nil, err
	}
	for _, z := range zones {
		var r struct {
			Response struct {
				Records []struct {
					Name, Type, Comments string
					TTL                  int
					Disabled             bool
					RData                struct{ IPAddress, CName string }
				}
			}
		}
		if err := technitium(ctx, c, "zones/records/get", url.Values{"domain": {z.Name}, "zone": {z.Name}, "listZone": {"true"}}, &r); err != nil {
			s.note("The zone %s couldn't be read: %v.", z.Name, err)
			continue
		}
		change, remove, err := technitiumMay(ctx, c, z.Name)
		able := err == nil && change && remove && !z.Disabled
		switch {
		case able:
			s.Zones = append(s.Zones, z.Name)
		case z.Disabled:
			s.note("The zone %s is switched off in Technitium.", z.Name)
		default:
			s.note("The zone %s is read-only here. To change it, give the control user Modify and Delete in that zone's permissions.", z.Name)
		}
		for _, x := range r.Response.Records {
			if x.Type != "A" && x.Type != "AAAA" && x.Type != "CNAME" {
				continue
			}
			v := x.RData.IPAddress
			if x.Type == "CNAME" {
				v = x.RData.CName
			}
			s.Names = append(s.Names, DNSName{Name: domain(x.Name), Type: x.Type, Value: domain(v), Zone: z.Name,
				Off: x.Disabled || z.Disabled, Fixed: !able, TTL: x.TTL, Comment: x.Comments})
		}
	}
	if len(s.Zones) > 0 {
		s.Can = append(s.Can, DNSAdd, DNSEdit, DNSRemove)
	}
	if len(zones) == 0 {
		s.note("No zones to show. To change local names here, make a zone in Technitium, then give the control user View, Modify and Delete in its permissions.")
	}
	return s, nil
}

func technitiumDo(ctx context.Context, c *Client, x DNSChange) error {
	call := func(path string, args url.Values) error { return technitium(ctx, c, path, args, nil) }
	switch x.Do {
	case DNSPause:
		return call("settings/temporaryDisableBlocking", url.Values{"minutes": {strconv.Itoa(x.Minutes)}})
	case DNSResume:
		return call("settings/set", url.Values{"enableBlocking": {"true"}})
	case DNSFlush:
		return call("cache/flush", nil)
	case DNSBlock:
		return call("blocked/add", url.Values{"domain": {x.Name}})
	case DNSUnblock:
		return call("blocked/delete", url.Values{"domain": {x.Name}})
	case DNSAllow:
		return call("allowed/add", url.Values{"domain": {x.Name}})
	case DNSUnallow:
		return call("allowed/delete", url.Values{"domain": {x.Name}})
	}
	a := url.Values{"domain": {x.Name}, "zone": {x.Record.Zone}, "type": {x.Type}}
	field, now := "ipAddress", "newIpAddress"
	if x.Type == "CNAME" {
		field, now = "cname", "cname"
	}
	a.Set(field, x.Value)
	if x.Do != DNSRemove {
		if x.Record.TTL > 0 {
			a.Set("ttl", strconv.Itoa(x.Record.TTL))
		}
		if x.Record.Comment != "" {
			a.Set("comments", x.Record.Comment)
		}
	}
	switch x.Do {
	case DNSAdd:
		return call("zones/records/add", a)
	case DNSRemove:
		return call("zones/records/delete", a)
	case DNSEdit:
		a.Set(now, x.New)
		return call("zones/records/update", a)
	}
	return errors.New("unknown change")
}
