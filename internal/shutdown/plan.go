package shutdown

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/systems"
)

// Ref is a guest that a run stops or starts.
type Ref struct {
	System     string `json:"system"`
	SystemName string `json:"systemName"`
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Error      string `json:"error,omitempty"`
}

// Kinds of step.
const (
	stepCheck      = "check"
	stepStop       = "stop"
	stepArrayStop  = "array-stop"
	stepOff        = "off"
	stepArrayStart = "array-start"
	stepStart      = "start"
)

// Step is one thing a run does. The next one starts only when it is done.
type Step struct {
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	System string `json:"system,omitempty"`
	Target string `json:"target,omitempty"`
	Guests []Ref  `json:"guests,omitempty"`
	// Last means the controller goes down with this step and can't watch it.
	Last   bool   `json:"last,omitempty"`
	State  string `json:"state"` // waiting, running, done, skipped, failed or handed
	Detail string `json:"detail,omitempty"`
	Began  int64  `json:"began,omitempty"`
	Ended  int64  `json:"ended,omitempty"`
}

// Plan is what a run would do now, to read before saying yes.
type Plan struct {
	Kind     string   `json:"kind"`
	Target   string   `json:"target,omitempty"`
	Title    string   `json:"title"`
	Steps    []Step   `json:"steps"`
	Blockers []string `json:"blockers"` // these have to be solved first
	Warnings []string `json:"warnings"`
	Hash     string   `json:"hash"`
	controls []string // systems whose control credential is needed
}

func (p *Plan) block(f string, a ...any) { p.Blockers = append(p.Blockers, fmt.Sprintf(f, a...)) }
func (p *Plan) warn(f string, a ...any)  { p.Warnings = append(p.Warnings, fmt.Sprintf(f, a...)) }

// Plan works out what a run would do.
func (m *Manager) Plan(kind, target string) (Plan, error) {
	v, err := m.look()
	if err != nil {
		return Plan{}, err
	}
	var last *Run
	if kind == Back {
		if last, err = m.lastStop(); err != nil {
			return Plan{}, err
		}
	}
	return v.plan(kind, target, last)
}

func (v *view) plan(kind, target string, last *Run) (Plan, error) {
	p := Plan{Kind: kind, Target: target, Blockers: []string{}, Warnings: []string{}}
	t := v.target(target)
	if t == nil && (kind == Array || kind == Server || kind == Back && target != "") {
		return p, bad("this server isn't connected any more")
	}
	switch kind {
	case Array:
		p.Title = "Stop the array on " + t.Name
		if t.Array == nil {
			return p, bad("%s has no array that the controller can stop", t.Name)
		}
		if t.Array.State == "stopped" {
			p.block("The array on %s is already stopped", t.Name)
		}
		v.stop(&p, []*Target{t})
	case Server:
		p.Title = "Shut down " + t.Name
		if t.Carrier {
			p.block("%s runs inside %s, and the controller runs there. Shut down %s first, then %s from its own page", v.host().Name, t.Name, v.host().Name, t.Name)
		}
		v.stop(&p, []*Target{t})
	case All:
		p.Title = "Shut down everything"
		if !v.known {
			p.block("Say which server the controller runs on, so that it goes last")
		}
		var list []*Target
		for i := range v.targets {
			switch t := &v.targets[i]; {
			case !t.Included:
				p.warn("%s stays on, because you left it out", t.Name)
			case t.Carrier:
				p.warn("%s stays on, because the controller's own server runs inside it", t.Name)
			default:
				list = append(list, t)
			}
		}
		if len(list) == 0 {
			p.block("No server is included")
		}
		v.stop(&p, list)
	case Back:
		p.Title = "Start again what was stopped"
		v.back(&p, t, last)
	default:
		return p, bad("unknown kind of shutdown")
	}
	h := sha256.New()
	for _, s := range p.Steps {
		fmt.Fprintf(h, "%s|%s|%s\n", s.Kind, s.System, s.Target)
		for _, g := range s.Guests {
			fmt.Fprintf(h, "  %s\n", g.ID)
		}
	}
	p.Hash = hex.EncodeToString(h.Sum(nil)[:8])
	return p, nil
}

func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// stop fills in the steps for these targets, which are in shutdown order.
func (v *view) stop(p *Plan, list []*Target) {
	var groups [4][]Step // game servers, virtual machines, containers, databases
	var arrays, offs []Step
	v.games(p, &groups[0])
	off := p.Kind != Array
	for _, t := range list {
		s := v.system(t.System)
		if s.Status.Data == nil && t.State == "checking" {
			p.block("%s is still being checked. Try again in a moment", t.Name)
			continue
		}
		// Cutting one off could leave a container without its new or old version.
		if i := slices.IndexFunc(s.Jobs, func(j systems.Job) bool { return j.Action == plugin.Install && j.Error == "" }); i >= 0 {
			p.block("%s on %s is being updated. Wait until that is done", s.Jobs[i].Name, t.Name)
		}
		if t.State == "down" {
			if p.Kind == All {
				p.warn("%s can't be reached, so it is left out. It may already be off", t.Name)
			} else {
				p.block("%s can't be reached", t.Name)
			}
			continue
		}
		if off {
			if !t.Access.Ready {
				p.block("Set up shutdown access for %s, or leave it out", t.Name)
			}
			offs = append(offs, Step{Kind: stepOff, Title: "Shut down " + t.Name, System: t.System, Target: t.ID, Last: t.Host})
		}
		if off && t.Host {
			p.warn("%s goes last and stops everything on it by itself. The controller runs there, so it can't watch that step", t.Name)
			continue
		}
		blind := t.State == "auth" || t.State == "cert" || s.Status.Data == nil
		if blind || !t.Control {
			why := "controls are off for it"
			if blind {
				why = "the controller can't read its state"
			}
			if off {
				p.warn("%s stops its own virtual machines and containers as it shuts down, because %s", t.Name, why)
			} else {
				p.block("%s: %s", t.Name, why)
			}
			continue
		}
		if !slices.Contains(p.controls, t.System) {
			p.controls = append(p.controls, t.System)
		}
		var by [3][]Ref
		var left []string
		for _, g := range v.guests(t) {
			switch {
			case g.State == "stopped" || strings.EqualFold(g.Name, plugin.Self):
			case v.leave(t.System, g) || v.carries(g):
				left = append(left, g.Name)
			case g.State == "paused":
				p.block("%s on %s is paused, so it can't stop cleanly. Resume it or turn it off first", g.Name, t.Name)
			case !slices.Contains(g.Actions, plugin.Stop):
				p.warn("%s on %s has a problem, so the controller doesn't touch it", g.Name, t.Name)
			default:
				at := 1
				if g.Kind == "vm" {
					at = 0
				} else if matches(g.Name, database) {
					at = 2
				}
				by[at] = append(by[at], Ref{System: t.System, SystemName: t.Name, ID: g.ID, Name: g.Name, Kind: g.Kind})
			}
		}
		if len(left) > 0 {
			p.warn("Left for %s to stop by itself at the end: %s", t.Name, strings.Join(left, ", "))
		}
		for i, word := range []string{"virtual machine", "container", "database"} {
			if len(by[i]) > 0 {
				slices.SortFunc(by[i], func(a, b Ref) int { return strings.Compare(a.Name, b.Name) })
				groups[i+1] = append(groups[i+1], Step{Kind: stepStop, Title: "Stop " + plural(len(by[i]), word) + " on " + t.Name, System: t.System, Target: t.ID, Guests: by[i]})
			}
		}
		if t.Array != nil && t.Array.State != "stopped" {
			if t.Array.State == "other" {
				p.warn("The array on %s reports a problem", t.Name)
			}
			if t.Array.Busy != "" {
				p.warn("On %s this interrupts %s", t.Name, t.Array.Busy)
			}
			arrays = append(arrays, Step{Kind: stepArrayStop, Title: "Stop the array on " + t.Name, System: t.System, Target: t.ID, Last: t.Host})
			if t.Host {
				p.warn("The controller runs on %s and stops with its array. Start the array again from Unraid's own page", t.Name)
			}
		}
	}
	p.Steps = []Step{{Kind: stepCheck, Title: "Check every credential and server first"}}
	for _, g := range groups {
		p.Steps = append(p.Steps, g...)
	}
	p.Steps = append(append(p.Steps, arrays...), offs...)
	for i := range p.Steps {
		p.Steps[i].State = "waiting"
	}
}

// games stops game servers before anything else, so that they save their worlds.
// They belong to a system of their own, which may run on any of the servers.
func (v *view) games(p *Plan, steps *[]Step) {
	for _, s := range v.systems {
		if systems.IsServer(s.Kind) || s.Status.Data == nil {
			continue
		}
		var list []Ref
		for _, g := range s.Status.Data.Guests {
			if g.Kind == "game" && slices.Contains(g.Actions, plugin.Stop) {
				list = append(list, Ref{System: s.ID, SystemName: s.Name, ID: g.ID, Name: g.Name, Kind: g.Kind})
			}
		}
		switch {
		case len(list) == 0:
		case p.Kind != All:
			p.warn("%s on %s: if they run on this server, stop them first so that they save", plural(len(list), "running game server"), s.Name)
		case !s.Control || slices.Contains([]string{"down", "auth", "cert"}, s.Status.State):
			p.warn("The controller can't stop %s on %s, so they stop with their server and may not save", plural(len(list), "running game server"), s.Name)
		default:
			p.controls = append(p.controls, s.ID)
			*steps = append(*steps, Step{Kind: stepStop, Title: "Stop " + plural(len(list), "game server") + " on " + s.Name, System: s.ID, Guests: list})
		}
	}
}

// back plans the reverse of the last run: arrays, databases, containers and
// virtual machines, as far as they are still stopped.
func (v *view) back(p *Plan, only *Target, last *Run) {
	by := map[string][]Ref{}
	var ids []string
	add := func(id string) {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if last != nil {
		for _, id := range last.Arrays {
			if only == nil || only.System == id {
				add(id)
			}
		}
		for _, g := range last.Stopped {
			if only == nil || only.System == g.System {
				add(g.System)
				g.Error = ""
				by[g.System] = append(by[g.System], g)
			}
		}
	}
	if only != nil {
		add(only.System)
	}
	p.Steps = []Step{{Kind: stepCheck, Title: "Check every credential first"}}
	var groups [4][]Step
	for _, id := range ids {
		s := v.system(id)
		if s == nil {
			continue
		}
		if s.Status.Data == nil || slices.Contains([]string{"down", "auth", "cert"}, s.Status.State) {
			p.block("%s can't be reached. Turn it on first", s.Name)
			continue
		}
		if !s.Control {
			p.block("Turn on controls for %s", s.Name)
			continue
		}
		array := s.Status.Data.Array != nil && s.Status.Data.Array.State == "stopped"
		if array {
			p.Steps = append(p.Steps, Step{Kind: stepArrayStart, Title: "Start the array on " + s.Name, System: id})
		}
		var parts [4][]Ref
		for _, g := range by[id] {
			// While the array is stopped, the system lists no containers at all.
			i := slices.IndexFunc(s.Status.Data.Guests, func(x plugin.Guest) bool { return x.ID == g.ID })
			if i < 0 { // an update gives a container a new ID
				if i = slices.IndexFunc(s.Status.Data.Guests, func(x plugin.Guest) bool { return x.Kind == g.Kind && x.Name == g.Name }); i >= 0 {
					g.ID = s.Status.Data.Guests[i].ID
				}
			}
			if i < 0 && !array || i >= 0 && s.Status.Data.Guests[i].State != "stopped" {
				continue
			}
			at := 1
			if g.Kind == "game" {
				at = 3
			} else if g.Kind == "vm" {
				at = 2
			} else if matches(g.Name, database) {
				at = 0
			}
			parts[at] = append(parts[at], g)
		}
		for i, word := range []string{"database", "container", "virtual machine", "game server"} {
			if len(parts[i]) > 0 {
				groups[i] = append(groups[i], Step{Kind: stepStart, Title: "Start " + plural(len(parts[i]), word) + " on " + s.Name, System: id, Guests: parts[i]})
			}
		}
		if array || len(parts[0])+len(parts[1])+len(parts[2])+len(parts[3]) > 0 {
			p.controls = append(p.controls, id)
		}
	}
	for _, g := range groups {
		p.Steps = append(p.Steps, g...)
	}
	if len(p.Steps) == 1 && len(p.Blockers) == 0 {
		p.block("Nothing from the last shutdown is still stopped")
	}
	for i := range p.Steps {
		p.Steps[i].State = "waiting"
	}
}
