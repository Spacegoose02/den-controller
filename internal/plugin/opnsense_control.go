package plugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/Spacegoose02/den-controller/internal/undo"
)

func init() {
	firewallKinds[OPNsense.ID] = Firewall{Read: opnFirewall, Try: opnTry, Keep: opnKeep, Undo: opnUndo}
}

var opnChanges = Control{
	Does: "add and remove addresses in the firewall's lists",
	Setup: []string{
		"Sign in to OPNsense as root, over SSH or at its console, and choose 8 for a shell. Paste the commands below. They put a small helper on the firewall that takes back a change when nobody keeps it in time. The last lines say whether it worked. If nothing happens, press Ctrl+C and paste them again.",
		"In OPNsense, open System → Access → Users and add a second user such as den-control, with a scrambled password. Don't put it in the admins group, and leave the read-only user as it is.",
		"Under Privileges, choose only these two: Den Controller: Undo, and Firewall: Alias: Edit. Save.",
		"Press the ticket icon next to the user to create an API key, and enter it here.",
	},
	Script: undo.Commands(),
	Fields: opnFields,
	Check:  opnControl,
}

func opnAuth(c *Client) (http.Header, error) {
	key, err := c.Secret("key")
	if err != nil {
		return nil, err
	}
	secret, err := c.Secret("secret")
	if err != nil {
		return nil, err
	}
	return http.Header{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte(key+":"+secret))}}, nil
}

// opnPost asks for a change. Only a control credential may do that.
func opnPost(ctx context.Context, c *Client, path string, in, out any) error {
	h, err := opnAuth(c)
	if err != nil {
		return err
	}
	h["Content-Type"] = []string{"application/json"}
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	b, err = c.Do(ctx, "POST", "/api/"+path, h, io.Reader(bytes.NewReader(b)))
	var status *StatusError
	if errors.As(err, &status) {
		var x struct{ ErrorMessage string }
		if json.Unmarshal(status.Body, &x) == nil && x.ErrorMessage != "" {
			return fmt.Errorf("OPNsense says: %s", short(x.ErrorMessage))
		}
	}
	if err != nil {
		return err
	}
	if json.Unmarshal(b, out) != nil {
		return errors.New("OPNsense gave an answer that the controller doesn't understand")
	}
	return nil
}

const opnAliases = "/ui/firewall/alias"

// opnControl accepts a user that can use the undo helper and edit aliases, and
// open nothing else.
func opnControl(ctx context.Context, c *Client) error {
	pages, err := opnPages(ctx, c)
	if err != nil {
		return err
	}
	var extra []string
	logout, aliases := false, false
	for _, p := range pages {
		switch {
		case p.url == "/index.php?logout":
			logout = true
		case p.url == opnAliases, strings.HasPrefix(p.url, opnAliases+"/"):
			aliases = true
		case !slices.Contains(opnLook, p.url):
			extra = append(extra, p.name)
		}
	}
	switch {
	case len(extra) > 0:
		return fmt.Errorf("%w: it can open %s. Give the user only the privileges listed in the steps", ErrTooMuch, few(extra))
	case !logout:
		return errors.New("the controller can't tell what this key may do")
	case !aliases:
		return fmt.Errorf("%w: give its user the privilege Firewall: Alias: Edit", ErrReadOnly)
	}
	h, err := opnHelper(ctx, c)
	switch {
	case errors.Is(err, ErrAuth):
		return errors.New("this key can't use the undo helper: paste the commands on the firewall, then give the user the privilege Den Controller: Undo")
	case err != nil:
		return err
	case !h.Ready:
		return errors.New("the undo helper on the firewall isn't ready: paste its commands again")
	}
	// Firewall: Aliases opens the same page, but can't change anything. A POST
	// without any alias in it is refused before it does something.
	var a struct{ Result string }
	if err := opnPost(ctx, c, "firewall/alias/setItem/none", struct{}{}, &a); err != nil {
		if errors.Is(err, ErrAuth) {
			return fmt.Errorf("%w: give its user the privilege Firewall: Alias: Edit, not Firewall: Aliases", ErrReadOnly)
		}
		return err
	}
	return nil
}

type opnUndoState struct {
	Status, Message string
	Version         int
	Ready, Open     bool
	ID              string
	Left            int
	Last            struct {
		ID, Result string
		At         int64
	}
}

func opnHelper(ctx context.Context, c *Client) (h opnUndoState, err error) {
	if err = opnGet(ctx, c, "denundo/service/status", &h); err == nil && h.Status != "ok" {
		err = fmt.Errorf("the undo helper on the firewall doesn't work: %s", cmp.Or(short(h.Message), "it gave no reason"))
	}
	return
}

func opnFirewall(ctx context.Context, c *Client) (*FirewallState, error) {
	h, err := opnHelper(ctx, c)
	if err != nil {
		return nil, err
	}
	s := &FirewallState{Ready: h.Ready && h.Version == 1, Lists: []AddressList{}}
	if h.Open {
		s.Open = &FirewallOpen{ID: h.ID, Left: h.Left}
	}
	if h.Last.Result != "" {
		s.Last = &FirewallLast{ID: h.Last.ID, Result: h.Last.Result, At: h.Last.At}
	}
	var x struct {
		Aliases struct{ Alias json.RawMessage }
	}
	if err := opnGet(ctx, c, "firewall/alias/export", &x); err != nil {
		return nil, err
	}
	var all map[string]struct{ Enabled, Name, Type, Content, Description string }
	if err := json.Unmarshal(x.Aliases.Alias, &all); err != nil && string(x.Aliases.Alias) != "[]" { // PHP's empty map
		return nil, errors.New("OPNsense gave a list of aliases that the controller doesn't understand")
	}
	for id, a := range all {
		if a.Type != "host" && a.Type != "network" { // the others aren't plain lists of addresses
			continue
		}
		s.Lists = append(s.Lists, AddressList{ID: id, Name: a.Name, About: a.Description, Off: a.Enabled == "0", Nets: a.Type == "network",
			Items: strings.Fields(a.Content)})
	}
	slices.SortFunc(s.Lists, func(a, b AddressList) int {
		return cmp.Or(natural(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
	return s, nil
}

var (
	opnUUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	opnID   = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

func opnTry(ctx context.Context, c *Client, x FirewallChange) error {
	if !opnUUID.MatchString(x.List) { // OPNsense would add a list with a new ID
		return errors.New("this list can't be changed from here")
	}
	var h struct{ Status, Message, ID string }
	if err := opnPost(ctx, c, fmt.Sprintf("denundo/service/start/%d", FirewallTry), struct{}{}, &h); err != nil {
		return err
	}
	if h.Status != "started" || !opnID.MatchString(h.ID) {
		return fmt.Errorf("the undo helper didn't start, so nothing was changed: %s", cmp.Or(short(h.Message), "it gave no reason"))
	}
	var set struct {
		Result      string
		Validations json.RawMessage
	}
	body := map[string]any{"alias": map[string]string{"content": strings.Join(x.Items(), "\n")}}
	err := opnPost(ctx, c, "firewall/alias/setItem/"+x.List, body, &set)
	if err == nil && set.Result != "saved" {
		_ = opnKeep(ctx, c, h.ID) // nothing changed, so only the timer has to stop
		var why map[string]any
		_ = json.Unmarshal(set.Validations, &why)
		for _, v := range why {
			return fmt.Errorf("OPNsense refused the change: %s", short(fmt.Sprint(v)))
		}
		return errors.New("OPNsense refused the change")
	}
	if err == nil {
		var a struct{ Status string }
		if err = opnPost(ctx, c, "firewall/alias/reconfigure", struct{}{}, &a); err == nil && a.Status != "ok" {
			err = errors.New("OPNsense saved the change, but didn't start using it")
		}
	}
	if err != nil {
		// If this gets lost too, the timer does the same a little later.
		_ = opnUndo(ctx, c, h.ID)
		return fmt.Errorf("%w. The firewall takes the change back", err)
	}
	return nil
}

func opnKeep(ctx context.Context, c *Client, id string) error { return opnSettle(ctx, c, "keep", id) }
func opnUndo(ctx context.Context, c *Client, id string) error { return opnSettle(ctx, c, "undo", id) }

func opnSettle(ctx context.Context, c *Client, what, id string) error {
	if !opnID.MatchString(id) {
		return errors.New("this change is no longer open")
	}
	var a struct{ Status, Message string }
	if err := opnPost(ctx, c, "denundo/service/"+what+"/"+id, struct{}{}, &a); err != nil {
		return err
	}
	if a.Status == "failed" {
		return errors.New(cmp.Or(short(a.Message), "the undo helper gave no reason"))
	}
	return nil
}
