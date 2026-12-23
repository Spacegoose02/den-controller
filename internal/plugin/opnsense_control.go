package plugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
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
	Does: "add and remove addresses in the firewall's lists, turn its rules and port forwards on and off, and add and change interfaces and VLANs",
	Setup: []string{
		"Sign in to OPNsense as root, over SSH or at its console, and choose 8 for a shell. Paste the commands below. They put a small helper on the firewall that takes back a change when nobody keeps it in time. The last lines say whether it worked. If nothing happens, press Ctrl+C and paste them again.",
		"In OPNsense, open System → Access → Users and add a second user such as den-control, with a scrambled password. Don't put it in the admins group, and leave the read-only user as it is.",
		"Under Privileges, choose only these two: Den Controller: Undo, and Firewall: Alias: Edit. Save.",
		"Optional: to also turn rules on and off, add Firewall: Rules. OPNsense has nothing narrower, so whoever has this key can also write new rules.",
		"Optional: to also turn port forwards on and off, add Firewall: NAT: Destination NAT. The same goes for it.",
		"Optional: to also add VLANs and change interfaces, add both Interfaces: VLAN and Interfaces: Assign network ports. This needs OPNsense " + opnNetworksSince + " or newer.",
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

const (
	opnAliases = "/ui/firewall/alias"
	opnRules   = "/ui/firewall/filter"
	opnNAT     = "/ui/firewall/d_nat"
	opnVLANs   = "/ui/interfaces/vlan"
	opnAssign  = "/ui/interfaces/assignment"
)

// opnControl accepts a user that can use the undo helper, edit aliases and maybe
// rules, port forwards, interfaces and VLANs, and open nothing else.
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
		case !slices.Contains([]string{opnRules, opnNAT, opnVLANs, opnAssign}, p.url) && !slices.Contains(opnLook, p.url):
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
	System          string // OPNsense's version, since version 3
	Pending         bool   // whether interface changes wait for Apply, since version 3
	Ready, Open     bool
	Loaded          *bool // whether the firewall took its rules, since version 2
	ID              string
	Left            int
	Last            struct {
		ID, Result string
		At         int64
	}
}

func (h opnUndoState) unloaded() bool { return h.Loaded != nil && !*h.Loaded }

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
	s := &FirewallState{Trial: Trial{Ready: h.Ready && h.Version >= 1}, Lists: []AddressList{}, Notes: []string{}}
	if h.Pending && !h.Open {
		s.Notes = append(s.Notes, "Interface changes are waiting in OPNsense, so nothing can be changed from here. Press Apply there first, under Interfaces → Assignments.")
	}
	if h.Open {
		s.Open = &OpenChange{ID: h.ID, Left: h.Left}
	}
	if h.Last.Result != "" {
		s.Last = &LastChange{ID: h.Last.ID, Result: h.Last.Result, At: h.Last.At}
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
	if err := opnReadRules(ctx, c, s); err != nil {
		return nil, err
	}
	if err := opnReadForwards(ctx, c, s, h.Version); err != nil {
		return nil, err
	}
	return s, opnReadNetworks(ctx, c, s, h)
}

func opnReadRules(ctx context.Context, c *Client, s *FirewallState) error {
	rows, err := opnRuleRows(ctx, c, "filter", "")
	if errors.Is(err, ErrAuth) {
		s.Notes = append(s.Notes, "This key can't turn rules on and off. The steps under Controls say how to allow it.")
		return nil
	}
	if err != nil {
		return err
	}
	s.Rules = []FirewallRule{}
	old := 0
	for _, r := range rows {
		if r.is("legacy") { // OPNsense's own, or from before its new rules page
			if !r.is("is_automatic") {
				old++
			}
			continue
		}
		s.Rules = append(s.Rules, r.rule())
	}
	if old > 0 {
		s.Notes = append(s.Notes, fmt.Sprintf("OPNsense keeps rules in its old format too (%d), which can't be switched from here.", old))
	}
	return nil
}

func opnReadForwards(ctx context.Context, c *Client, s *FirewallState, helper int) error {
	rows, err := opnRuleRows(ctx, c, "d_nat", "")
	if errors.Is(err, ErrAuth) {
		s.Notes = append(s.Notes, "This key can't turn port forwards on and off. The steps under Controls say how to allow it.")
		return nil
	}
	if err != nil {
		return err
	}
	if helper < 2 { // it can't tell whether the firewall took the change
		s.Notes = append(s.Notes, "To turn port forwards on and off, paste the commands under Controls on the firewall again. Its undo helper is from an older version.")
		return nil
	}
	s.Forwards = []FirewallRule{}
	for _, r := range rows {
		if !r.is("is_automatic") {
			s.Forwards = append(s.Forwards, r.forward())
		}
	}
	return nil
}

// opnRow is a rule as OPNsense's own page gets it. The values are strings,
// numbers or booleans, depending on where the rule comes from.
type opnRow map[string]any

func (r opnRow) text(k string) string {
	if v := r[k]; v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

func (r opnRow) is(k string) bool { return !slices.Contains([]string{"", "0", "false"}, r.text(k)) }

// name prefers the name that OPNsense shows over the value that it stores.
func (r opnRow) name(k string) string { return html.UnescapeString(cmp.Or(r.text("%"+k), r.text(k))) }

// place describes a source, a destination or a target. It takes the names of
// the fields with its network, its port and whether it means everything else.
func (r opnRow) place(network, port, not string) string {
	var names []string
	list, _ := r["alias_meta_"+network].([]any)
	for _, x := range list {
		if m, ok := x.(map[string]any); ok {
			names = append(names, opnRow(m).name("value"))
		}
	}
	s := cmp.Or(strings.Join(names, ", "), r.name(network), "any")
	if r.is(not) {
		s = "anything but " + s
	}
	if p := r.name(port); p != "" && p != "any" {
		s += " port " + p
	}
	return s
}

// where names the interfaces.
func (r opnRow) where() string {
	where := cmp.Or(strings.ReplaceAll(r.name("interface"), ",", ", "), "every interface")
	if r.is("interfacenot") {
		where = "all but " + where
	}
	if d := r.text("direction"); d != "" && d != "in" { // in is what nearly every rule has
		where += " (" + d + ")"
	}
	return short(where)
}

// protocol is empty for a rule about everything.
func (r opnRow) protocol() (what string) {
	for _, k := range []string{"ipprotocol", "protocol"} {
		if v := r.name(k); v != "" && !strings.EqualFold(v, "any") {
			what += v + " "
		}
	}
	return
}

func (r opnRow) rule() FirewallRule {
	what := short(r.protocol() + "from " + r.place("source_net", "source_port", "source_not") + " to " + r.place("destination_net", "destination_port", "destination_not"))
	return FirewallRule{ID: r.text("uuid"), On: r.is("enabled"), Action: r.text("action"), Where: r.where(),
		Name: cmp.Or(short(r.text("description")), what), What: what}
}

func (r opnRow) forward() FirewallRule {
	what := r.protocol()
	if from := r.place("source.network", "source.port", "source.not"); from != "any" {
		what += "from " + from + " "
	}
	what += "to " + r.place("destination.network", "destination.port", "destination.not")
	action := "except"
	if !r.is("nordr") {
		action = "forward"
		what += ", to " + r.place("target", "local-port", "")
	}
	what = short(what)
	return FirewallRule{ID: r.text("uuid"), On: !r.is("disabled"), Action: action, Where: r.where(),
		Name: cmp.Or(short(r.text("descr")), what), What: what}
}

// opnRuleRows reads the rules of a page: filter or d_nat.
func opnRuleRows(ctx context.Context, c *Client, page, query string) ([]opnRow, error) {
	var x struct{ Rows []opnRow }
	err := opnGet(ctx, c, "firewall/"+page+"/searchRule"+query, &x)
	return x.Rows, err
}

var (
	opnUUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	opnID   = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

func opnTry(ctx context.Context, c *Client, x *FirewallChange) error {
	if x.OfNetwork() {
		if err := opnNetworkFit(c, x); err != nil {
			return err
		}
	} else if id := cmp.Or(x.Forward, x.Rule, x.List); !opnUUID.MatchString(id) { // OPNsense would add a list with a new ID
		return errors.New("this can't be changed from here")
	}
	if h, err := opnHelper(ctx, c); err != nil {
		return err
	} else if h.unloaded() {
		return errors.New("OPNsense can't load its own rules at the moment, so nothing was changed. Its warnings say why")
	}
	var h struct{ Status, Message, ID string }
	if err := opnPost(ctx, c, fmt.Sprintf("denundo/service/start/%d", TrySeconds), struct{}{}, &h); err != nil {
		return err
	}
	if h.Status != "started" || !opnID.MatchString(h.ID) {
		return fmt.Errorf("the undo helper didn't start, so nothing was changed: %s", cmp.Or(short(h.Message), "it gave no reason"))
	}
	change := opnList
	if x.OfRule() {
		change = opnSwitch
	}
	if x.Forward != "" {
		change = opnForward
	}
	if x.OfNetwork() {
		change = opnNetwork
	}
	refused, err := change(ctx, c, *x)
	if err == nil {
		// OPNsense says OK even when the firewall refused the rules and kept the
		// old ones. No answer means that we're cut off, which shows soon enough.
		if h, e := opnHelper(ctx, c); e == nil && (h.unloaded() || h.Pending) {
			err = errUnused
		}
	}
	if refused {
		_ = opnKeep(ctx, c, h.ID) // nothing changed, so only the timer has to stop
		return err
	}
	if err != nil {
		// If this gets lost too, the timer does the same a little later.
		_ = opnUndo(ctx, c, h.ID)
		return fmt.Errorf("%w. The firewall takes the change back", err)
	}
	return nil
}

// opnList changes a list. refused means that OPNsense left everything as it was.
func opnList(ctx context.Context, c *Client, x FirewallChange) (refused bool, err error) {
	body := map[string]any{"alias": map[string]string{"content": strings.Join(x.Items(), "\n")}}
	if _, err := opnSave(ctx, c, "firewall/alias/setItem/"+x.List, body); err != nil {
		return errors.As(err, new(opnRefusal)), err
	}
	var a struct{ Status string }
	if err := opnPost(ctx, c, "firewall/alias/reconfigure", struct{}{}, &a); err != nil {
		return false, err
	}
	if a.Status != "ok" {
		return false, errUnused
	}
	return false, nil
}

var errUnused = errors.New("OPNsense saved the change, but didn't start using it")

// opnSwitch turns a rule on or off, and checks that the firewall really
// follows it: OPNsense also says OK when it couldn't load its rules.
func opnSwitch(ctx context.Context, c *Client, x FirewallChange) (refused bool, err error) {
	want, word := "0", "Disabled"
	if x.Do == RuleOn {
		want, word = "1", "Enabled"
	}
	if refused, err := opnToggle(ctx, c, "filter", x.Rule+"/"+want, word); err != nil {
		return refused, err
	}
	var a struct{ Status string }
	// The numbers of the loaded rules are kept for five minutes otherwise.
	if err := opnPost(ctx, c, "firewall/filter/flushInspectCache", struct{}{}, &a); err != nil {
		return false, err
	}
	rows, err := opnRuleRows(ctx, c, "filter", "?show_all=1")
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if r.text("uuid") == x.Rule && r.is("pf_rules") == (x.Do == RuleOn) {
			return false, nil
		}
	}
	return false, errUnused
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

// opnForward turns a port forward on or off.
func opnForward(ctx context.Context, c *Client, x FirewallChange) (refused bool, err error) {
	disabled, word := "1", "Disabled" // the other way around than for a rule
	if x.Do == RuleOn {
		disabled, word = "0", "Enabled"
	}
	return opnToggle(ctx, c, "d_nat", x.Forward+"/"+disabled, word)
}

// opnToggle switches something on a page of rules and puts it to use. word is
// what OPNsense says when it did.
func opnToggle(ctx context.Context, c *Client, page, what, word string) (refused bool, err error) {
	var a struct{ Result, Status string }
	if err := opnPost(ctx, c, "firewall/"+page+"/toggleRule/"+what, struct{}{}, &a); err != nil {
		return false, err
	}
	if a.Result != word {
		return true, errors.New("OPNsense refused the change")
	}
	if err := opnPost(ctx, c, "firewall/"+page+"/apply", struct{}{}, &a); err != nil {
		return false, err
	}
	if strings.TrimSpace(a.Status) != "OK" {
		return false, errUnused
	}
	return false, nil
}
