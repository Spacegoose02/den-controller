package plugin

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	technitiumUser  = "den-change"
	technitiumToken = "den-controller"
)

var technitiumAuto = &AutoControl{
	Text: "Sign in to Technitium once as an administrator. The controller then makes a user named den-change, gives it only the rights " +
		"it needs on Allowed, Blocked, Cache, Settings and all your zones, and makes a token for it. Your password is used " +
		"once and never stored. After you add a zone in Technitium, do this again to include it.",
	Fields: []Field{
		{Name: "user", Label: "Technitium user name", Help: "An administrator, usually admin"},
		{Name: "password", Label: "Technitium password", Help: "Used once, never stored", Secret: true},
		{Name: "code", Label: "Authenticator code", Help: "Only if this account uses one", Optional: true},
	},
	Do: technitiumSetup,
}

// technitiumRights is what den-change gets on each section. It has to stay
// within technitiumMost.
var technitiumRights = []struct {
	section string
	right   technitiumRight
}{
	{"Allowed", technitiumRight{true, true, true}},
	{"Blocked", technitiumRight{true, true, true}},
	{"Cache", technitiumRight{true, true, true}},
	{"Settings", technitiumRight{true, true, false}},
}

// technitiumSetup makes the control user, its rights and its token with an
// administrator's login, and signs that login out again.
func technitiumSetup(ctx context.Context, c *Client) (secrets map[string]string, did string, err error) {
	in := url.Values{"includeInfo": {"true"}}
	for field, arg := range map[string]string{"user": "user", "password": "pass", "code": "totp"} {
		v, err := c.Secret(field)
		if err != nil {
			return nil, "", err
		}
		if v != "" {
			in.Set(arg, v)
		}
	}
	// No token yet, so nothing is sent as one.
	as := func(tok string) *Client {
		return &Client{Base: c.Base, HTTP: c.HTTP, Secret: func(string) (string, error) { return tok, nil }}
	}
	var login struct {
		Token string
		technitiumSession
	}
	if err := technitium(ctx, as("none"), "user/login", in, &login); err != nil {
		return nil, "", err
	}
	if login.Token == "" {
		return nil, "", errors.New("Technitium sent no session")
	}
	admin := as(login.Token)
	// Cleaning up has to work even when time ran out.
	after := func(path string, args url.Values) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		technitium(ctx, admin, path, args, nil)
	}
	defer after("user/logout", nil)
	if p := login.Info.Permissions["Administration"]; !p.CanModify || !p.CanDelete {
		return nil, "", errors.New("this account isn't a Technitium administrator")
	}

	var users struct {
		Response struct{ Users []struct{ Username string } }
	}
	if err := technitium(ctx, admin, "admin/users/list", nil, &users); err != nil {
		return nil, "", err
	}
	if !slices.ContainsFunc(users.Response.Users, func(u struct{ Username string }) bool { return u.Username == technitiumUser }) {
		// Nobody signs in with this password, so nobody needs to know it.
		if err := technitium(ctx, admin, "admin/users/create", url.Values{"user": {technitiumUser}, "displayName": {"Den Controller"}, "pass": {rand.Text() + rand.Text()}}, nil); err != nil {
			return nil, "", err
		}
		defer func() {
			if err != nil {
				after("admin/users/delete", url.Values{"user": {technitiumUser}})
			}
		}()
	}

	for _, r := range technitiumRights {
		if err := technitiumGrant(ctx, admin, "admin/permissions/", url.Values{"section": {r.section}}, r.right); err != nil {
			return nil, "", fmt.Errorf("the rights on %s: %w", r.section, err)
		}
	}
	zones, err := technitiumZones(ctx, admin)
	if err != nil {
		return nil, "", err
	}
	names := []string{}
	for _, z := range zones {
		if err := technitiumGrant(ctx, admin, "zones/permissions/", url.Values{"zone": {z.Name}}, technitiumRight{true, true, true}); err != nil {
			return nil, "", fmt.Errorf("the rights on the zone %s: %w", z.Name, err)
		}
		names = append(names, z.Name)
	}

	// Tokens from an earlier setup go once the new one works.
	old, err := technitiumTokens(ctx, admin)
	if err != nil {
		return nil, "", err
	}
	var made struct{ Response struct{ Token string } }
	if err := technitium(ctx, admin, "admin/sessions/createToken", url.Values{"user": {technitiumUser}, "tokenName": {technitiumToken}}, &made); err != nil {
		return nil, "", err
	}
	if made.Response.Token == "" {
		return nil, "", errors.New("Technitium sent no token")
	}
	if err := technitiumCheck(ctx, as(made.Response.Token)); err != nil {
		now, _ := technitiumTokens(ctx, admin)
		for _, t := range now {
			if !slices.Contains(old, t) {
				after("admin/sessions/delete", url.Values{"partialToken": {t}})
			}
		}
		return nil, "", err
	}
	for _, t := range old {
		after("admin/sessions/delete", url.Values{"partialToken": {t}})
	}
	did = "no zones yet"
	if len(names) > 0 {
		did = "zones: " + strings.Join(names, ", ")
	}
	return map[string]string{"token": made.Response.Token}, did, nil
}

// technitiumTokens lists the tokens that setups have made, by the short form
// that deletes them.
func technitiumTokens(ctx context.Context, admin *Client) ([]string, error) {
	var r struct {
		Response struct {
			Sessions []struct{ Username, PartialToken, TokenName string }
		}
	}
	err := technitium(ctx, admin, "admin/sessions/list", nil, &r)
	var out []string
	for _, s := range r.Response.Sessions {
		if s.Username == technitiumUser && s.TokenName == technitiumToken {
			out = append(out, s.PartialToken)
		}
	}
	return out, err
}

// technitiumGrant sets den-change's rights in one list. Technitium replaces the
// whole list of users, so everybody else's row is sent back as it was. Rights
// of groups aren't sent, which leaves them alone.
func technitiumGrant(ctx context.Context, c *Client, path string, at url.Values, r technitiumRight) error {
	var now struct {
		Response struct {
			UserPermissions []struct {
				Username string
				technitiumRight
			}
		}
	}
	if err := technitium(ctx, c, path+"get", at, &now); err != nil {
		return err
	}
	row := func(name string, r technitiumRight) []string {
		return []string{name, strconv.FormatBool(r.CanView), strconv.FormatBool(r.CanModify), strconv.FormatBool(r.CanDelete)}
	}
	rows := row(technitiumUser, r)
	for _, u := range now.Response.UserPermissions {
		if u.Username == technitiumUser {
			if u.technitiumRight == r {
				return nil
			}
			continue
		}
		if strings.Contains(u.Username, "|") {
			return fmt.Errorf("the user name %s can't be sent back safely", u.Username)
		}
		rows = append(rows, row(u.Username, u.technitiumRight)...)
	}
	set := url.Values{"userPermissions": {strings.Join(rows, "|")}}
	for k, v := range at {
		set[k] = v
	}
	return technitium(ctx, c, path+"set", set, nil)
}
