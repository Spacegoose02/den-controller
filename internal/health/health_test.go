package health

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spacegoose02/den-controller/internal/db"
	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/systems"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

type rig struct {
	*testing.T
	m     *Monitor
	db    *sql.DB
	at    time.Time
	list  []systems.System
	got   []string // titles and bodies that reached ntfy
	links []string
	fail  error
}

func (r *rig) List() ([]systems.System, error) { return r.list, nil }

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "den.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	v, err := vault.Open(d, filepath.Join(t.TempDir(), "k"), dir)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{T: t, db: d, at: time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)}
	r.m = New(d, v, r, "https://den.example.com")
	r.m.now = func() time.Time { return r.at }
	r.m.post = func(_ context.Context, _ ntfy, link string, x message) error {
		if r.fail == nil {
			r.got = append(r.got, x.Title+" / "+x.Body)
			r.links = append(r.links, link)
		}
		return r.fail
	}
	r.add("a", "Tower")
	r.save(func(*Input) {})
	return r
}

func (r *rig) add(id, name string) {
	if _, err := r.db.Exec(`INSERT INTO systems (id,kind,name,url,created_at) VALUES (?,'unraid',?,'x',0)`, id, name); err != nil {
		r.Fatal(err)
	}
	r.list = append(r.list, systems.System{ID: id, Name: name})
}

func (r *rig) save(edit func(*Input)) {
	r.Helper()
	s, err := r.m.Settings()
	if err != nil {
		r.Fatal(err)
	}
	in := Input{Settings: s, NtfyURL: "https://ntfy.example.com", NtfyTopic: "den"}
	in.NtfyOn = true
	edit(&in)
	if err := r.m.Save(in); err != nil {
		r.Fatal(err)
	}
}

// check moves time on by half a minute, and gives system i a new reading. A nil snapshot is an outage.
func (r *rig) check(i int, d *plugin.Snapshot) {
	r.Helper()
	r.at = r.at.Add(30 * time.Second)
	st := &r.list[i].Status
	st.CheckedAt = r.at.Unix()
	st.State, st.Message = "ok", ""
	if d == nil {
		st.State, st.Message = "down", "no answer in time"
	} else {
		st.Data, st.GoodAt = d, st.CheckedAt
	}
	r.turn()
}

func (r *rig) turn() {
	r.Helper()
	if err := r.m.look(context.Background()); err != nil {
		r.Fatal(err)
	}
	if err := r.m.deliver(context.Background()); err != nil && r.fail == nil {
		r.Fatal(err)
	}
}

// heard compares what reached the phone since the last call.
func (r *rig) heard(want ...string) {
	r.Helper()
	if strings.Join(r.got, "\n") != strings.Join(want, "\n") {
		r.Errorf("the phone got %q, want %q", r.got, want)
	}
	r.got = nil
}

func snap(f func(*plugin.Snapshot)) *plugin.Snapshot {
	s := &plugin.Snapshot{Nodes: []plugin.Node{{Name: "tower", Online: true, CPU: 10, Memory: 20}}}
	if f != nil {
		f(s)
	}
	return s
}

func TestOutage(t *testing.T) {
	r := newRig(t)
	r.check(0, snap(nil))
	for range 4 {
		r.check(0, nil)
	}
	r.heard() // not two minutes yet
	r.check(0, nil)
	r.heard("Problem on Tower / Can't be reached: no answer in time")
	for range 10 {
		r.check(0, nil)
	}
	r.heard()
	r.at = r.at.Add(24 * time.Hour)
	r.check(0, nil)
	r.heard("Still a problem on Tower / Can't be reached: no answer in time")
	r.check(0, snap(nil))
	r.heard("Solved on Tower / This is over: Can't be reached: no answer in time")
	r.check(0, snap(nil))
	r.heard()
	if r.links[0] != "https://den.example.com/#/health" {
		t.Errorf("link %q", r.links[0])
	}
}

// A printer that is switched off shows on the page, but doesn't ring.
func TestPrinterOff(t *testing.T) {
	off := systems.System{ID: "p", Name: "Printer", Kind: plugin.Printer.ID, Status: systems.Status{State: "down", Message: "no answer"}}
	if p := problems(off, defaults)["away"]; p.level != "warn" || defaults.wants(Alert{Level: p.level, About: p.about}) {
		t.Errorf("%+v", p)
	}
	off.Kind = "unraid"
	if p := problems(off, defaults)["away"]; p.level != "bad" || !defaults.wants(Alert{Level: p.level, About: p.about}) {
		t.Errorf("%+v", p)
	}
}

func TestIssues(t *testing.T) {
	r := newRig(t)
	hot := func(temp int) *plugin.Snapshot {
		return snap(func(s *plugin.Snapshot) { s.Hot("Disk sda", temp, 45, 55) })
	}
	full := func(p float64) *plugin.Snapshot {
		return snap(func(s *plugin.Snapshot) { s.Full("The array", p, 100) })
	}
	// Once isn't enough, and warm disks are off by default until they get hot.
	r.check(0, full(91))
	r.check(0, snap(nil))
	r.check(0, hot(46))
	r.check(0, hot(47))
	r.check(0, hot(48))
	r.heard()
	if open, _ := r.m.Open(); len(open) != 1 || open[0].Text != "Disk sda is at 48 °C" {
		t.Errorf("the page must show it anyway, with the latest number: %+v", open)
	}
	r.check(0, hot(56))
	r.heard("Problem on Tower / Disk sda is at 56 °C")
	// It has to be gone from three checks.
	r.check(0, snap(nil))
	r.check(0, snap(nil))
	r.check(0, hot(57))
	r.check(0, snap(nil))
	r.check(0, snap(nil))
	r.heard()
	// An outage doesn't mean that it is over.
	r.check(0, nil)
	r.check(0, nil)
	r.check(0, snap(nil))
	r.heard("Solved on Tower / This is over: Disk sda is at 57 °C")

	// A warning that ends in silence when nobody was told about it.
	r.check(0, hot(46))
	r.check(0, hot(46))
	for range 3 {
		r.check(0, snap(nil))
	}
	r.heard()
	r.check(0, full(91))
	r.check(0, full(92))
	r.heard("Warning from Tower / The array is 92% full")
	r.check(0, full(96))
	r.heard("Problem on Tower / The array is 96% full")
	r.check(0, full(93))
	r.check(0, full(96))
	r.heard()
}

func TestPowerCutIsTold(t *testing.T) {
	r := newRig(t)
	r.check(0, snap(func(s *plugin.Snapshot) { s.Report(plugin.AboutUPS, "bad", "Running on UPS battery") }))
	r.heard("Problem on Tower / Running on UPS battery")
	r.check(0, snap(nil))
	r.heard("Solved on Tower / This is over: Running on UPS battery")
}

func TestMuteAndSnooze(t *testing.T) {
	r := newRig(t)
	bad := func() *plugin.Snapshot { return snap(func(s *plugin.Snapshot) { s.Bad("Broken") }) }
	if err := r.m.Mute("a", time.Hour); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		r.check(0, nil)
	}
	r.check(0, snap(nil))
	r.heard() // shut down on purpose, and back
	r.check(0, bad())
	r.check(0, bad())
	r.heard()
	r.at = r.at.Add(time.Hour)
	r.turn()
	r.heard("Problem on Tower / Broken") // still there when the mute ends
	open, _ := r.m.Open()
	if _, err := r.m.Snooze(open[0].ID, 48*time.Hour); err != nil {
		t.Fatal(err)
	}
	r.at = r.at.Add(25 * time.Hour)
	r.check(0, bad())
	r.heard()
	if err := r.m.Event("a", "Tower", "bad", "The shutdown failed"); err != nil {
		t.Fatal(err)
	}
	r.turn()
	r.turn()
	r.heard("Problem on Tower / The shutdown failed")
}

func TestNoWayOut(t *testing.T) {
	r := newRig(t)
	bad := func() *plugin.Snapshot { return snap(func(s *plugin.Snapshot) { s.Bad("Broken") }) }
	r.fail = errors.New("no internet")
	r.check(0, bad())
	r.check(0, bad())
	for range 3 {
		r.check(0, snap(nil))
	}
	r.fail = nil
	r.at = r.at.Add(time.Hour)
	r.turn()
	r.heard("Problem on Tower, now over / Broken") // late, but told
	if r.m.Last().Error != "" {
		t.Error("the old error is still shown")
	}

	// With nowhere to send, old news doesn't wait for the first phone.
	r.save(func(in *Input) { in.NtfyOn = false })
	r.check(0, bad())
	r.check(0, bad())
	r.save(func(in *Input) { in.NtfyOn = true })
	r.turn()
	r.heard()
	if err := r.m.Test(context.Background()); err != nil || len(r.got) != 1 {
		t.Errorf("test: %v %v", err, r.got)
	}
}

func TestManyBecomeOne(t *testing.T) {
	r := newRig(t)
	r.check(0, snap(func(s *plugin.Snapshot) {
		for _, n := range []string{"a", "b", "c", "d"} {
			s.Report(plugin.AboutUPS, "bad", "UPS %s is overloaded", n)
		}
	}))
	if len(r.got) != 1 || !strings.HasPrefix(r.got[0], "4 alerts / Tower: UPS a is overloaded\nTower: UPS b") {
		t.Errorf("%q", r.got)
	}
}

func TestPrivate(t *testing.T) {
	r := newRig(t)
	r.save(func(in *Input) { in.Private = true })
	r.check(0, snap(func(s *plugin.Snapshot) { s.Report(plugin.AboutUPS, "bad", "Running on UPS battery") }))
	r.heard("Den Controller / Something has a problem. Open the controller to see what.")
	if r.links[0] != "" {
		t.Error("the link names the controller's address")
	}
}

func TestRemovedSystem(t *testing.T) {
	r := newRig(t)
	bad := snap(func(s *plugin.Snapshot) { s.Bad("Broken") })
	r.check(0, bad)
	r.check(0, bad)
	r.got = nil
	r.list = nil
	r.db.Exec(`DELETE FROM systems`)
	r.turn()
	r.heard()
	if open, _ := r.m.Open(); len(open) != 0 || len(r.m.pending) != 0 {
		t.Errorf("left behind: %+v %v", open, r.m.pending)
	}
	r.at = r.at.Add(time.Hour)
	r.turn() // its samples are dropped, not an error
}

func TestTokenStaysWithItsServer(t *testing.T) {
	r := newRig(t)
	r.save(func(in *Input) { in.NtfyToken = "tk_secret" })
	r.save(func(in *Input) { in.DownAfter = 5 })
	v, err := r.m.View()
	if err != nil || !v.HasToken || v.DownAfter != 5 {
		t.Fatalf("%v %+v", err, v)
	}
	if b, _ := json.Marshal(v); strings.Contains(string(b), "tk_secret") {
		t.Error("the token is shown")
	}
	in := Input{Settings: v.Settings, NtfyURL: "https://evil.example.com", NtfyTopic: "den"}
	if r.m.Save(in) == nil {
		t.Error("the stored token went to another server")
	}
	in.DropToken = true
	if err := r.m.Save(in); err != nil {
		t.Error(err)
	}
	var raw []byte
	r.db.QueryRow(`SELECT value FROM settings WHERE key=?`, keyNtfy).Scan(&raw)
	if strings.Contains(string(raw), "evil") {
		t.Error("stored without encryption")
	}
}

func TestHistory(t *testing.T) {
	r := newRig(t)
	cpu := func(v float64) *plugin.Snapshot {
		return snap(func(s *plugin.Snapshot) {
			s.Nodes[0].CPU = v
			s.Stores = []plugin.Store{{Name: "disk1", Temp: 40, Used: 1, Total: 4}, {Name: "sleeping"}}
		})
	}
	for i := range 10 { // five minutes, over the end of one slot
		r.check(0, cpu(float64(i*10)))
	}
	for range 240 { // two hours
		r.check(0, cpu(50))
	}
	get := func(rng string) map[string]Series {
		t.Helper()
		h, err := r.m.History("a", rng)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]Series{}
		for _, s := range h.List {
			out[s.Metric+" "+s.Name] = s
		}
		return out
	}
	day := get("day")
	if len(day) != 5 || len(day["cpu "].Points) != 25 {
		t.Fatalf("%+v", day)
	}
	// Readings at 0:30 to 4:30 are in the first slot.
	if p := day["cpu "].Points[0]; p[1] != 40 || p[2] != 0 || p[3] != 80 {
		t.Errorf("first point %v", p)
	}
	week := get("week")
	if p := week["cpu "].Points; len(p) != 2 || p[0][2] != 0 || p[0][3] != 90 || p[1][1] != 50 {
		t.Errorf("hours %v", p)
	}
	if week["used disk1"].Points[0][1] != 25 || week["up "].Points[0][1] != 100 {
		t.Errorf("%+v", week)
	}
	// Old samples go, and hours outlive the five minutes they came from.
	r.at = r.at.Add(9 * 24 * time.Hour)
	r.check(0, nil)
	if len(get("day")) != 0 || len(get("month")["cpu "].Points) != 2 {
		t.Errorf("day %v month %v", get("day"), get("month"))
	}
	var n int
	r.db.QueryRow(`SELECT count(*) FROM health_samples WHERE res=?`, fine).Scan(&n)
	if n != 0 {
		t.Errorf("%d old samples kept", n)
	}
	if _, err := r.db.Exec(`DELETE FROM systems`); err != nil {
		t.Error(err)
	}
	r.db.QueryRow(`SELECT count(*) FROM health_samples`).Scan(&n)
	if n != 0 {
		t.Errorf("%d samples of a removed system kept", n)
	}
}

func dec(s string) []byte { b, _ := b64.DecodeString(s); return b }

// The example in RFC 8291, section 5.
func TestEncrypt(t *testing.T) {
	from, err := ecdh.P256().NewPrivateKey(dec("yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := encrypt([]byte("When I grow up, I want to be a watermelon"),
		dec("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"), dec("BTBZMqHH6r4Tts7J_aSIgg"), from, dec("DGv6ra1nlYgDCS1FRnbzlw"))
	const want = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if err != nil || b64.EncodeToString(got) != want {
		t.Errorf("%v %s", err, b64.EncodeToString(got))
	}
}

func TestPush(t *testing.T) {
	r := newRig(t)
	status := 201
	var auth string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		auth = q.Header.Get("Authorization")
		if b, _ := io.ReadAll(q.Body); q.Header.Get("Content-Encoding") != "aes128gcm" || q.Header.Get("TTL") == "" || len(b) < 100 {
			t.Error("a push service would refuse this")
		}
		w.WriteHeader(status)
	}))
	defer s.Close()
	sub := Subscription{Endpoint: "https://push.example.com/x"}
	sub.Keys.P256dh, sub.Keys.Auth = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4", "BTBZMqHH6r4Tts7J_aSIgg"
	r.db.Exec(`INSERT INTO users (id,handle,name,password,created_at) VALUES (1,x'01','Sam','x',0)`)
	for range 2 { // the same browser again is one device
		if err := r.m.AddDevice(1, "Phone", sub); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range []string{"http://push.example.com/x", "https://", "x"} {
		b := sub
		b.Endpoint = e
		if r.m.AddDevice(1, "x", b) == nil {
			t.Errorf("%q was accepted", e)
		}
	}
	// The real one refuses to reach machines at home.
	d, _ := r.m.devices()
	d[0].endpoint = s.URL
	if err := r.m.pushTo(context.Background(), d[0], []byte("x")); err == nil || !strings.Contains(err.Error(), "push service") {
		t.Errorf("a home address was reached: %v", err)
	}
	k, err := r.m.sender()
	if err != nil {
		t.Fatal(err)
	}
	r.m.push = func(ctx context.Context, d device, b []byte) error {
		d.endpoint = s.URL + "/x"
		return push(ctx, s.Client(), k, d, b, time.Now())
	}
	r.save(func(in *Input) { in.NtfyOn = false })
	if err := r.m.Test(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Check the proof the way a push service does.
	jwt, key, _ := strings.Cut(strings.TrimPrefix(auth, "vapid t="), ", k=")
	p := strings.Split(jwt, ".")
	var claims struct{ Aud, Sub string }
	json.Unmarshal(dec(p[1]), &claims)
	sum := sha256.Sum256([]byte(p[0] + "." + p[1]))
	sig := dec(p[2])
	pub, _ := k.PublicKey.ECDH()
	if claims.Aud != s.URL || claims.Sub != contact || key != b64.EncodeToString(pub.Bytes()) ||
		!ecdsa.Verify(&k.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Errorf("bad proof: %s", auth)
	}
	status = 500
	if r.m.Test(context.Background()) == nil {
		t.Error("a failure passed for success")
	}
	if d, _ := r.m.devices(); d[0].Error == "" || d[0].Sent == 0 {
		t.Errorf("%+v", d)
	}
	status = 410
	r.m.Test(context.Background())
	if d, _ := r.m.devices(); len(d) != 0 {
		t.Error("a browser that said goodbye was kept")
	}
}

func TestPublic(t *testing.T) {
	for a, want := range map[string]bool{"142.250.1.1": true, "2607:f8b0::1": true, "192.168.1.10": false, "10.0.0.1": false, "127.0.0.1": false,
		"::1": false, "169.254.169.254": false, "100.64.0.1": false, "::ffff:192.168.1.1": false, "fd00::1": false, "0.0.0.0": false} {
		if public(netip.MustParseAddr(a)) != want {
			t.Error(a)
		}
	}
}

func TestNtfy(t *testing.T) {
	var got map[string]any
	var auth string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		auth = q.Header.Get("Authorization")
		json.NewDecoder(q.Body).Decode(&got)
		if got["topic"] == "closed" {
			w.WriteHeader(403)
		}
	}))
	defer s.Close()
	x := message{Title: "T", Body: "B", Level: "bad"}
	if err := postNtfy(context.Background(), ntfy{s.URL, "den", "tk_1"}, "https://den.example.com/", x); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer tk_1" || got["title"] != "T" || got["message"] != "B" || got["priority"] != 4.0 || got["click"] != "https://den.example.com/" {
		t.Errorf("%s %v", auth, got)
	}
	if err := postNtfy(context.Background(), ntfy{s.URL, "closed", ""}, "", x); err == nil || !strings.Contains(err.Error(), "token") {
		t.Error(err)
	}
}
