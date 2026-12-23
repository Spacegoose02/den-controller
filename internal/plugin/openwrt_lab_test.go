package plugin

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"
)

// TestOpenWrtLab tries the plugin on a real OpenWrt that nobody needs. Its LAN
// bridge br-lan has the ports eth0, through which this test reaches it, and
// eth1. Paste the commands from the page there first. DEN_LAB_OPENWRT holds its
// address and DEN_LAB_PASSWORD the password that the commands print.
func TestOpenWrtLab(t *testing.T) {
	base := os.Getenv("DEN_LAB_OPENWRT")
	if base == "" {
		t.Skip("needs a test device")
	}
	secrets := map[string]string{"username": "den-control", "password": os.Getenv("DEN_LAB_PASSWORD")}
	c := &Client{Base: base, HTTP: NewHTTP(""), Secret: func(n string) (string, error) { return secrets[n], nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	k, _ := SwitchOf("openwrt")
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	look := func() (*SwitchState, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		c.HTTP.CloseIdleConnections()
		return k.Read(ctx, c)
	}
	must("the check", wrtChanges.Check(ctx, c))
	read := func() *SwitchState {
		t.Helper()
		for range 20 {
			if s, err := look(); err == nil {
				return s
			}
			time.Sleep(time.Second)
		}
		t.Fatal("the device doesn't answer")
		return nil
	}
	try := func(x SwitchChange) string {
		t.Helper()
		x.Bridge = "br-lan"
		must(x.Do, x.Prepare(read()))
		must(x.Say(), k.Try(ctx, c, &x))
		s := read()
		if s.Open == nil || !x.Done(s) {
			t.Fatalf("%s doesn't show: %+v", x.Say(), s)
		}
		return s.Open.ID
	}
	ended := func(id, how string, within time.Duration) {
		t.Helper()
		for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(time.Second) {
			if s, err := look(); err == nil && s.Open == nil && s.Last != nil && s.Last.ID == id && s.Last.Result == how && s.Bridges[0].Live {
				return
			}
		}
		t.Fatalf("the change didn't end as %s", how)
	}
	port := func(name string) SwitchPort {
		t.Helper()
		b := read().Bridges[0]
		return b.Ports[slices.IndexFunc(b.Ports, func(p SwitchPort) bool { return p.Name == name })]
	}

	if len(read().Bridges[0].VLANs) == 0 {
		must("keep", k.Keep(ctx, c, try(SwitchChange{Do: SwitchStart})))
	}
	b := read().Bridges[0]
	if _, ok := b.vlan(40); !ok {
		must("keep", k.Keep(ctx, c, try(SwitchChange{Do: SwitchAdd, VLAN: 40})))
	}
	before := port("eth1")
	id := try(SwitchChange{Do: SwitchPortSet, Port: "eth1", Untagged: 40, Tagged: []int{1}})
	must("undo", k.Undo(ctx, c, id))
	ended(id, "undone", time.Minute)
	if p := port("eth1"); p.Untagged != before.Untagged || !slices.Equal(p.Tagged, before.Tagged) {
		t.Errorf("eth1 is %+v, not %+v", p, before)
	}

	// Cut off the port that leads here. Nobody can keep that.
	x := &SwitchChange{Do: SwitchPortSet, Bridge: "br-lan", Port: "eth0", Tagged: []int{40}}
	must("prepare", x.Prepare(read()))
	must("cut off", k.Try(ctx, c, x))
	if _, err := look(); err == nil {
		t.Error("the change didn't cut this test off")
	}
	for end := time.Now().Add(3 * time.Minute); ; time.Sleep(time.Second) {
		if s, err := look(); err == nil && s.Open == nil {
			if s.Last.Result != "expired" {
				t.Error("it ended as", s.Last.Result)
			}
			break
		} else if time.Now().After(end) {
			t.Fatal("the device didn't come back")
		}
	}

	id = try(SwitchChange{Do: SwitchRemove, VLAN: 40})
	must("keep", k.Keep(ctx, c, id))
	if _, ok := read().Bridges[0].vlan(40); ok {
		t.Error("VLAN 40 is still there")
	}
}
