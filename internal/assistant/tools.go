package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/systems"
)

// Caller is who a tool runs for.
type Caller struct {
	Name    string // shown to the owner and written to the activity log
	Suggest bool   // may put actions in front of the owner
	// made is told about each new suggestion.
	made func(Suggestion)
}

// Tool is one thing an AI can ask for. A tool only reads what the controller
// already knows, or suggests an action that the owner then approves in the web
// app. No tool may change a system itself, return a credential, or return a
// system's address.
type Tool struct {
	Name        string
	Title       string // shown while it runs, such as "Looked at every system"
	Description string
	Properties  map[string]any // JSON Schema of each input
	Required    []string
	Suggests    bool // left out for callers that may only look
	Run         func(ctx context.Context, by Caller, in json.RawMessage) (any, error)
}

const maxResult = 60_000 // characters

type obj = map[string]any

func text(desc string) obj { return obj{"type": "string", "description": desc} }

// strict decodes a tool's input. Models sometimes invent fields, and saying so
// lets them correct themselves.
func strict(in json.RawMessage, v any) error {
	if len(bytes.TrimSpace(in)) == 0 || string(bytes.TrimSpace(in)) == "null" {
		in = json.RawMessage("{}")
	}
	d := json.NewDecoder(bytes.NewReader(in))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("the input isn't valid: %v", err)
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("the input isn't valid: more than one value")
	}
	return nil
}

func at(unix int64) string {
	if unix == 0 {
		return ""
	}
	return time.Unix(unix, 0).UTC().Format(time.RFC3339)
}

func (a *Assistant) builtin() []Tool {
	name := text("The system's name, exactly as the overview shows it")
	return []Tool{
		{
			Name: "overview", Title: "Looked at every system",
			Description: "Every connected system: its state, load, problems, storage that is filling up, and how much runs on it. Start here for any general question.",
			Run: func(_ context.Context, _ Caller, in json.RawMessage) (any, error) {
				if err := strict(in, &struct{}{}); err != nil {
					return nil, err
				}
				return a.overview()
			},
		},
		{
			Name: "system_details", Title: "Looked at one system",
			Description: "Everything known about one system: servers, containers, apps, virtual machines, disks and problems. Lists the actions that can be suggested for each item.",
			Properties:  obj{"system": name}, Required: []string{"system"},
			Run: func(_ context.Context, _ Caller, in json.RawMessage) (any, error) {
				var x struct{ System string }
				if err := strict(in, &x); err != nil {
					return nil, err
				}
				s, err := a.find(x.System)
				if err != nil {
					return nil, err
				}
				return details(s), nil
			},
		},
		{
			Name: "updates", Title: "Looked at updates",
			Description: "Every available update that was found, with security updates counted, and notes on what a system couldn't tell. An empty list with notes doesn't mean that everything is up to date.",
			Run: func(_ context.Context, _ Caller, in json.RawMessage) (any, error) {
				if err := strict(in, &struct{}{}); err != nil {
					return nil, err
				}
				return a.updates()
			},
		},
		{
			Name: "read_log", Title: "Read a log",
			Description: "The newest lines of a log, with secrets hidden, to find out why something fails. Without an item it reads a log of the system itself. It also lists the other logs that can be chosen.",
			Properties: obj{
				"system": name,
				"item":   text("The item's id from system_details, or leave it out for the system's own logs"),
				"log":    text("The id of one of the logs listed by an earlier call, or leave it out for the main one"),
				"level":  obj{"type": "string", "enum": []string{"warnings", "errors"}, "description": "Leave it out for every line. Not every log tells the level"},
				"text":   text("Only lines with this text, or leave it out"),
			},
			Required: []string{"system"},
			Run: func(ctx context.Context, _ Caller, in json.RawMessage) (any, error) {
				var x struct{ System, Item, Log, Level, Text string }
				if err := strict(in, &x); err != nil {
					return nil, err
				}
				s, err := a.find(x.System)
				if err != nil {
					return nil, err
				}
				return a.log(ctx, s, x.Item, x.Log, x.Level, x.Text)
			},
		},
		{
			Name: "recent_activity", Title: "Looked at the activity log",
			Description: "The latest 50 entries of the controller's own activity log, newest first: sign-ins, changes, and what was started or stopped.",
			Run: func(_ context.Context, _ Caller, in json.RawMessage) (any, error) {
				if err := strict(in, &struct{}{}); err != nil {
					return nil, err
				}
				return a.activity()
			},
		},
		{
			Name: "suggest_action", Title: "Suggested an action", Suggests: true,
			Description: "Puts one action in front of the owner, who approves or dismisses it in the Den Controller web app. It does not run the action. Suggest only what the owner asked for or would clearly want, and only an action that system_details lists for the item.",
			Properties: obj{
				"system": name,
				"item":   text("The item's id from system_details"),
				"action": obj{"type": "string", "enum": []string{plugin.Start, plugin.Stop, plugin.Restart}},
				"reason": text("Why, in one or two short sentences that the owner will read"),
			},
			Required: []string{"system", "item", "action", "reason"},
			Run: func(_ context.Context, by Caller, in json.RawMessage) (any, error) {
				var x struct{ System, Item, Action, Reason string }
				if err := strict(in, &x); err != nil {
					return nil, err
				}
				s, err := a.find(x.System)
				if err != nil {
					return nil, err
				}
				if _, err := a.suggest(by, s.ID, x.Item, x.Action, x.Reason); err != nil {
					return nil, err
				}
				return obj{"status": "waiting for the owner", "note": "Nothing has happened yet. The owner has to approve this on the Assistant page of the Den Controller web app."}, nil
			},
		},
	}
}

// Add makes another tool available to the chat and to outside AI apps. Call it
// before serving requests, and keep to the rules on Tool.
func (a *Assistant) Add(t Tool) { a.tools = append(a.tools, t) }

func (a *Assistant) toolsFor(by Caller) []Tool {
	var out []Tool
	for _, t := range a.tools {
		if by.Suggest || !t.Suggests {
			out = append(out, t)
		}
	}
	return out
}

func (t Tool) schema() obj {
	p, r := t.Properties, t.Required
	if p == nil {
		p = obj{}
	}
	if r == nil {
		r = []string{}
	}
	return obj{"type": "object", "properties": p, "required": r, "additionalProperties": false}
}

// call runs a tool and returns what the AI gets to see.
func (a *Assistant) call(ctx context.Context, by Caller, name string, in json.RawMessage) (title, out string, failed bool) {
	for _, t := range a.toolsFor(by) {
		if t.Name != name {
			continue
		}
		v, err := t.Run(ctx, by, in)
		if err != nil {
			return t.Title, a.hideAddresses(err.Error()), true
		}
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		if err := e.Encode(v); err != nil {
			return t.Title, "the result can't be read", true
		}
		out = a.hideAddresses(strings.TrimSpace(b.String()))
		if r := []rune(out); len(r) > maxResult {
			out = string(r[:maxResult]) + "\n[The rest was cut off because it is too long.]"
		}
		return t.Title, out, false
	}
	return "Tried an unknown tool", "there is no tool called " + name, true
}

// hideAddresses takes out the systems' addresses, which an error message can mention.
func (a *Assistant) hideAddresses(s string) string {
	list, err := a.Systems.List()
	if err != nil {
		return "the systems can't be read"
	}
	for _, x := range list {
		u, err := url.Parse(x.URL)
		// A bare word such as "tower" is as good as a name, and could be part of other words.
		if err != nil || !strings.ContainsAny(u.Hostname(), ".:") || strings.EqualFold(u.Hostname(), x.Name) {
			continue
		}
		s = strings.ReplaceAll(s, u.Hostname(), "[address]")
	}
	return s
}

func (a *Assistant) find(name string) (systems.System, error) {
	list, err := a.Systems.List()
	if err != nil {
		return systems.System{}, err
	}
	var names []string
	for _, s := range list {
		if strings.EqualFold(s.Name, strings.TrimSpace(name)) {
			return s, nil
		}
		names = append(names, s.Name)
	}
	if len(names) == 0 {
		return systems.System{}, errors.New("no systems are connected yet")
	}
	return systems.System{}, fmt.Errorf("there is no system with that name. The names are: %s", strings.Join(names, ", "))
}

var stateWords = map[string]string{
	"checking": "being checked for the first time", "ok": "healthy", "warn": "needs a look", "bad": "problem",
	"down": "can't be reached", "auth": "refuses the controller's credential", "cert": "shows a different certificate than before",
}

// head is what both views say about a system. Its address is left out.
func head(s systems.System) obj {
	o := obj{"name": s.Name, "type": s.KindName, "state": stateWords[s.Status.State], "checked": at(s.Status.CheckedAt)}
	if s.Status.GoodAt != s.Status.CheckedAt && s.Status.GoodAt > 0 {
		o["dataFrom"] = at(s.Status.GoodAt)
	}
	if !s.Control {
		o["controls"] = "off: no action can be suggested until the owner turns on controls on this system's page"
	}
	if d := s.Status.Data; d != nil {
		o["version"], o["summary"] = d.Version, d.Summary
		var issues []obj
		for _, i := range d.Issues {
			issues = append(issues, obj{"level": map[string]string{"bad": "problem"}[i.Level], "text": i.Text})
			if i.Level != "bad" {
				issues[len(issues)-1]["level"] = "warning"
			}
		}
		if issues != nil {
			o["issues"] = issues
		}
		var nodes []obj
		for _, n := range d.Nodes {
			x := obj{"name": n.Name, "online": n.Online}
			if n.Online {
				percent(x, "cpuPercent", n.CPU)
				percent(x, "memoryPercent", n.Memory)
				if n.Uptime > 0 {
					x["upHours"] = n.Uptime / 3600
				}
			}
			if n.Note != "" {
				x["note"] = n.Note
			}
			nodes = append(nodes, x)
		}
		if nodes != nil {
			o["servers"] = nodes
		}
		var ups []obj
		for _, u := range d.UPS {
			x := obj{"name": u.Name, "state": u.State}
			percent(x, "chargePercent", float64(u.Charge))
			percent(x, "loadPercent", float64(u.Load))
			if u.Runtime > 0 {
				x["minutesLeft"] = u.Runtime / 60
			}
			ups = append(ups, x)
		}
		if ups != nil {
			o["ups"] = ups
		}
	}
	return o
}

func percent(o obj, k string, v float64) {
	if v >= 0 {
		o[k] = math.Round(v)
	}
}

func store(x plugin.Store) obj {
	o := obj{"name": x.Name, "kind": x.Kind, "state": x.State}
	if x.Node != "" {
		o["server"] = x.Node
	}
	if x.Total > 0 {
		percent(o, "usedPercent", x.Used/x.Total*100)
		o["freeGB"], o["totalGB"] = math.Round((x.Total-x.Used)/1e9), math.Round(x.Total/1e9)
	}
	if x.Temp > 0 {
		o["celsius"] = x.Temp
	}
	if x.Detail != "" {
		o["detail"] = x.Detail
	}
	return o
}

func (a *Assistant) overview() (any, error) {
	list, err := a.Systems.List()
	if err != nil {
		return nil, err
	}
	out := []obj{}
	for _, s := range list {
		o := head(s)
		if s.Updates >= 0 {
			o["updates"] = s.Updates
		} else {
			o["updates"] = "unknown"
		}
		if d := s.Status.Data; d != nil {
			// Only what stands out: system_details has the rest.
			var odd, full []obj
			for _, g := range d.Guests {
				if g.State == "problem" {
					odd = append(odd, obj{"name": g.Name, "kind": g.Kind, "detail": g.Detail})
				}
			}
			for _, x := range d.Stores {
				if x.State == "warn" || x.State == "bad" || x.Total > 0 && x.Used/x.Total >= .8 {
					full = append(full, store(x))
				}
			}
			if odd != nil {
				o["itemsWithProblems"] = odd
			}
			if full != nil {
				o["storageToWatch"] = full
			}
		}
		out = append(out, o)
	}
	return obj{"now": at(time.Now().Unix()), "systems": out}, nil
}

func details(s systems.System) any {
	o := head(s)
	o["now"] = at(time.Now().Unix())
	if d := s.Status.Data; d != nil {
		items, stores := []obj{}, []obj{}
		for _, g := range d.Guests {
			x := obj{"id": g.ID, "name": g.Name, "kind": g.Kind, "state": g.State}
			if g.Node != "" {
				x["server"] = g.Node
			}
			if g.Detail != "" {
				x["detail"] = g.Detail
			}
			if g.Update {
				x["updateAvailable"] = true
			}
			if s.Control {
				// Only what suggest_action takes. The rest is for the owner alone.
				x["actions"] = slices.DeleteFunc(append([]string{}, g.Actions...), func(a string) bool { return words[a] == "" })
			}
			items = append(items, x)
		}
		for _, x := range d.Stores {
			stores = append(stores, store(x))
		}
		o["items"], o["storage"] = items, stores
		if d.Supplies != nil {
			o["supplies"] = d.Supplies
		}
	}
	var jobs []obj
	for _, j := range s.Jobs {
		x := obj{"item": j.Guest, "action": j.Action, "state": "running"}
		if j.Error != "" {
			x["state"], x["error"] = "failed", j.Error
		}
		jobs = append(jobs, x)
	}
	if jobs != nil {
		o["recentActions"] = jobs
	}
	return o
}

func (a *Assistant) updates() (any, error) {
	list, err := a.Systems.AllUpdates()
	if err != nil {
		return nil, err
	}
	out := []obj{}
	for _, s := range list {
		var items []obj
		for _, u := range s.Items {
			x := obj{"name": u.Name, "kind": u.Kind}
			for k, v := range map[string]string{"from": u.From, "to": u.To, "note": u.Note} {
				if v != "" {
					x[k] = v
				}
			}
			if u.Count > 0 {
				x["packages"], x["securityUpdates"] = u.Count, u.Security
				var names []string
				for _, p := range u.Packages {
					if len(names) < 40 {
						names = append(names, p.Name)
					}
				}
				x["someNames"] = names
			}
			items = append(items, x)
		}
		o := obj{"system": s.Name, "checked": at(s.GoodAt), "updates": append([]obj{}, items...), "couldNotTell": s.Notes}
		if s.Error != "" {
			o["error"] = s.Error
		}
		out = append(out, o)
	}
	return obj{"now": at(time.Now().Unix()), "systems": out, "note": "You can't install or suggest an update as an action. The owner installs some of these on the Updates page, and the rest on the system itself."}, nil
}

func (a *Assistant) activity() (any, error) {
	list, err := a.Audit.List(0, 50)
	if err != nil {
		return nil, err
	}
	out := []obj{}
	for _, e := range list {
		o := obj{"at": at(e.At), "what": e.Action, "target": e.Target, "result": e.Result}
		if e.Action == "Download file" {
			o["target"] = "" // the name of a private file
		}
		// Other details can hold addresses, so they stay here.
		if e.Action == words[plugin.Start] || e.Action == words[plugin.Stop] || e.Action == words[plugin.Restart] || e.Action == "Update" {
			o["detail"] = e.Detail
		}
		out = append(out, o)
	}
	return obj{"now": at(time.Now().Unix()), "entries": out}, nil
}

const (
	logLines = 120
	logChars = 12_000 // a small model has little room
)

func (a *Assistant) log(ctx context.Context, s systems.System, item, log, level, only string) (any, error) {
	q := plugin.LogQuery{Lines: logLines, Text: only}
	switch level {
	case "":
	case "warnings":
		q.Level = plugin.LogWarn
	case "errors":
		q.Level = plugin.LogError
	default:
		return nil, errors.New("the level has to be warnings or errors")
	}
	if len(only) > 200 {
		return nil, errors.New("the search text is too long")
	}
	list, err := a.Systems.LogSources(ctx, s.ID, item)
	if err != nil {
		return nil, err
	}
	o := obj{"now": at(time.Now().Unix()), "logs": list.Items, "notes": list.Notes}
	if len(list.Items) == 0 {
		return o, nil
	}
	q.Source = list.Items[0].ID
	if log != "" {
		// Only a log that the system itself listed.
		if !slices.ContainsFunc(list.Items, func(x plugin.LogSource) bool { return x.ID == log }) {
			return nil, errors.New("there is no such log here: call read_log without it to get the list")
		}
		q.Source = log
	}
	p, err := a.Systems.ReadLog(ctx, s.ID, q)
	if err != nil {
		return nil, err
	}
	// The newest lines matter most, so the oldest are left out first.
	var lines []string
	room := logChars
	for _, l := range slices.Backward(p.Lines) {
		t := strings.TrimSpace(l.At + " " + line(l.Text, 500))
		if room -= len(t); room < 0 {
			break
		}
		lines = append(lines, t)
	}
	slices.Reverse(lines)
	o["read"], o["lines"], o["notes"] = q.Source, append([]string{}, lines...), append(list.Notes, p.Notes...)
	return o, nil
}
