package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestProcyonControl(t *testing.T) {
	ro := `{"name":"a","annotations":{"readOnlyHint":true}}`
	tool := func(name, acts string) string {
		return `{"name":"` + name + `","annotations":{"readOnlyHint":false},"inputSchema":{"properties":{"action":{"enum":[` + acts + `]}}}}`
	}
	app, vm := tool("app_action", `"start","stop","restart"`), tool("vms_action", `"start","shutdown","reboot"`)
	for tools, want := range map[string]error{
		ro + "," + app + "," + vm: nil,
		ro:                        ErrReadOnly,
		app + "," + tool("app_action", `"start","update"`): ErrTooMuch,
		tool("vms_action", `"start","stop"`):               ErrTooMuch, // stop forces a VM off
		app + "," + tool("app_remove", ``):                 ErrTooMuch,
		app + "," + tool("other", `"start"`):               ErrTooMuch,
		app + `,{"name":"shell"}`:                          ErrTooMuch,
	} {
		if err := Procyon.Control.Check(context.Background(), procyon(t, "["+tools+"]", nil, false)); !errors.Is(err, want) {
			t.Errorf("%s: %v", tools, err)
		}
		// A credential that controls is never accepted for monitoring.
		if err := Procyon.ReadOnly(context.Background(), procyon(t, "["+tools+"]", nil, false)); want != ErrReadOnly && !errors.Is(err, ErrTooPowerful) {
			t.Errorf("read-only check let through %s: %v", tools, err)
		}
	}

	var got []string
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Params struct {
				Name      string
				Arguments map[string]string
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		got = append(got, in.Params.Name+" "+in.Params.Arguments["name"]+" "+in.Params.Arguments["action"])
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"done"}],"isError":`+map[bool]string{true: "true", false: "false"}[in.Params.Arguments["name"] == "bad"]+`}}`)
	})
	act := func(id, a string) error { return Procyon.Control.Act(context.Background(), c, id, a) }
	if act("app/web", Restart) != nil || act("vm/win", Stop) != nil {
		t.Error("an action failed")
	}
	if s := strings.Join(got, ","); s != "app_action web restart,vms_action win shutdown" {
		t.Errorf("sent %s", s)
	}
	if act("app/bad", Stop) == nil || act("app/web", "update") == nil || act("shell/x", Start) == nil || act("web", Start) == nil {
		t.Error("a failed or unknown action counts as done")
	}
	if len(got) != 3 {
		t.Errorf("an unknown action was sent: %v", got)
	}
}

func TestUnraidControl(t *testing.T) {
	for me, want := range map[string]error{
		`{"roles":["VIEWER"],"permissions":[{"resource":"ARRAY","actions":["READ_ANY"]},{"resource":"DOCKER","actions":["UPDATE_ANY"]},{"resource":"VMS","actions":["UPDATE_ANY"]}]}`: nil,
		`{"roles":["VIEWER"],"permissions":[{"resource":"ARRAY","actions":["READ_ANY"]}]}`:                                                                                            ErrReadOnly,
		`{"roles":["ADMIN"],"permissions":[]}`:                                                                                              ErrTooMuch,
		`{"roles":[],"permissions":[{"resource":"DOCKER","actions":["UPDATE_ANY","DELETE_ANY"]}]}`:                                          ErrTooMuch,
		`{"roles":[],"permissions":[{"resource":"ARRAY","actions":["UPDATE_ANY"]}]}`:                                                        ErrReadOnly,
		`{"roles":["VIEWER"],"permissions":[{"resource":"ARRAY","actions":["UPDATE_ANY"]},{"resource":"DOCKER","actions":["UPDATE_ANY"]}]}`: nil,
		`{"roles":["VIEWER"],"permissions":[{"resource":"ARRAY","actions":["DELETE_ANY"]},{"resource":"DOCKER","actions":["UPDATE_ANY"]}]}`: ErrTooMuch,
	} {
		if err := Unraid.Control.Check(context.Background(), unraid(t, map[string]string{"me": `{"me":` + me + `}`})); !errors.Is(err, want) {
			t.Errorf("%s: %v", me, err)
		}
	}
	var got []string
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Query     string
			Variables struct{ ID string }
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		got = append(got, in.Query+" "+in.Variables.ID)
		switch {
		case strings.Contains(in.Query, "{restart("): // an older Unraid
			_, _ = io.WriteString(w, `{"errors":[{"message":"Cannot query field \"restart\" on type \"DockerMutations\"."}]}`)
		case strings.HasPrefix(in.Query, "mutation($id:PrefixedID!){vm"):
			_, _ = io.WriteString(w, `{"data":{"vm":{"x":`+map[bool]string{true: "true", false: "false"}[in.Variables.ID == "s:good"]+`}}}`)
		default:
			_, _ = io.WriteString(w, `{"data":{"docker":{"stop":{"id":"x"}}}}`)
		}
	})
	act := func(id, a string) error { return Unraid.Control.Act(context.Background(), c, id, a) }
	if err := act("container/s:c1", Restart); err != nil {
		t.Error(err)
	}
	if act("vm/s:good", Stop) != nil || act("vm/s:bad", Restart) == nil || act("array/x", Stop) == nil || act("vm/s:good", "forceStop") == nil {
		t.Error("wrong result")
	}
	want := `mutation($id:PrefixedID!){docker{restart(id:$id){id}}} s:c1|mutation($id:PrefixedID!){docker{stop(id:$id){id}}} s:c1|mutation($id:PrefixedID!){docker{start(id:$id){id}}} s:c1|mutation($id:PrefixedID!){vm{stop(id:$id)}} s:good|mutation($id:PrefixedID!){vm{reboot(id:$id)}} s:bad`
	if s := strings.Join(got, "|"); s != want {
		t.Errorf("sent %s", s)
	}
}

func TestProxmoxControl(t *testing.T) {
	pveWait = time.Millisecond
	perms, exit, looks := "", "OK", 0
	var posts []string
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api2/json/access/permissions":
			_, _ = io.WriteString(w, `{"data":{"/vms":{`+perms+`}}}`)
		case r.Method == "POST":
			posts = append(posts, r.URL.Path)
			_, _ = io.WriteString(w, `{"data":"UPID:n1:0001:0002:0003:qmstart:100:den@pve!power:"}`)
		default:
			if looks++; looks%2 == 1 {
				_, _ = io.WriteString(w, `{"data":{"status":"running"}}`)
				return
			}
			_, _ = io.WriteString(w, `{"data":{"status":"stopped","exitstatus":"`+exit+`"}}`)
		}
	})
	c.Secret = func(n string) (string, error) {
		return map[string]string{"tokenId": "den@pve!power", "token": "x"}[n], nil
	}
	for p, want := range map[string]error{
		`"VM.PowerMgmt":1,"VM.Audit":1`:      nil,
		`"VM.Audit":1`:                       ErrReadOnly,
		`"VM.PowerMgmt":1,"VM.Allocate":1`:   ErrTooMuch,
		`"VM.PowerMgmt":1,"Sys.PowerMgmt":1`: ErrTooMuch,
	} {
		perms = p
		if err := Proxmox.Control.Check(context.Background(), c); !errors.Is(err, want) {
			t.Errorf("%s: %v", p, err)
		}
	}
	act := func(id, a string) error { return Proxmox.Control.Act(context.Background(), c, id, a) }
	if act("n1/qemu/100", Stop) != nil || act("n1/lxc/101", Restart) != nil {
		t.Error("an action failed")
	}
	exit = "VM quit/powerdown failed - got timeout"
	if err := act("n1/qemu/100", Stop); err == nil || !strings.Contains(err.Error(), "got timeout") {
		t.Errorf("a failed task: %v", err)
	}
	if act("n1/qemu/100/../../x", Stop) == nil || act("n1/storage/1", Stop) == nil || act("n1/qemu/100", "stop --force") == nil {
		t.Error("an odd guest or action was accepted")
	}
	if s := strings.Join(posts, " "); s != "/api2/json/nodes/n1/qemu/100/status/shutdown /api2/json/nodes/n1/lxc/101/status/reboot /api2/json/nodes/n1/qemu/100/status/shutdown" {
		t.Errorf("sent %s", s)
	}
}

func TestNotItself(t *testing.T) {
	if can("Den-Controller", Stop) != nil || len(can("web", Stop)) != 1 {
		t.Error("wrong actions")
	}
}
