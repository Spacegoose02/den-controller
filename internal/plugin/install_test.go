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

func TestProcyonInstall(t *testing.T) {
	app := `{"name":"app_action","annotations":{"readOnlyHint":false},"inputSchema":{"properties":{"action":{"enum":["start","stop","restart"]}}}}`
	upd := `{"name":"updates_update","annotations":{"readOnlyHint":false},"inputSchema":{"properties":{"app":{"type":"string"}}}}`
	for tools, want := range map[string]error{app + "," + upd: nil, upd: ErrReadOnly, app + "," + upd + `,{"name":"updates_rollback"}`: ErrTooMuch} {
		if err := Procyon.Control.Check(context.Background(), procyon(t, "["+tools+"]", nil, false)); !errors.Is(err, want) {
			t.Errorf("%s: %v", tools, err)
		}
	}
	if err := Procyon.ReadOnly(context.Background(), procyon(t, "["+upd+"]", nil, false)); !errors.Is(err, ErrTooPowerful) {
		t.Errorf("an updating token passes as read-only: %v", err)
	}
	for _, x := range []struct{ tools, id, answer, want string }{
		{app + "," + upd, "app/web", `{"outcome":"updated","text":"fine"}`, ""},
		{app + "," + upd, "app/web", `{"outcome":"current","text":"already"}`, ""},
		{app + "," + upd, "app/web", `{"outcome":"rolled-back","text":"it was unhealthy"}`, "it was unhealthy"},
		{app + "," + upd, "app/web", `{"outcome":"failed","text":"no space"}`, "no space"},
		{app + "," + upd, "app/web", `what`, "understand"},
		{app, "app/web", `{"outcome":"updated"}`, "Start, stop and update"},
		{app + "," + upd, "os/procyon", `{"outcome":"updated"}`, "unknown"},
	} {
		// The slow answer comes as a stream.
		err := Procyon.Control.Install(context.Background(), procyon(t, "["+x.tools+"]", map[string]string{"updates_update": x.answer}, true), x.id)
		if (err == nil) != (x.want == "") || err != nil && !strings.Contains(err.Error(), x.want) {
			t.Errorf("%+v: %v", x, err)
		}
	}
}

func TestUnraidInstall(t *testing.T) {
	unraidGap, unraidLook = time.Millisecond, 200*time.Millisecond
	for _, x := range []struct {
		name, id, after, answer, want string
		status                        int
	}{
		{"updated", "container/s:old", "s:new", `{"data":{"docker":{"updateContainer":{"id":"s:new"}}}}`, "", 200},
		{"download failed", "container/s:old", "s:old", `{"data":{"docker":{"updateContainer":{"id":"s:old"}}}}`, "kept the old container", 200},
		{"error", "container/s:old", "s:old", `{"errors":[{"message":"Failed to update container web"}]}`, "Failed to update", 200},
		{"old version", "container/s:old", "s:old", `{"errors":[{"message":"Cannot query field \"updateContainer\""}]}`, "Update Unraid first", 200},
		{"lost answer, done", "container/s:old", "s:new", `gateway timeout`, "", 504},
		{"lost answer, not done", "container/s:old", "s:old", `gateway timeout`, "lost track", 504},
		{"gone", "container/s:else", "", "", "isn't there", 200},
		{"not a container", "os/unraid", "", "", "unknown", 200},
	} {
		asked := false
		c := client(t, func(w http.ResponseWriter, r *http.Request) {
			var in struct{ Query string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			if strings.HasPrefix(in.Query, "mutation") {
				asked = true
				w.WriteHeader(x.status)
				_, _ = io.WriteString(w, x.answer)
				return
			}
			id := "s:old"
			if asked {
				id = x.after
			}
			_, _ = io.WriteString(w, `{"data":{"docker":{"containers":[{"id":"s:db","names":["/db"]},{"id":"`+id+`","names":["/web"]}]}}}`)
		})
		err := Unraid.Control.Install(context.Background(), c, x.id)
		if (err == nil) != (x.want == "") || err != nil && !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", x.name, err)
		}
		if asked != (x.answer != "") {
			t.Errorf("%s: asked is %v", x.name, asked)
		}
	}
}

func TestCanInstall(t *testing.T) {
	for _, x := range []struct {
		k    Kind
		u    Update
		want bool
	}{
		{Unraid, Update{Kind: "container", Name: "web"}, true},
		{Unraid, Update{Kind: "container", Name: "Den-Controller"}, false},
		{Unraid, Update{Kind: "os", Name: "Unraid"}, false},
		{Procyon, Update{Kind: "app", Name: "web"}, true},
		{Procyon, Update{Kind: "packages", Name: "Server packages"}, false},
		{Proxmox, Update{Kind: "packages", Name: "n1"}, false},
		{Kind{}, Update{Kind: "app"}, false},
	} {
		if x.k.Control.CanInstall(x.u) != x.want {
			t.Errorf("%s %+v", x.k.ID, x.u)
		}
	}
}
