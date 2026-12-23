package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

const vlanID = "0b5d0b1c-6c51-4d3c-9f3a-1f1f4d1c0b"

type opnNet struct {
	id, name, device, parent, tag, address, kind string
	off, locked, bare                            bool // bare: a VLAN without an interface
}

// opnNets is the part of the stand-in OPNsense with its interfaces.
type opnNets struct {
	system          string
	list, saved     []opnNet
	pending, refuse bool
	stuck           bool // it says OK and leaves the change waiting
	no              string
	calls           []string
}

func (o *opnNets) serve(w http.ResponseWriter, method, path string, body []byte) {
	type m = map[string]any
	say := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	if o.no != "" && strings.HasPrefix(path, o.no) {
		w.WriteHeader(403)
		return
	}
	var in struct{ VLAN, Interface map[string]string }
	_ = json.Unmarshal(body, &in)
	page, rest, _ := strings.Cut(path, "/")
	do, id, _ := strings.Cut(rest, "/")
	if (method == "GET") != (do == "searchItem" || do == "getItem") {
		w.WriteHeader(400)
		return
	}
	if method == "POST" {
		o.calls = append(o.calls, path)
	}
	o.list = slices.Clone(o.list) // an undo puts the old one back
	at := slices.IndexFunc(o.list, func(n opnNet) bool { return id != "" && (n.id == id || vlanID+n.tag == id) })
	if do == "setItem" || do == "delItem" || do == "getItem" && id != "" {
		if at < 0 {
			say(m{"result": "failed"})
			return
		}
	}
	if o.refuse && (do == "addItem" || do == "setItem") {
		say(m{"result": "failed", "validations": m{"interface.ipaddr": "Not today."}})
		return
	}
	switch page + "/" + do {
	case "vlan_settings/searchItem":
		rows := []m{}
		for _, n := range o.list {
			if n.tag != "" {
				rows = append(rows, m{"uuid": vlanID + n.tag, "vlanif": n.device + " [" + n.name + "]", "if": n.parent, "%if": n.parent + " (aa:bb)", "tag": n.tag})
			}
		}
		say(m{"rows": rows})
	case "vlan_settings/getItem":
		if id != "" {
			say(m{"vlan": m{"vlanif": o.list[at].device}})
			return
		}
		say(m{"vlan": m{"if": m{"igb1": m{"value": "igb1 (aa:bb) [LAN]", "selected": 0}, "igb0": m{"value": "igb0"}, "vlan01": m{"value": "vlan01"}}, "tag": ""}})
	case "vlan_settings/addItem":
		o.list = append(o.list, opnNet{device: "vlan0" + in.VLAN["tag"], parent: in.VLAN["if"], tag: in.VLAN["tag"], bare: true})
		say(m{"result": "saved", "uuid": vlanID + in.VLAN["tag"]})
	case "vlan_settings/delItem":
		if !o.list[at].bare {
			w.WriteHeader(500)
			say(m{"errorMessage": "This VLAN cannot be deleted because it is assigned as an interface."})
			return
		}
		o.list = slices.Delete(o.list, at, at+1)
		say(m{"result": "deleted"})
	case "assignment/searchItem":
		rows := []m{}
		for _, n := range o.list {
			if !n.bare {
				rows = append(rows, m{"uuid": n.id, "identifier": n.id, "if": n.device, "descr": n.name, "%descr": "x", "enable": map[bool]string{true: "0", false: "1"}[n.off],
					"lock": map[bool]string{true: "1", false: "0"}[n.locked], "type4": n.kind, "%type4": strings.ToUpper(n.kind), "ipaddr": n.address, "type6": ""})
			}
		}
		say(m{"rows": rows})
	case "assignment/addItem":
		at = slices.IndexFunc(o.list, func(n opnNet) bool { return n.device == in.Interface["if"] })
		o.list[at] = opnNet{id: "opt9", name: in.Interface["descr"], device: o.list[at].device, parent: o.list[at].parent, tag: o.list[at].tag,
			address: in.Interface["ipaddr"], kind: in.Interface["type4"], off: in.Interface["enable"] != "1", locked: in.Interface["lock"] != "0"}
		o.pending = true
		say(m{"result": "saved", "uuid": "opt9"})
	case "assignment/setItem":
		if v, ok := in.Interface["ipaddr"]; ok {
			o.list[at].address, o.list[at].kind = v, in.Interface["type4"]
		}
		if v, ok := in.Interface["enable"]; ok {
			o.list[at].off = v == "0"
		}
		o.pending = true
		say(m{"result": "saved"})
	case "assignment/delItem":
		o.list[at].bare, o.pending = true, true
		say(m{"result": "deleted"})
	case "assignment/reconfigure", "vlan_settings/reconfigure":
		o.pending = o.pending && (o.stuck || page != "assignment")
		say(m{"status": "ok"})
	default:
		w.WriteHeader(404)
	}
}

func TestFirewallNetworks(t *testing.T) {
	r := newRig(t)
	r.ready()
	lan := opnNet{id: "lan", name: "LAN", device: "igb1", address: "192.168.1.1/24", kind: "staticv4", locked: true}
	wan := opnNet{id: "wan", device: "igb0", kind: "dhcp"}
	n := &opnNets{system: "26.7.11", list: []opnNet{lan, wan}}
	o := &opn{content: "192.0.2.1", nets: n, menu: `{"Url":"/index.php?logout"},{"Url":"/ui/firewall/alias"},{"Url":"/ui/interfaces/vlan"},{"Url":"/ui/interfaces/assignment"}`}
	ts := httptest.NewServer(o)
	defer ts.Close()
	if _, err := r.s.DB.Exec(`INSERT INTO systems (id,kind,name,url,pin,verified,created_at) VALUES ('s1','opnsense','Firewall',?,'',1,0)`, ts.URL); err != nil {
		t.Fatal(err)
	}
	fw := "/api/systems/s1/firewall"
	r.want(200, "POST", "/api/vault/passphrase", map[string]string{"old": "", "new": "a vault passphrase"})
	r.want(200, "PUT", "/api/systems/s1/control", map[string]any{"secrets": map[string]string{"key": "key", "secret": "opn-secret"}})

	// Without one of the rights, or with an older OPNsense, there is only a note.
	for _, no := range []string{"vlan_settings", "assignment"} {
		n.no = no
		if out := r.want(200, "GET", fw, nil); out["networks"] != nil || !strings.Contains(fmt.Sprint(out["notes"]), "can't change interfaces") {
			t.Error(no, out)
		}
	}
	n.no = ""
	for _, v := range []string{"", "26.7.9", "26.7", "26.1.12_1", "26.7.9p11"} {
		n.system = v
		if out := r.want(200, "GET", fw, nil); out["networks"] != nil || !strings.Contains(fmt.Sprint(out["notes"]), "needs OPNsense") {
			t.Error(v, out)
		}
	}
	n.system = "26.7.11p3"
	out := r.want(200, "GET", fw, nil)
	if l := out["networks"].([]any); len(l) != 2 || l[0].(map[string]any)["address"] != "192.168.1.1/24" || l[1].(map[string]any)["name"] != "WAN" || l[1].(map[string]any)["fixed"] != "DHCP" {
		t.Error(out)
	}
	if fmt.Sprint(out["parents"]) != "[igb0 igb1]" {
		t.Error(out["parents"])
	}

	type m = map[string]any
	do := func(status int, x m) m { return r.want(status, "POST", fw, x) }
	settle := func(what string) { r.want(200, "POST", fw+"/"+what, m{"id": fwChange}) }
	add := func(parent string, tag int, name, address string) m {
		return m{"do": "add-network", "parent": parent, "tag": tag, "name": name, "address": address}
	}
	for _, x := range []m{
		add("igb9", 30, "guests", "192.168.30.1/24"), add("vlan01", 30, "guests", "192.168.30.1/24"), add("igb1", 0, "guests", "192.168.30.1/24"),
		add("igb1", 4095, "guests", "192.168.30.1/24"), add("igb1", 30, "my guests", "192.168.30.1/24"), add("igb1", 30, "lan", "192.168.30.1/24"),
		add("igb1", 30, "", "192.168.30.1/24"), add("igb1", 30, "guests", ""), add("igb1", 30, "guests", "192.168.30.1"), add("igb1", 30, "guests", "192.168.30.0/24"),
		add("igb1", 30, "guests", "192.168.30.255/24"), add("igb1", 30, "guests", "192.168.0.1/16"), add("igb1", 30, "guests", "fd00::1/64"), add("igb1", 30, "guests", "127.0.0.1/8"),
		{"do": "off", "network": "wan"}, {"do": "off", "network": "opt7"}, {"do": "on", "network": "lan"}, {"do": "remove-network", "network": "lan"},
		{"do": "address", "network": "lan", "address": "192.168.1.1/24"}, {"do": "add", "network": "lan"},
	} {
		do(422, x)
	}
	if len(n.calls) != 0 {
		t.Error("a bad change was started:", n.calls)
	}

	out = do(200, add("igb1", 30, "guests", "192.168.30.1/24"))
	if out["open"].(m)["text"] != "Add the network guests (192.168.30.1/24, VLAN 30 on igb1)" || len(n.list) != 3 {
		t.Error(out)
	}
	settle("undo")
	if len(n.list) != 2 {
		t.Error("the network is still there")
	}
	do(200, add("igb1", 30, "guests", " 192.168.30.1/24 "))
	settle("keep")
	do(422, add("igb1", 30, "others", "192.168.31.1/24"))
	do(422, add("igb1", 31, "Guests", "192.168.31.1/24"))
	do(422, add("igb1", 31, "others", "192.168.30.129/25"))

	do(200, m{"do": "address", "network": "opt9", "address": "192.168.31.1/24"})
	settle("keep")
	out = do(200, m{"do": "off", "network": "opt9"})
	if out["open"].(m)["text"] != "Turn off the network guests" || !n.list[2].off {
		t.Error(out)
	}
	settle("undo")

	// OPNsense says no: only the timer stops. It doesn't use the change: undo.
	o.keeps, o.undos, n.refuse = 0, 0, true
	if out = do(422, m{"do": "off", "network": "opt9"}); !strings.Contains(fmt.Sprint(out), "Not today") || o.keeps != 1 || o.undos != 0 {
		t.Error(out, o.keeps, o.undos)
	}
	n.refuse, n.stuck = false, true
	do(422, m{"do": "off", "network": "opt9"})
	if o.undos != 1 || n.list[2].off {
		t.Error("a change that isn't used stayed")
	}
	n.stuck = false

	n.list[2].locked = true
	do(422, m{"do": "remove-network", "network": "opt9"})
	n.list[2].locked, n.calls = false, nil
	out = do(200, m{"do": "remove-network", "network": "opt9"})
	if len(n.list) != 2 || out["open"].(m)["text"] != "Remove the network guests (192.168.31.1/24, VLAN 30 on igb1)" {
		t.Error(out)
	}
	if got := strings.Join(n.calls, " "); got != "assignment/delItem/opt9 assignment/reconfigure vlan_settings/delItem/"+vlanID+"30 vlan_settings/reconfigure" {
		t.Error(got)
	}
	settle("keep")

	// Changes that somebody left waiting in OPNsense.
	n.pending = true
	if out = r.want(200, "GET", fw, nil); !strings.Contains(fmt.Sprint(out["notes"]), "waiting in OPNsense") {
		t.Error(out)
	}
	n.pending = false

	// The address that the controller itself uses.
	n.list[0].address = "127.0.0.1/8"
	if out = do(422, m{"do": "off", "network": "lan"}); !strings.Contains(fmt.Sprint(out), "cut it off") || o.open {
		t.Error(out)
	}
}
