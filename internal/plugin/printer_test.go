package plugin

import (
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// ippAnswer builds a printer's answer. Groups start with an attribute named after their tag.
func ippAnswer(status int, groups ...[]ippAttr) []byte {
	b := ippEncode(0x0200, status, []ippAttr{{ippCharset, "attributes-charset", []any{"utf-8"}}})
	for _, g := range groups {
		b = b[:len(b)-1]
		tag := byte(ippTagPrinter)
		if g[0].name == "job-id" {
			tag = ippTagJob
		}
		b = append(b, tag)
		b = append(b, ippEncode(0x0200, 0, g)[9:]...)
	}
	return b
}

type fakePrinter struct {
	path     string
	attrs    []ippAttr
	jobs     [][]ippAttr
	status   int // what actions get
	old      bool
	got      []int
	users    []string
	jobsDown bool
}

func (f *fakePrinter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	if r.URL.Path != f.path {
		w.WriteHeader(404)
		return
	}
	op := int(binary.BigEndian.Uint16(b[2:]))
	b[2], b[3] = 0, 0
	_, g, err := ippDecode(b)
	if err != nil || r.Header.Get("Content-Type") != "application/ipp" || !strings.HasPrefix(g[0].text("printer-uri"), "ipp://") {
		w.WriteHeader(400)
		return
	}
	switch {
	case f.old && b[0] != 1:
		_, _ = w.Write(ippAnswer(0x0503))
	case op == ippGetPrinter:
		_, _ = w.Write(ippAnswer(0, f.attrs))
	case op == ippGetJobs && f.jobsDown:
		_, _ = w.Write(ippAnswer(0x0403))
	case op == ippGetJobs:
		_, _ = w.Write(ippAnswer(0, f.jobs...))
	default:
		f.got = append(f.got, op, g[0].int("job-id"))
		f.users = append(f.users, g[0].text("requesting-user-name"))
		_, _ = w.Write(ippAnswer(f.status))
	}
}

func printerAttrs(state int, reasons ...any) []ippAttr {
	return []ippAttr{
		{ippEnum, "printer-state", []any{state}},
		{ippKeyword, "printer-state-reasons", reasons},
		{ippName, "printer-make-and-model", []any{"HP OfficeJet"}},
		{ippInteger, "printer-up-time", []any{90000}},
		{ippEnum, "operations-supported", []any{ippCancelJob, ippPause, ippResume, ippIdentify}},
	}
}

func TestPrinter(t *testing.T) {
	f := &fakePrinter{path: "/ipp/printer", old: true, attrs: append(printerAttrs(5, "media-jam-error", "marker-supply-low-warning", "wifi-off-report"),
		ippAttr{ippName, "marker-names", []any{"black ink", "tri-color ink", "yellow ink", "waste"}},
		ippAttr{ippKeyword, "marker-types", []any{"ink", "ink", "ink", "waste-ink"}},
		ippAttr{ippInteger, "marker-levels", []any{8, -3, 100, 95}},
	), jobs: [][]ippAttr{
		{{ippInteger, "job-id", []any{12}}, {ippEnum, "job-state", []any{5}}, {ippName, "job-name", []any{"Letter"}}, {ippName, "job-originating-user-name", []any{"sam"}}, {ippInteger, "job-impressions-completed", []any{2}}},
		{{ippInteger, "job-id", []any{13}}, {ippEnum, "job-state", []any{3}}},
		{{ippInteger, "job-id", []any{9}}, {ippEnum, "job-state", []any{9}}},
	}}
	c := client(t, f.ServeHTTP)
	s, err := Printer.Fetch(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Guests) != 3 || s.Guests[0].State != "problem" || s.Guests[1].ID != "job/12" || s.Guests[1].Detail != "From sam, 2 printed" || s.Guests[2].Name != "Job 13" || s.Guests[2].State != "waiting" {
		t.Errorf("guests %+v", s.Guests)
	}
	if !has(s, "bad", "jammed") || !has(s, "warn", "Black ink is low, 8%") || !has(s, "warn", "Waste is 95% full") || len(s.Issues) != 3 {
		t.Errorf("issues %+v", s.Issues)
	}
	if len(s.Supplies) != 4 || s.Supplies[1].Level != -1 || s.Supplies[2].State != "ok" || !s.Supplies[3].Waste {
		t.Errorf("supplies %+v", s.Supplies)
	}
	if s.Summary != "Stopped, 2 jobs" || s.Nodes[0].Uptime != 90000 {
		t.Errorf("%q %+v", s.Summary, s.Nodes)
	}

	// Paused is a choice, not a problem. The other form of supply levels.
	f.attrs = append(printerAttrs(5, "paused"),
		ippAttr{ippKeyword, "printer-supply", []any{"type=toner;class=supplyThatIsConsumed;unit=impressions;maxcapacity=2000;level=1000;", "type=wasteToner;class=receptacleThatIsFilled;unit=percent;maxcapacity=100;level=25;"}})
	f.jobs, f.jobsDown = nil, true
	s, err = Printer.Fetch(context.Background(), c)
	if err != nil || len(s.Issues) != 0 || s.Guests[0].State != "stopped" || !slices.Equal(s.Guests[0].Actions, []string{Start, Identify}) || s.Summary != "Paused, queue not shown" {
		t.Errorf("paused: %v %+v", err, s)
	}
	if len(s.Supplies) != 2 || s.Supplies[0].Level != 50 || s.Supplies[0].Name != "Toner" || s.Supplies[1].State != "ok" {
		t.Errorf("supplies %+v", s.Supplies)
	}

	c.Secret = func(string) (string, error) { return "sam", nil }
	act := func(id, a string) error { return Printer.Control.Act(context.Background(), c, id, a) }
	if act("job/12", Cancel) != nil || act("printer", Stop) != nil || act("printer", Start) != nil || act("printer", Identify) != nil {
		t.Error("an action failed")
	}
	if act("job/12", Stop) == nil || act("printer", Cancel) == nil || act("job/x", Cancel) == nil || act("job/-1", Cancel) == nil || act("12", Cancel) == nil {
		t.Error("an odd action was accepted")
	}
	if want := []int{ippCancelJob, 12, ippPause, 0, ippResume, 0, ippIdentify, 0}; !slices.Equal(f.got, want) || f.users[0] != "sam" {
		t.Errorf("sent %v as %v", f.got, f.users)
	}
	f.status = 0x0403
	if err := act("job/12", Cancel); err == nil || !strings.Contains(err.Error(), "sent under the name") {
		t.Errorf("refused: %v", err)
	}
	f.status = 0x0406
	if err := act("job/12", Cancel); err == nil || !strings.Contains(err.Error(), "any more") {
		t.Errorf("gone: %v", err)
	}
	if err := Printer.Control.Check(context.Background(), c); err != nil {
		t.Error(err)
	}
	f.attrs = f.attrs[:4]
	if Printer.Control.Check(context.Background(), c) == nil {
		t.Error("a printer without commands can be controlled")
	}
}

func TestNotAPrinter(t *testing.T) {
	for _, body := range []string{"", "<!doctype html>hello", "\x02\x00\x00\x00\x00\x00\x00\x01\x04\x21\x00"} {
		c := client(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
		if _, err := Printer.Fetch(context.Background(), c); err == nil || !strings.Contains(err.Error(), "look like a printer") {
			t.Errorf("%q: %v", body, err)
		}
	}
}

func FuzzIPP(f *testing.F) {
	f.Add(ippAnswer(0, printerAttrs(3, "none")))
	f.Fuzz(func(_ *testing.T, b []byte) { _, _, _ = ippDecode(b) })
}

// Only kinds that never send a secret may skip the question about http.
func TestHasSecret(t *testing.T) {
	for _, k := range Kinds() {
		if k.HasSecret() == (k.ID == "printer") {
			t.Errorf("%s: %v", k.ID, k.HasSecret())
		}
	}
}
