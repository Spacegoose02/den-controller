package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestOPNsenseNetworksLab changes interfaces and VLANs on the test firewall.
// This computer is on its inside, so it sees VLANs as real frames.
func TestOPNsenseNetworksLab(t *testing.T) {
	file := os.Getenv("DEN_LAB_KEYS")
	if file == "" {
		t.Skip("needs the test firewall")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]map[string]string
	if err := json.Unmarshal(b, &keys); err != nil {
		t.Fatal(err)
	}
	const base = "https://192.168.1.1"
	cert, err := Probe(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	as := func(user string) *Client {
		return &Client{Base: base, HTTP: NewHTTP(cert.Fingerprint), Secret: func(n string) (string, error) { return keys[user][n], nil }}
	}
	c := as("denctl")
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	// ssh asks the firewall itself. The outcome of the command doesn't matter.
	ssh := func(command string) string {
		out, _ := exec.CommandContext(ctx, "ssh", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=5",
			"root@192.168.1.1", command).CombinedOutput()
		return string(out)
	}
	revision := regexp.MustCompile(`(?s)<revision>.*?</revision>`)
	settings := func() string {
		t.Helper()
		s := ssh("cat /conf/config.xml")
		if !strings.Contains(s, "</opnsense>") {
			t.Fatalf("the settings: %.200s", s)
		}
		return revision.ReplaceAllString(s, "")
	}
	here := func(command string) error { return exec.CommandContext(ctx, "sh", "-c", command).Run() }
	// answers reports whether the firewall has an address in a VLAN. New
	// networks have no rules, so it answers to ARP only.
	answers := func(vlan, address string) bool {
		dev := "lan" + vlan
		if vlan != "" {
			dev = "lan." + vlan
			if here("ip link show "+dev) != nil {
				must("a VLAN here", here("ip link add link lan name "+dev+" type vlan id "+vlan+" && ip link set "+dev+" up"))
			}
			mine := address[:strings.LastIndex(address, ".")] + ".50/24"
			must("an address here", here("ip addr flush dev "+dev+"; ip addr add "+mine+" dev "+dev))
		}
		_ = here("ip neigh flush dev " + dev + "; ping -c 2 -W 1 -I " + dev + " " + address)
		return here("ip neigh show "+address+" dev "+dev+" | grep -q lladdr") == nil
	}
	defer func() { _ = here("ip link del lan.30") }()

	read := func() *FirewallState {
		t.Helper()
		c.HTTP.CloseIdleConnections()
		s, err := opnFirewall(ctx, c)
		must("reading", err)
		return s
	}
	net := func(name string) Network {
		t.Helper()
		s := read()
		at := slices.IndexFunc(s.Networks, func(n Network) bool { return n.Name == name })
		if at < 0 {
			return Network{}
		}
		return s.Networks[at]
	}
	try := func(x FirewallChange) string {
		t.Helper()
		must("preparing "+x.Do, x.Prepare(read()))
		began := time.Now()
		must(x.Say(), opnTry(ctx, c, &x))
		t.Logf("%s: %.1f s", x.Say(), time.Since(began).Seconds())
		s := read()
		if s.Open == nil || !x.Done(s) {
			t.Fatalf("%s doesn't show: %+v %+v", x.Do, s.Open, s.Networks)
		}
		return s.Open.ID
	}
	ended := func(want string) {
		t.Helper()
		began := time.Now()
		for time.Since(began) < 5*time.Minute {
			c.HTTP.CloseIdleConnections()
			look, cancel := context.WithTimeout(ctx, 4*time.Second)
			h, err := opnHelper(look, c)
			cancel()
			if err == nil && !h.Open {
				if h.Last.Result != want || h.Pending {
					t.Fatalf("the change ended as %q, not %q, waiting: %v", h.Last.Result, want, h.Pending)
				}
				t.Logf("  %s after %.0f s", want, time.Since(began).Seconds())
				return
			}
			time.Sleep(time.Second)
		}
		t.Fatal("the change is still open")
	}
	keep := func(id string) { t.Helper(); must("keeping", opnKeep(ctx, c, id)); ended("kept") }
	undo := func(id string) { t.Helper(); must("undoing", opnUndo(ctx, c, id)); ended("undone") }
	same := func(before string) {
		t.Helper()
		if settings() != before {
			t.Error("the settings differ after the undo")
		}
		if s := ssh("cat /conf/den-undo/network.log"); strings.TrimSpace(s) != "" {
			t.Errorf("the helper said: %s", s)
		}
	}
	device := func(name string) string { return ssh("ifconfig " + name) }

	s := read()
	t.Logf("%+v %v %v", s.Networks, s.Parents, s.Notes)
	if len(s.Networks) < 2 || len(s.Parents) != 2 {
		t.Fatal("the networks don't show")
	}
	port := net("LAN").Device
	if n := net("lab_net"); n.ID != "" { // from a run that didn't finish
		if n.Tag == 0 || n.Locked {
			t.Fatalf("lab_net is odd: %+v", n)
		}
		keep(try(FirewallChange{Do: NetworkRemove, Network: n.ID}))
	}
	c = as("denlist")
	if s := read(); s.Networks != nil || !strings.Contains(strings.Join(s.Notes, " "), "can't change interfaces") {
		t.Errorf("a key without the rights: %+v %v", s.Networks, s.Notes)
	}
	c = as("denctl")
	must("the control key", OPNsense.Control.Check(ctx, c))
	if answers("30", "192.168.30.1") {
		t.Fatal("there is a VLAN 30 already, so this proves nothing")
	}

	// A new network, taken back and then kept.
	add := FirewallChange{Do: NetworkAdd, Parent: port, Tag: 30, Name: "lab_net", Address: "192.168.30.1/24"}
	before := settings()
	id := try(add)
	made := net("lab_net")
	if !answers("30", "192.168.30.1") {
		t.Errorf("the new network doesn't work: %s", device(made.Device))
	}
	undo(id)
	same(before)
	if s := device(made.Device); !strings.Contains(s, "does not exist") || answers("30", "192.168.30.1") {
		t.Errorf("the VLAN is still there after the undo: %s", s)
	}
	keep(try(add))
	made = net("lab_net")
	if !answers("30", "192.168.30.1") {
		t.Error("the new network doesn't work")
	}

	// OPNsense's own refusal changes nothing.
	before = settings()
	twice := add
	twice.Name = "lab_other"
	var refused opnRefusal
	if err := opnTry(ctx, c, &twice); !errors.As(err, &refused) {
		t.Errorf("the same VLAN twice: %v", err)
	}
	ended("kept")
	same(before)

	// Its address.
	id = try(FirewallChange{Do: NetworkAddress, Network: made.ID, Address: "192.168.31.1/24"})
	if !answers("30", "192.168.31.1") || answers("30", "192.168.30.1") {
		t.Errorf("the address didn't change: %s", device(made.Device))
	}
	undo(id)
	same(before)
	if answers("30", "192.168.31.1") || !answers("30", "192.168.30.1") {
		t.Errorf("the address isn't back: %s", device(made.Device))
	}

	// Off and on.
	id = try(FirewallChange{Do: RuleOff, Network: made.ID})
	if answers("30", "192.168.30.1") {
		t.Errorf("it still works while off: %s", device(made.Device))
	}
	undo(id)
	same(before)
	if !answers("30", "192.168.30.1") {
		t.Errorf("it isn't back on: %s", device(made.Device))
	}
	keep(try(FirewallChange{Do: RuleOff, Network: made.ID}))
	before = settings()
	id = try(FirewallChange{Do: RuleOn, Network: made.ID})
	if !answers("30", "192.168.30.1") {
		t.Errorf("it isn't on: %s", device(made.Device))
	}
	undo(id)
	same(before)
	if answers("30", "192.168.30.1") {
		t.Errorf("it runs although its settings say off: %s", device(made.Device))
	}
	keep(try(FirewallChange{Do: RuleOn, Network: made.ID}))

	// Half of a change: saved, but never put to use.
	before = settings()
	started := func() string {
		t.Helper()
		var h struct{ Status, ID string }
		must("starting", opnPost(ctx, c, "denundo/service/start/90", struct{}{}, &h))
		if h.Status != "started" {
			t.Fatalf("the timer: %+v", h)
		}
		return h.ID
	}
	moved := map[string]any{"interface": map[string]string{"type4": "staticv4", "ipaddr": "192.168.32.1/24"}}
	id = started()
	_, err = opnSave(ctx, c, "interfaces/assignment/setItem/"+made.ID, moved)
	must("saving", err)
	if h, err := opnHelper(ctx, c); err != nil || !h.Pending {
		t.Errorf("the change doesn't wait: %+v %v", h, err)
	}
	undo(id)
	same(before)

	// An undo while OPNsense is still busy with the change.
	id = started()
	_, err = opnSave(ctx, c, "interfaces/assignment/setItem/"+made.ID, moved)
	must("saving", err)
	busy := make(chan error, 1)
	other := as("denctl")
	go func() { busy <- opnUse(ctx, other, "assignment") }()
	time.Sleep(300 * time.Millisecond)
	undo(id)
	t.Logf("the change that the undo overtook: %v", <-busy)
	same(before)
	if answers("30", "192.168.32.1") || !answers("30", "192.168.30.1") {
		t.Errorf("the address isn't back: %s", device(made.Device))
	}

	// The real danger: moving the address that everybody uses.
	lan := net("LAN")
	x := FirewallChange{Do: NetworkAddress, Network: lan.ID, Address: "192.168.77.1/24"}
	must("preparing", x.Prepare(read()))
	if err := opnTry(ctx, c, &x); err == nil || !strings.Contains(err.Error(), "cut it off") {
		t.Fatalf("the controller's own way in: %v", err)
	}
	x.On.Address = "" // the controller could be using a name
	short, stop := context.WithTimeout(ctx, 45*time.Second)
	t.Logf("moving the inside: %v", opnTry(short, c, &x))
	stop()
	if answers("", "192.168.1.1") {
		t.Error("the inside didn't move, so this proves nothing")
	}
	ended("expired")
	same(before)
	if !answers("", "192.168.1.1") || !answers("30", "192.168.30.1") {
		t.Error("the inside isn't back")
	}

	// Removing it takes its rules along, and an undo brings them back.
	var a struct{ Result, Status string }
	must("adding a rule", opnPost(ctx, c, "firewall/filter/addRule", map[string]any{"rule": map[string]string{
		"enabled": "1", "action": "pass", "interface": made.ID, "direction": "in", "ipprotocol": "inet", "protocol": "any",
		"source_net": "any", "destination_net": "any", "sequence": "50", "description": "lab_net rule"}}, &a))
	must("using it", opnPost(ctx, c, "firewall/filter/apply", struct{}{}, &a))
	rules := func() bool { return strings.Contains(ssh("pfctl -sr"), "on "+made.Device+" ") }
	if !rules() {
		t.Error("the rule isn't loaded")
	}
	before = settings()
	id = try(FirewallChange{Do: NetworkRemove, Network: made.ID})
	if s := device(made.Device); !strings.Contains(s, "does not exist") || rules() || strings.Contains(settings(), "lab_net") {
		t.Errorf("it isn't gone: %s", s)
	}
	undo(id)
	same(before)
	if !answers("30", "192.168.30.1") || !rules() {
		t.Errorf("it isn't back: %s", device(made.Device))
	}

	// A power cut while the change is open, with half of the next one waiting.
	id = try(FirewallChange{Do: NetworkAddress, Network: made.ID, Address: "192.168.31.1/24"})
	_, err = opnSave(ctx, c, "interfaces/assignment/setItem/"+made.ID, moved)
	must("saving", err)
	ssh("fsync /conf/config.xml /var/lib/php/tmp/interfaces.todo")
	cut, stop := context.WithTimeout(ctx, 10*time.Second)
	_ = exec.CommandContext(cut, "ssh", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "root@192.168.1.1", "reboot -qn").Run()
	stop()
	ended("restarted")
	for end := time.Now().Add(4 * time.Minute); strings.Contains(ssh("sh -c 'flock -n -s /var/run/booting true || echo starting'"), "starting") && time.Now().Before(end); {
		time.Sleep(3 * time.Second)
	}
	if settings() != before {
		t.Error("the settings differ after the power cut")
	}
	if !answers("30", "192.168.30.1") || answers("30", "192.168.31.1") {
		t.Errorf("after the power cut: %s", device(made.Device))
	}

	keep(try(FirewallChange{Do: NetworkRemove, Network: made.ID}))
	if s := settings(); strings.Contains(s, "lab_net") || answers("30", "192.168.30.1") {
		t.Error("it isn't gone")
	}
}
