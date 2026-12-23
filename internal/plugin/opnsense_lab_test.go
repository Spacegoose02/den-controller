package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Spacegoose02/den-controller/internal/undo"
)

// TestOPNsenseLab tries the plugin on a real OPNsense: the test firewall that
// internal/undo/lab/lab.py prepares. DEN_LAB_KEYS names the file with its keys.
func TestOPNsenseLab(t *testing.T) {
	file := os.Getenv("DEN_LAB_KEYS")
	if file == "" {
		t.Skip("needs the test firewall")
	}
	const base, own = "https://192.168.1.1", "192.168.1.50"
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]map[string]string
	if err := json.Unmarshal(b, &keys); err != nil {
		t.Fatal(err)
	}
	cert, err := Probe(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	as := func(user string) *Client {
		return &Client{Base: base, HTTP: NewHTTP(cert.Fingerprint), Secret: func(n string) (string, error) { return keys[user][n], nil }}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Minute)
	defer cancel()
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}

	// The commands from the page, pasted at once at the prompt of root's own
	// shell. More than once, because a terminal can drop part of a paste.
	for range 5 {
		out, err := paste(ctx, undo.Commands())
		if err != nil || !strings.Contains(out, `"ready":true`) {
			t.Fatalf("the commands: %v\n%s", err, out[max(0, len(out)-1500):])
		}
	}

	// The rights.
	must("the read-only key", OPNsense.ReadOnly(ctx, as("denread")))
	must("the control key", OPNsense.Control.Check(ctx, as("denlist")))
	if err := OPNsense.ReadOnly(ctx, as("denlist")); !errors.Is(err, ErrTooPowerful) {
		t.Errorf("the control key passes for read-only: %v", err)
	}
	must("the control key that also switches rules", OPNsense.Control.Check(ctx, as("denctl")))
	if err := OPNsense.Control.Check(ctx, as("denread")); !errors.Is(err, ErrReadOnly) {
		t.Errorf("a key that can only look: %v", err)
	}
	s, err := OPNsense.Fetch(ctx, as("denread"))
	must("reading its state", err)
	text, _ := json.MarshalIndent(s, "", " ")
	t.Logf("%s", text)

	// A list, and a rule that keeps everything on it away from the firewall.
	lab := as("denctl")
	c := as("denlist")
	read := func() (*FirewallState, AddressList) {
		t.Helper()
		c.HTTP.CloseIdleConnections()
		s, err := opnFirewall(ctx, c)
		must("reading the lists", err)
		for _, l := range s.Lists {
			if l.Name == "lab_list" {
				return s, l
			}
		}
		return s, AddressList{}
	}
	if _, l := read(); l.ID == "" {
		var a struct{ Result, Status string }
		must("adding a list", opnPost(ctx, lab, "firewall/alias/addItem", map[string]any{"alias": map[string]string{
			"enabled": "1", "name": "lab_list", "type": "host", "content": "198.51.100.1\nlocalhost", "description": "Lab, <b>& more</b>"}}, &a))
		must("using it", opnPost(ctx, lab, "firewall/alias/reconfigure", struct{}{}, &a))
		must("adding a rule", opnPost(ctx, lab, "firewall/filter/addRule", map[string]any{"rule": map[string]string{
			"enabled": "1", "action": "block", "quick": "1", "interface": "lan", "direction": "in", "ipprotocol": "inet", "protocol": "any",
			"source_net": "lab_list", "destination_net": "any", "sequence": "1", "description": "keeps out lab_list"}}, &a))
		if a.Result != "saved" {
			t.Fatalf("the rule: %+v", a)
		}
		must("using it", opnPost(ctx, lab, "firewall/filter/apply", struct{}{}, &a))
	}
	table := func() string {
		out, _ := exec.CommandContext(ctx, "ssh", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR",
			"root@192.168.1.1", "pfctl -t lab_list -T show").Output()
		return string(out)
	}
	try := func(do, address string) error {
		t.Helper()
		s, l := read()
		x := &FirewallChange{Do: do, List: l.ID, Address: address}
		must("preparing "+address, x.Prepare(s))
		return opnTry(ctx, c, x)
	}
	ended := func(want string) {
		t.Helper()
		for end := time.Now().Add(150 * time.Second); time.Now().Before(end); time.Sleep(time.Second) {
			c.HTTP.CloseIdleConnections()
			look, cancel := context.WithTimeout(ctx, 4*time.Second)
			h, err := opnHelper(look, c)
			cancel()
			if err == nil && !h.Open {
				if h.Last.Result != want {
					t.Fatalf("the change ended as %q, not %q", h.Last.Result, want)
				}
				return
			}
		}
		t.Fatal("the change is still open")
	}

	_, l := read()
	before := l.Items
	if !slices.Contains(before, "198.51.100.1") || !slices.Contains(before, "localhost") || l.About != "Lab, <b>& more</b>" {
		t.Errorf("the list: %+v", l)
	}
	if slices.Contains(before, "198.51.100.7") { // from the run before
		must("removing", try(ListRemove, "198.51.100.7"))
		s, _ := read()
		must("keeping", opnKeep(ctx, c, s.Open.ID))
	}

	must("adding", try(ListAdd, "198.51.100.7"))
	s2, l := read()
	if s2.Open == nil || !slices.Contains(l.Items, "198.51.100.7") || !strings.Contains(table(), "198.51.100.7") {
		t.Fatalf("the change isn't in use: %+v %+v %s", s2.Open, l, table())
	}
	must("keeping", opnKeep(ctx, c, s2.Open.ID))
	ended("kept")

	must("removing", try(ListRemove, "198.51.100.1"))
	if s2, _ = read(); strings.Contains(table(), "198.51.100.1\n") {
		t.Errorf("still in use: %s", table())
	}
	must("undoing", opnUndo(ctx, c, s2.Open.ID))
	ended("undone")
	if _, l = read(); !slices.Contains(l.Items, "198.51.100.1") || !strings.Contains(table(), "198.51.100.1\n") {
		t.Errorf("not back: %+v %s", l, table())
	}

	// The real danger: a change that shuts this controller out.
	err = try(ListAdd, own)
	t.Logf("shutting ourselves out: %v", err)
	c.HTTP.CloseIdleConnections()
	look, stop := context.WithTimeout(ctx, 5*time.Second)
	if _, err := opnHelper(look, c); err == nil {
		t.Error("the change didn't shut us out, so this proves nothing")
	}
	stop()
	ended("expired")
	if _, l = read(); slices.Contains(l.Items, own) || strings.Contains(table(), own) {
		t.Errorf("still shut out: %+v %s", l, table())
	}

	// The same for a rule. The list may hold our own address while its rule is
	// off, and turning the rule on shuts us out.
	r := as("denctl")
	rule := func() FirewallRule {
		t.Helper()
		r.HTTP.CloseIdleConnections()
		s, err := opnFirewall(ctx, r)
		must("reading the rules", err)
		for _, x := range s.Rules {
			if x.Name == "keeps out lab_list" {
				return x
			}
		}
		t.Fatalf("the rule isn't there: %+v %v", s.Rules, s.Notes)
		return FirewallRule{}
	}
	loaded := func() bool {
		out, _ := exec.CommandContext(ctx, "ssh", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR",
			"root@192.168.1.1", "pfctl -sr").Output()
		return strings.Contains(string(out), "<lab_list>")
	}
	flip := func(do string) error {
		t.Helper()
		s, err := opnFirewall(ctx, r)
		must("reading the rules", err)
		x := &FirewallChange{Do: do, Rule: rule().ID}
		must("preparing the rule", x.Prepare(s))
		t.Log(x.Say())
		return opnTry(ctx, r, x)
	}
	keep := func() {
		t.Helper()
		h, err := opnHelper(ctx, r)
		must("looking", err)
		must("keeping", opnKeep(ctx, r, h.ID))
		ended("kept")
	}
	if s, _ := read(); s.Rules != nil || s.Forwards != nil || s.Networks != nil || len(s.Notes) != 3 {
		t.Errorf("a key without the right shows rules: %+v %v", s.Rules, s.Notes)
	}
	t.Logf("%+v", rule())
	if !rule().On {
		must("turning the rule on", flip(RuleOn))
		keep()
	}
	must("turning the rule off", flip(RuleOff))
	if loaded() {
		t.Error("the rule is still loaded")
	}
	h, err := opnHelper(ctx, r)
	must("looking", err)
	must("undoing", opnUndo(ctx, r, h.ID))
	ended("undone")
	if !rule().On || !loaded() {
		t.Error("the rule isn't back")
	}
	must("turning the rule off", flip(RuleOff))
	keep()
	must("adding ourselves", try(ListAdd, own))
	keep()
	t.Logf("turning on the rule that shuts us out: %v", flip(RuleOn))
	r.HTTP.CloseIdleConnections()
	look, stop = context.WithTimeout(ctx, 5*time.Second)
	if _, err := opnHelper(look, r); err == nil {
		t.Error("the rule didn't shut us out, so this proves nothing")
	}
	stop()
	ended("expired")
	if rule().On || loaded() {
		t.Error("the rule that shuts us out is still on")
	}
	must("removing ourselves", try(ListRemove, own))
	keep()
	must("turning the rule on", flip(RuleOn))
	keep()

	// A port forward, from the network outside to a web page on this computer.
	page := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "it's the lab") }))
	_ = page.Listener.Close()
	if page.Listener, err = net.Listen("tcp", own+":8088"); err != nil {
		t.Fatal(err)
	}
	page.Start()
	defer page.Close()
	outside := func() bool {
		out, _ := exec.CommandContext(ctx, "ip", "netns", "exec", "outside", "python3", "-c",
			"import urllib.request; print(urllib.request.urlopen('http://192.0.2.2:8080/', timeout=4).read().decode())").Output()
		return strings.Contains(string(out), "it's the lab")
	}
	forward := func() FirewallRule {
		t.Helper()
		r.HTTP.CloseIdleConnections()
		s, err := opnFirewall(ctx, r)
		must("reading the port forwards", err)
		for _, x := range s.Forwards {
			if x.Name == "lab forward" {
				return x
			}
		}
		return FirewallRule{}
	}
	if forward().ID == "" {
		var a struct{ Result, Status string }
		must("adding a port forward", opnPost(ctx, r, "firewall/d_nat/addRule", map[string]any{"rule": map[string]any{
			"disabled": "1", "interface": "wan", "ipprotocol": "inet", "protocol": "tcp", "destination": map[string]string{"network": "wanip", "port": "8080"},
			"target": own, "local-port": "8088", "pass": "pass", "descr": "lab forward"}}, &a))
		if a.Result != "saved" {
			t.Fatalf("the port forward: %+v", a)
		}
	}
	f := forward()
	t.Logf("%+v", f)
	turn := func(do string) {
		t.Helper()
		s, err := opnFirewall(ctx, r)
		must("reading the port forwards", err)
		x := &FirewallChange{Do: do, Forward: f.ID}
		must("preparing the port forward", x.Prepare(s))
		t.Log(x.Say())
		must("switching it", opnTry(ctx, r, x))
		if s, err = opnFirewall(ctx, r); err != nil || !x.Done(s) {
			t.Fatalf("it doesn't show: %v", err)
		}
	}
	if f.On {
		turn(RuleOff)
		keep()
	}
	if outside() {
		t.Error("the page can be reached without the port forward")
	}
	turn(RuleOn)
	if !outside() {
		t.Error("the port forward doesn't work")
	}
	h, err = opnHelper(ctx, r)
	must("looking", err)
	must("undoing", opnUndo(ctx, r, h.ID))
	ended("undone")
	if forward().On || outside() {
		t.Error("the port forward is still there")
	}
	turn(RuleOn)
	keep()
	turn(RuleOff)
	keep()
	if outside() {
		t.Error("the port forward still works after turning it off")
	}

	// The firewall refuses its rules, so nothing may be changed on top of that.
	// The next reload that works removes this file.
	if out, err := exec.CommandContext(ctx, "ssh", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR",
		"root@192.168.1.1", "touch /tmp/rules.debug.error").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := try(ListAdd, "198.51.100.9"); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("a change on top of rules that don't load: %v", err)
	}
	var applied struct{ Status string }
	must("reloading", opnPost(ctx, r, "firewall/filter/apply", struct{}{}, &applied))
	if h, err := opnHelper(ctx, r); err != nil || h.unloaded() {
		t.Errorf("after a reload that works: %+v %v", h, err)
	}

	// OPNsense's own refusal, for something Prepare would have stopped.
	s2, l = read()
	bad := &FirewallChange{Do: ListAdd, List: l.ID, Address: "not an address!", To: l}
	if err := opnTry(ctx, c, bad); err == nil || !strings.Contains(err.Error(), "refused the change") {
		t.Errorf("a bad address: %v", err)
	}
	ended("kept")
}

// paste types text into root's shell on the test firewall and returns what the
// terminal showed.
func paste(ctx context.Context, text string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	ssh := exec.CommandContext(ctx, "ssh", "-tt", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR", "root@192.168.1.1", "/bin/csh")
	in, err := ssh.StdinPipe()
	if err != nil {
		return "", err
	}
	out, err := ssh.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := ssh.Start(); err != nil {
		return "", err
	}
	var all strings.Builder
	pasted := false
	b := make([]byte, 4096)
	for {
		n, err := out.Read(b)
		all.Write(b[:n])
		if s := all.String(); !pasted && (strings.Contains(s, "# ") || strings.Contains(s, "% ")) {
			pasted = true
			go func() { _, _ = in.Write([]byte(text + "exit\n")) }()
		}
		if err != nil {
			return all.String(), ssh.Wait()
		}
	}
}
