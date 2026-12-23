package plugin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDNSPrepare(t *testing.T) {
	const own = "den.home.arpa"
	s := func() *DNSState {
		return &DNSState{Can: []string{DNSPause, DNSResume, DNSFlush, DNSAdd, DNSEdit, DNSRemove, DNSBlock, DNSUnblock, DNSAllow},
			Blocking: "on", Zones: []string{"home.arpa", "lab.home.arpa"}, Blocked: []string{"ads.example.com"},
			Names: []DNSName{{Name: "nas.home.arpa", Type: "A", Value: "192.168.1.10", Zone: "home.arpa", TTL: 60},
				{Name: own, Type: "A", Value: "192.168.1.2", Zone: "home.arpa"}, {Name: "x.home.arpa", Type: "CNAME", Value: "nas.home.arpa", Fixed: true}}}
	}
	for _, x := range []struct {
		c  DNSChange
		ok bool
	}{
		{DNSChange{Do: DNSPause, Minutes: 5}, true},
		{DNSChange{Do: DNSPause}, false}, // never without an end
		{DNSChange{Do: DNSPause, Minutes: 5000}, false},
		{DNSChange{Do: DNSResume}, false},
		{DNSChange{Do: DNSUnallow, Name: "a.example.com"}, false}, // not in Can
		{DNSChange{Do: "shutdown"}, false},
		{DNSChange{Do: DNSBlock, Name: " Tracker.Example.com. "}, true},
		{DNSChange{Do: DNSBlock, Name: "ads.example.com"}, false}, // already
		{DNSChange{Do: DNSBlock, Name: "com"}, false},
		{DNSChange{Do: DNSBlock, Name: "a.com^\n||b.com"}, false},
		{DNSChange{Do: DNSBlock, Name: own}, false},
		{DNSChange{Do: DNSBlock, Name: "home.arpa"}, false}, // holds the controller's name
		{DNSChange{Do: DNSAdd, Name: "tv.home.arpa", Type: "a", Value: "192.168.1.20"}, true},
		{DNSChange{Do: DNSAdd, Name: "tv.home.arpa", Type: "A", Value: "fd00::1"}, false},
		{DNSChange{Do: DNSAdd, Name: "tv.home.arpa", Type: "TXT", Value: "hi"}, false},
		{DNSChange{Do: DNSAdd, Name: "tv.example.com", Type: "A", Value: "192.168.1.20"}, false}, // no such zone
		{DNSChange{Do: DNSAdd, Name: "nas.home.arpa", Type: "CNAME", Value: "tv.home.arpa"}, false},
		{DNSChange{Do: DNSAdd, Name: "*.home.arpa", Type: "A", Value: "192.168.1.20"}, false}, // would answer for the controller
		{DNSChange{Do: DNSAdd, Name: "a." + own, Type: "A", Value: "192.168.1.20"}, false},
		{DNSChange{Do: DNSAdd, Name: "*.lab.home.arpa", Type: "A", Value: "192.168.1.20"}, true},
		{DNSChange{Do: DNSEdit, Name: own, Type: "A", Value: "192.168.1.2", New: "192.168.1.3"}, false},
		{DNSChange{Do: DNSRemove, Name: own, Type: "A", Value: "192.168.1.2"}, false},
		{DNSChange{Do: DNSRemove, Name: "nas.home.arpa", Type: "A", Value: "192.168.1.99"}, false}, // changed meanwhile
		{DNSChange{Do: DNSRemove, Name: "x.home.arpa", Type: "CNAME", Value: "nas.home.arpa"}, false},
		{DNSChange{Do: DNSEdit, Name: "nas.home.arpa", Type: "A", Value: "192.168.1.10", New: "192.168.1.11"}, true},
	} {
		if err := x.c.Prepare(s(), own); (err == nil) != x.ok {
			t.Errorf("%+v: %v", x.c, err)
		}
	}
	c := DNSChange{Do: DNSAdd, Name: "a.lab.home.arpa", Type: "A", Value: "192.168.1.9"}
	if err := c.Prepare(s(), own); err != nil || c.Record.Zone != "lab.home.arpa" {
		t.Errorf("%v %+v", err, c)
	}
	// Taking back a removal restores the lifetime too.
	c = DNSChange{Do: DNSRemove, Name: "nas.home.arpa", Type: "A", Value: "192.168.1.10"}
	if err := c.Prepare(s(), own); err != nil {
		t.Fatal(err)
	}
	if u, ok := c.Undo(); !ok || u.Do != DNSAdd || u.Record.TTL != 60 {
		t.Errorf("%+v", u)
	}
	c = DNSChange{Do: DNSEdit, Value: "1", New: "2"}
	if u, _ := c.Undo(); u.Value != "2" || u.New != "1" {
		t.Errorf("%+v", u)
	}
}

// technitiumFake answers with rights and lets the token change zones if asked.
func technitiumFake(t *testing.T, rights string, zone string, posts *[]string) *Client {
	return client(t, func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		p := strings.TrimPrefix(r.URL.Path, "/api/")
		if posts != nil {
			*posts = append(*posts, p+"?"+r.PostForm.Encode())
		}
		if r.Header.Get("Authorization") != "Bearer secret" || r.URL.RawQuery != "" {
			io.WriteString(w, `{"status":"invalid-token"}`)
			return
		}
		switch p {
		case "user/session/get":
			io.WriteString(w, `{"status":"ok","info":{"version":"15.6.2","permissions":{`+rights+`}}}`)
		case "zones/list":
			io.WriteString(w, `{"status":"ok","response":{"zones":[{"name":"home.arpa","type":"Primary"},{"name":"0.in-addr.arpa","type":"Primary","internal":true}]}}`)
		case "zones/records/get":
			io.WriteString(w, `{"status":"ok","response":{"records":[{"name":"nas.home.arpa","type":"A","ttl":60,"comments":"hi","rData":{"ipAddress":"192.168.1.10"}},{"name":"home.arpa","type":"SOA","rData":{}}]}}`)
		case "zones/records/update", "zones/records/delete":
			io.WriteString(w, `{"status":"error","errorMessage":"`+zone+`"}`)
		case "settings/get":
			io.WriteString(w, `{"status":"ok","response":{"enableBlocking":false,"temporaryDisableBlockingTill":"`+time.Now().Add(time.Minute).Format(time.RFC3339Nano)+`"}}`)
		case "dashboard/stats/get":
			io.WriteString(w, `{"status":"ok","response":{"stats":{"totalQueries":200,"totalBlocked":50}}}`)
		case "blocked/export":
			io.WriteString(w, "ads.example.com\r\nb.example.com\r\n")
		case "allowed/export":
		case "dnsClient/healthCheck":
			if r.PostForm.Get("domain") != "" {
				io.WriteString(w, `{"status":"error","errorMessage":"RCODE: ServerFailure"}`)
				return
			}
			io.WriteString(w, `{"status":"ok"}`)
		default:
			io.WriteString(w, `{"status":"ok"}`)
		}
	})
}

const (
	denied  = "Access was denied."
	missing = "Cannot delete record: no such record exists."
	look    = `"Dashboard":{"canView":true},"Blocked":{"canView":true}`
	most    = `"Settings":{"canView":true,"canModify":true},"Blocked":{"canView":true,"canModify":true,"canDelete":true},"Allowed":{"canView":true,"canModify":true,"canDelete":true},"Cache":{"canDelete":true}`
)

func TestTechnitiumCredentials(t *testing.T) {
	ctx := context.Background()
	for _, x := range []struct {
		rights, zone string
		read, act    error
	}{
		{look, denied, nil, ErrReadOnly},
		{look, missing, ErrTooPowerful, nil}, // rights on a single zone don't show in the session
		{look, "Something new.", ErrUnverified, ErrUnverified},
		{"", denied, ErrUnverified, ErrReadOnly},
		{most, missing, ErrTooPowerful, nil},
		{look + `,"Apps":{"canModify":true}`, denied, ErrTooPowerful, ErrTooMuch},
		{look + `,"Settings":{"canModify":true,"canDelete":true}`, denied, ErrTooPowerful, ErrTooMuch},
		{look + `,"Zones":{"canModify":true}`, denied, ErrTooPowerful, ErrTooMuch},
	} {
		c := technitiumFake(t, x.rights, x.zone, nil)
		if err := Technitium.ReadOnly(ctx, c); !errors.Is(err, x.read) {
			t.Errorf("read-only %s %s: %v", x.rights, x.zone, err)
		}
		if err := Technitium.Control.Check(ctx, c); !errors.Is(err, x.act) {
			t.Errorf("control %s %s: %v", x.rights, x.zone, err)
		}
	}
	bad := technitiumFake(t, look, denied, nil)
	bad.Secret = func(string) (string, error) { return "other", nil }
	if _, err := Technitium.Fetch(ctx, bad); !errors.Is(err, ErrAuth) {
		t.Error(err)
	}
}

func TestTechnitium(t *testing.T) {
	ctx := context.Background()
	var posts []string
	c := technitiumFake(t, most, missing, &posts)
	s, err := Technitium.Fetch(ctx, c)
	if err != nil || s.Summary != "200 questions in 24 hours, 25% blocked" || len(s.Issues) != 1 || s.Issues[0].Level != "bad" {
		t.Errorf("%v %+v", err, s)
	}
	d, _ := DNSOf("technitium")
	v, err := d.Read(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if v.Blocking != "paused" || v.Until == 0 || !slices.Equal(v.Blocked, []string{"ads.example.com", "b.example.com"}) || len(v.Names) != 1 || v.Names[0].Fixed || len(v.Can) != 10 {
		t.Errorf("%+v", v)
	}
	x := DNSChange{Do: DNSEdit, Name: "nas.home.arpa", Type: "A", Value: "192.168.1.10", New: "192.168.1.11"}
	if err := x.Prepare(v, ""); err != nil {
		t.Fatal(err)
	}
	d.Do(ctx, c, x)
	if got := posts[len(posts)-1]; got != "zones/records/update?comments=hi&domain=nas.home.arpa&ipAddress=192.168.1.10&newIpAddress=192.168.1.11&ttl=60&type=A&zone=home.arpa" {
		t.Error(got)
	}
	v, err = d.Read(ctx, technitiumFake(t, most, denied, nil))
	if err != nil || !v.Names[0].Fixed || slices.Contains(v.Can, DNSAdd) {
		t.Errorf("a zone without rights: %v %+v", err, v)
	}
}

func TestAdGuardWatch(t *testing.T) {
	defer func(p string) { dnsPort = p }(dnsPort)
	dnsPort = "1" // nothing listens there
	open := false
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("watching sent a login")
		}
		if !open {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, `{"version":"v1.0.3","protection_enabled":true}`)
	})
	if len(AdGuard.Fields) != 0 {
		t.Error("the always group must not hold AdGuard Home's login")
	}
	if err := AdGuard.ReadOnly(context.Background(), c); err == nil {
		t.Error("accepted an address without DNS")
	}
	s, err := AdGuard.Fetch(context.Background(), c)
	if err != nil || len(s.Issues) != 1 || s.Issues[0].Level != "bad" {
		t.Errorf("%v %+v", err, s)
	}
	open = true
	if s, err := AdGuard.Fetch(context.Background(), c); err != nil || len(s.Issues) != 2 {
		t.Errorf("%v %+v", err, s)
	}
}

func TestAdGuardRule(t *testing.T) {
	for rule, want := range map[string]string{"||ads.example.com^": "ads.example.com", "@@||a.example.com^": "+a.example.com",
		"||a.example.com^$important": "", "/ads/": "", "! note": "", "0.0.0.0 a.example.com": "", "||*.example.com^": ""} {
		name, allow, plain := adguardRule(rule)
		if allow {
			name = "+" + name
		}
		if plain != (want != "") || plain && name != want {
			t.Errorf("%s: %s %v", rule, name, plain)
		}
	}
}
