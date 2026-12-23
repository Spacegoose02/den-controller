package plugin

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// setupFake is a Technitium with one zone and an administrator, "boss".
func setupFake(t *testing.T, users string, rights string, calls *[]string) *Client {
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		p := strings.TrimPrefix(r.URL.Path, "/api/")
		if p != "user/login" { // its password must not end up in a failure message
			*calls = append(*calls, p+"?"+r.PostForm.Encode())
		}
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		ok := func(s string) { fmt.Fprintf(w, `{"status":"ok","response":{%s}}`, s) }
		switch {
		case r.URL.RawQuery != "":
			t.Error("something was sent in the address")
		case p == "user/login" && r.PostForm.Get("pass") != " right ":
			io.WriteString(w, `{"status":"error","errorMessage":"Invalid username or password for user: boss"}`)
		case p == "user/login" && r.PostForm.Get("totp") == "":
			io.WriteString(w, `{"status":"2fa-required"}`)
		case p == "user/login":
			io.WriteString(w, `{"status":"ok","token":"admin-session","info":{"permissions":{"Administration":{"canModify":true,"canDelete":true}}}}`)
		case tok == "new-token" && p == "user/session/get":
			fmt.Fprintf(w, `{"status":"ok","username":"den-change","info":{"permissions":{%s}}}`, rights)
		case tok != "admin-session" && tok != "new-token":
			io.WriteString(w, `{"status":"invalid-token"}`)
		case p == "admin/users/list":
			ok(`"users":[` + users + `]`)
		case strings.HasSuffix(p, "permissions/get"):
			ok(`"userPermissions":[{"username":"boss","canView":true,"canModify":true,"canDelete":false}],"groupPermissions":[]`)
		case p == "zones/list":
			ok(`"zones":[{"name":"home.arpa","type":"Primary"},{"name":"copy.example.com","type":"Secondary"}]`)
		case p == "admin/sessions/list":
			ok(`"sessions":[{"username":"den-change","partialToken":"old","tokenName":"den-controller"},{"username":"den-change","partialToken":"mine","tokenName":"by hand"},{"username":"boss","partialToken":"x","tokenName":"den-controller"}]`)
		case p == "admin/sessions/createToken":
			ok(`"token":"new-token"`)
		default:
			ok("")
		}
	})
	return c
}

func with(c *Client, pass, code string) *Client {
	c.Secret = func(n string) (string, error) {
		return map[string]string{"user": "boss", "password": pass, "code": code}[n], nil
	}
	return c
}

func TestTechnitiumSetup(t *testing.T) {
	ctx := context.Background()
	var calls []string
	has := func(s string) bool { return slices.Contains(calls, s) }

	c := setupFake(t, `{"username":"boss"}`, most, &calls)
	for pass, want := range map[string]string{"wrong": "Invalid username", " right ": "authenticator code"} {
		if _, _, err := technitiumSetup(ctx, with(c, pass, "")); err == nil || !strings.Contains(err.Error(), want) {
			t.Error(err)
		}
	}
	if len(calls) != 0 {
		t.Error("something happened without a login", calls)
	}

	out, did, err := technitiumSetup(ctx, with(c, " right ", "123456"))
	if err != nil || out["token"] != "new-token" || did != "zones: home.arpa" {
		t.Fatal(out, did, err)
	}
	for _, want := range []string{
		// Other people's rows stay, and Settings never gets Delete.
		"admin/permissions/set?section=Settings&userPermissions=den-change%7Ctrue%7Ctrue%7Cfalse%7Cboss%7Ctrue%7Ctrue%7Cfalse",
		"zones/permissions/set?userPermissions=den-change%7Ctrue%7Ctrue%7Ctrue%7Cboss%7Ctrue%7Ctrue%7Cfalse&zone=home.arpa",
		"admin/sessions/delete?partialToken=old",
		"user/logout?",
	} {
		if !has(want) {
			t.Errorf("no %s in\n%s", want, strings.Join(calls, "\n"))
		}
	}
	if has("admin/sessions/delete?partialToken=mine") || has("admin/sessions/delete?partialToken=x") || has("admin/users/delete?user=den-change") {
		t.Error("deleted too much")
	}

	// A user who turns out to have too many rights isn't used, and only a user made here is removed.
	for users, removed := range map[string]bool{`{"username":"boss"}`: true, `{"username":"boss"},{"username":"den-change"}`: false} {
		calls = nil
		c := setupFake(t, users, `"Apps":{"canModify":true}`, &calls)
		if _, _, err := technitiumSetup(ctx, with(c, " right ", "1")); err == nil {
			t.Error("accepted a powerful user")
		}
		if has("admin/users/delete?user=den-change") != removed || !has("user/logout?") || has("admin/sessions/delete?partialToken=old") {
			t.Errorf("%s: %v", users, calls)
		}
	}
	for _, r := range technitiumRights {
		if m := technitiumMost[r.section]; r.right.CanModify && !m.CanModify || r.right.CanDelete && !m.CanDelete {
			t.Errorf("%s gets more than the check allows", r.section)
		}
	}
}
