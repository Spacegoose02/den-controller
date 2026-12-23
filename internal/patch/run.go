package patch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/systems"
)

// The groups of updates that can be installed, in the order they run.
const (
	Security = "security" // only security fixes, on servers
	System   = "system"   // everything apt has, on servers
	Docker   = "docker"   // containers and apps
	Restart  = "restart"  // no updates, only a restart
)

var groups = []string{Security, System, Docker}

// Run is a set of updates that is going on or has ended.
type Run struct {
	ID    int64  `json:"id"`
	Group string `json:"group"`
	Title string `json:"title"`
	Actor string `json:"actor"`
	Began int64  `json:"began"`
	Ended int64  `json:"ended,omitempty"`
	// State is running, done, failed or stopped.
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	// Restart allows restarting a server whose update needs it.
	Restart bool   `json:"restart"`
	Items   []Item `json:"items"`
	IP      string `json:"ip,omitempty"`
}

// Item is one server, container or app.
type Item struct {
	ID     string `json:"id"` // a server's ID, empty for a guest
	System string `json:"system"`
	Node   string `json:"node,omitempty"`
	Guest  string `json:"guest,omitempty"`
	Name   string `json:"name"`
	State  string `json:"state"` // waiting, running, done, skipped or failed
	Detail string `json:"detail,omitempty"`
	Log    string `json:"log,omitempty"`

	// Where it was, so that a controller that starts again can go on. Its own
	// server's updates and restart can stop it.
	Phase string   `json:"phase,omitempty"` // installing or restarting
	Token string   `json:"token,omitempty"` // names the installation
	Boot  string   `json:"boot,omitempty"`  // the start of the server before its restart
	Since int64    `json:"since,omitempty"` // when this phase began
	Up    []string `json:"up,omitempty"`    // guests that ran before the restart
	Was   int64    `json:"was,omitempty"`   // until when the owner had muted it
}

const (
	installing = "installing"
	restarting = "restarting"
)

func (r *Run) clone() Run {
	c := *r
	c.Items = slices.Clone(r.Items)
	return c
}

var errStopped = errors.New("you stopped it")

func (m *Manager) save(r *Run) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if r.ID != 0 {
		_, err = m.db.Exec(`UPDATE patch_runs SET data=? WHERE id=?`, raw, r.ID)
		return err
	}
	res, err := m.db.Exec(`INSERT INTO patch_runs (data) VALUES (?)`, raw)
	if err != nil {
		return err
	}
	r.ID, err = res.LastInsertId()
	return err
}

func (m *Manager) runs(n int) ([]Run, error) {
	rows, err := m.db.Query(`SELECT id,data FROM patch_runs ORDER BY id DESC LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		var r Run
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		r.ID = id
		out = append(out, r)
	}
	return out, rows.Err()
}

// Busy says why no server should be shut down now, or "".
func (m *Manager) Busy() string {
	if m.running() {
		return "updates are being installed. Stop them on the Updates page, or wait until they are done"
	}
	return ""
}

func (m *Manager) running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active != nil
}

// Order is what a person asked for.
type Order struct {
	Group   string   `json:"group"`
	Servers []string `json:"servers"`
	Restart bool     `json:"restart"`
}

// Start begins a run on servers that a person chose.
func (m *Manager) Start(o Order, actor, ip string) error {
	if o.Group != Security && o.Group != System && o.Group != Restart {
		return bad("choose what to install")
	}
	list, _, err := m.look()
	if err != nil {
		return err
	}
	r := &Run{Group: o.Group, Actor: actor, IP: ip, Restart: o.Restart || o.Group == Restart}
	for _, s := range list { // in this order, whatever order was asked for
		if !slices.Contains(o.Servers, s.ID) {
			continue
		}
		if !s.Ready {
			return bad("set up update access for %s first", s.Name)
		}
		r.Items = append(r.Items, s.item())
	}
	if len(r.Items) == 0 {
		return bad("choose a server")
	}
	return m.begin(r)
}

func title(r *Run) string {
	n := strconv.Itoa(len(r.Items)) + " servers"
	if len(r.Items) == 1 {
		n = r.Items[0].Name
	}
	switch r.Group {
	case Security:
		return "Install security fixes on " + n
	case System:
		return "Install system updates on " + n
	case Restart:
		return "Restart " + n
	}
	return "Install Docker updates"
}

func (m *Manager) begin(r *Run) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active != nil {
		return bad("other updates are still being installed")
	}
	st, err := m.servers.State()
	if err != nil {
		return err
	}
	if st.Active != nil {
		return bad("a shutdown is running")
	}
	for _, u := range st.UPS {
		if u.Fresh && (u.Reading.State == plugin.UPSBattery || u.Reading.State == plugin.UPSLow) {
			return bad("the power is out: %s is on battery", u.SystemName)
		}
	}
	r.Title, r.Began, r.State = title(r), m.now().Unix(), "running"
	if err := m.save(r); err != nil {
		return err
	}
	m.note(r.Actor, r.IP, "Begin: "+r.Title, "", nil, names(r.Items))
	return m.launch(r)
}

func names(l []Item) string {
	var out []string
	for _, x := range l {
		out = append(out, x.Name)
	}
	return strings.Join(out, ", ")
}

// launch follows a run in the background. The caller holds m.mu.
func (m *Manager) launch(r *Run) error {
	ctx, cancel := context.WithCancelCause(m.root)
	m.active, m.cancel = r, cancel
	if !m.sys.Go(func() {
		defer cancel(nil)
		m.follow(ctx, r)
	}) {
		m.active, m.cancel = nil, nil // the next start goes on with it
		return bad("the controller is stopping")
	}
	return nil
}

// Resume goes on with a run that the controller's own stop interrupted.
func (m *Manager) Resume() {
	list, err := m.runs(5)
	if err != nil {
		log.Printf("patch: %v", err)
		return
	}
	for i := range list {
		r := &list[i]
		if r.State != "running" {
			continue
		}
		// Containers have no phase to go on from. Neither has a very old run.
		if r.Group == Docker || m.now().Sub(time.Unix(r.Began, 0)) > 12*time.Hour {
			for j := range r.Items {
				if x := &r.Items[j]; x.State == "running" {
					x.State, x.Detail = "failed", "The controller stopped before it saw the result"
				}
			}
			m.end(m.root, r, errors.New("the controller stopped during this run"))
			continue
		}
		m.mu.Lock()
		if m.active == nil {
			if err := m.launch(r); err != nil {
				log.Printf("patch: %v", err)
			}
		}
		m.mu.Unlock()
	}
}

// Stop ends the run before its next server.
func (m *Manager) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel == nil {
		return bad("nothing is running")
	}
	m.cancel(errStopped)
	return nil
}

// change edits the run while others may be reading it.
func (m *Manager) change(r *Run, f func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f()
	if err := m.save(r); err != nil {
		log.Printf("patch: could not store the run: %v", err)
	}
}

// follow updates one thing after another. Servers halt at the first problem,
// because the next one may well have it too. Containers go on.
func (m *Manager) follow(ctx context.Context, r *Run) {
	var failed []string
	for i := range r.Items {
		x := &r.Items[i]
		if x.State != "waiting" && x.State != "running" {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		m.change(r, func() { x.State = "running" })
		var skip string
		var err error
		if r.Group == Docker {
			err = m.guest(r, x)
		} else {
			skip, err = m.one(ctx, r, x)
		}
		if m.root.Err() != nil {
			return // stays "running" in the database, for Resume
		}
		m.change(r, func() {
			switch {
			case err != nil:
				x.State, x.Detail = "failed", sentence(err.Error())
			case skip != "":
				x.State, x.Detail = "skipped", skip
			default:
				x.State = "done"
			}
		})
		if err != nil {
			failed = append(failed, x.Name+": "+err.Error())
			if r.Group != Docker {
				break
			}
		}
	}
	if m.root.Err() != nil {
		return
	}
	var err error
	if len(failed) > 0 {
		err = errors.New(strings.Join(failed, ". "))
	}
	m.end(ctx, r, err)
}

func sentence(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (m *Manager) end(ctx context.Context, r *Run, err error) {
	m.mu.Lock()
	r.Ended = m.now().Unix()
	left := false
	for i := range r.Items {
		if r.Items[i].State == "waiting" {
			r.Items[i].State, left = "skipped", true
		}
	}
	switch {
	case err != nil:
		r.State, r.Message = "failed", err.Error()
		if left {
			r.Message += ". The servers after it weren't touched"
		}
	case errors.Is(context.Cause(ctx), errStopped):
		r.State, r.Message = "stopped", "You stopped it. What had begun was finished"
	default:
		r.State = "done"
	}
	if e := m.save(r); e != nil {
		log.Printf("patch: could not store the run: %v", e)
	}
	done := r.clone()
	if m.active == r {
		m.active, m.cancel = nil, nil
	}
	m.mu.Unlock()
	m.sys.CheckUpdates()
	m.note(done.Actor, done.IP, "End: "+done.Title, "", err, done.Message)
	switch {
	case done.State == "failed":
		m.tell("bad", done.Title+" failed. "+done.Message)
	case done.State == "done" && done.Actor == scheduler:
		m.tell("ok", done.Title+": "+summary(done))
	}
}

func summary(r Run) string {
	var out []string
	for _, x := range r.Items {
		if x.State == "done" {
			d := x.Name
			if x.Detail != "" && r.Group != Docker {
				d += " (" + strings.ToLower(x.Detail[:1]) + x.Detail[1:] + ")"
			}
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		return "nothing to install"
	}
	return strings.Join(out, ", ")
}

// one updates a server, and restarts it if that is needed and allowed. It
// looks at the phase first, so that it can go on after the controller stopped.
func (m *Manager) one(ctx context.Context, r *Run, x *Item) (skip string, err error) {
	s, err := m.at(x)
	if err != nil {
		return "", err
	}
	// Once something began on the server, a stop waits for it to end.
	root := m.root
	if x.Phase == "" {
		// The restriction is proved again before each use.
		if err := m.probe(ctx, s.System, s.address, s.hostKey); err != nil {
			return "", err
		}
		st, err := m.ask(ctx, s.System, s.address, s.hostKey, "status")
		if err != nil {
			return "", err
		}
		if r.Group == Restart {
			if err := m.reboot(root, r, x, s, st); err != nil {
				return "", err
			}
		} else {
			token := strconv.FormatInt(m.now().UnixNano(), 10)
			m.change(r, func() { x.Phase, x.Token, x.Since, x.Detail = installing, token, m.now().Unix(), "Installing" })
			mode := "all"
			if r.Group == Security {
				mode = "security"
			}
			// With no answer it may still have begun, so only the status counts.
			if out, err := m.ask(root, s.System, s.address, s.hostKey, "install "+mode+" "+token); err != nil && out.one("error") != "" {
				return "", err
			}
		}
	}
	if x.Phase == installing {
		st, err := m.installed(root, r, x, s)
		if err != nil {
			return "", err
		}
		n, _ := strconv.Atoi(st.one("count"))
		text := "Installed " + plural(n, "package")
		if n == 0 {
			text = "Nothing to install"
		}
		m.change(r, func() { x.Detail = text })
		_ = m.check(root, s.System, s.Node, s.Name)
		switch {
		case st.one("restart") == "":
			if n == 0 {
				return text, nil
			}
			return "", nil
		case !r.Restart || n == 0:
			// A restart that was already waiting is not this run's to do.
			m.change(r, func() { x.Detail = text + ". A restart is needed to use the new kernel" })
			if n == 0 {
				return x.Detail, nil
			}
			return "", nil
		case ctx.Err() != nil:
			m.change(r, func() { x.Detail = text + ". You stopped it before the restart" })
			return "", nil
		}
		if err := m.reboot(root, r, x, s, st); err != nil {
			return "", fmt.Errorf("the updates are installed, but it wasn't restarted: %w", err)
		}
	}
	return "", m.back(root, r, x, s)
}

func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// installed waits until the installation has ended.
func (m *Manager) installed(ctx context.Context, r *Run, x *Item, s Server) (answer, error) {
	missing := 0
	for {
		st, err := m.ask(ctx, s.System, s.address, s.hostKey, "status")
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(err, errKey) && missing > 20:
			return nil, err
		case err != nil: // for example while SSH or the cluster's files restart
			missing++
		case st.one("id") != x.Token:
			// It never began, unless the answer to the first request was lost on the way.
			if missing++; missing > 5 {
				return nil, errors.New("the installation didn't begin")
			}
		default:
			missing = 0
			m.change(r, func() { x.Log = strings.Join(st["log"], "\n") })
			switch st.one("state") {
			case "done":
				return st, nil
			case "failed":
				return nil, errors.New(st.one("message"))
			}
		}
		if m.now().Sub(time.Unix(x.Since, 0)) > m.workFor {
			return nil, errors.New("it is taking too long. Look at the server itself before you try again")
		}
		if err := m.sleep(ctx); err != nil {
			return nil, err
		}
	}
}

func (m *Manager) sleep(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(m.gap):
		return nil
	}
}

// guestsOn lists what runs on a server.
func guestsOn(st systems.System, node string) (up []string) {
	if st.Status.Data == nil {
		return nil
	}
	for _, g := range st.Status.Data.Guests {
		if g.State == "running" && (g.Node == "" || g.Node == node) {
			up = append(up, g.Name)
		}
	}
	return up
}

// reboot restarts a server, unless that could take more down than itself.
func (m *Manager) reboot(ctx context.Context, r *Run, x *Item, s Server, st answer) error {
	if st.one("ceph") != "" {
		return errors.New("it holds Ceph disks. Restart it by hand, so that Ceph can prepare")
	}
	now, ok := m.sys.Fresh(s.System)
	if !ok {
		return errors.New("the controller can't see it right now, so it couldn't tell whether it comes back")
	}
	for _, n := range now.Status.Data.Nodes {
		if !n.Online {
			return fmt.Errorf("%s is offline, and the cluster may stop working when another node goes down", n.Name)
		}
	}
	boot := st.one("boot")
	if boot == "" {
		return errSilent
	}
	var was int64
	if m.Alerts != nil {
		if all, err := m.Alerts.Mutes(); err == nil {
			was = all[s.System]
		}
		if d := m.bootFor + m.guestFor; was < m.now().Add(d).Unix() {
			_ = m.Alerts.Mute(s.System, d)
		}
	}
	up := guestsOn(now, s.Node)
	m.change(r, func() {
		x.Phase, x.Boot, x.Since, x.Up, x.Was, x.Detail = restarting, boot, m.now().Unix(), up, was, "Restarting"
	})
	m.note(r.Actor, r.IP, "Restart a server", s.Name, nil, "")
	if out, err := m.ask(ctx, s.System, s.address, s.hostKey, "restart"); err != nil && out.one("error") != "" {
		m.unmute(x)
		return err
	}
	return nil
}

// unmute lets a server's alerts through again, unless the owner had muted it.
func (m *Manager) unmute(x *Item) {
	if m.Alerts != nil {
		_ = m.Alerts.Mute(x.System, max(0, time.Unix(x.Was, 0).Sub(m.now())))
	}
}

// back waits until a server has restarted and runs what it ran before.
func (m *Manager) back(ctx context.Context, r *Run, x *Item, s Server) error {
	begin := time.Unix(x.Since, 0)
	for {
		st, err := m.ask(ctx, s.System, s.address, s.hostKey, "status")
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil && st.one("boot") != "" && st.one("boot") != x.Boot {
			break
		}
		if m.now().Sub(begin) > m.bootFor {
			m.unmute(x)
			if err == nil {
				return errors.New("it was told to restart, but it hasn't")
			}
			return errors.New("it hasn't come back after its restart")
		}
		if err := m.sleep(ctx); err != nil {
			return err
		}
	}
	m.change(r, func() { x.Detail = "Restarted, waiting for what runs on it" })
	up := time.Now()
	var gone []string
	for {
		if now, ok := m.sys.Fresh(s.System); ok {
			gone = nil
			is := guestsOn(now, "")
			for _, g := range now.Status.Data.Guests { // wherever a cluster has moved them
				if g.State == "running" {
					is = append(is, g.Name)
				}
			}
			for _, n := range x.Up {
				if !slices.Contains(is, n) {
					gone = append(gone, n)
				}
			}
			if len(gone) == 0 {
				break
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(up) > m.guestFor {
			m.unmute(x)
			if gone == nil {
				return errors.New("it restarted, but the controller can't read it")
			}
			return fmt.Errorf("it restarted, but these aren't running again: %s", strings.Join(gone, ", "))
		}
		if err := m.sleep(ctx); err != nil {
			return err
		}
	}
	m.unmute(x)
	text := "Restarted"
	if x.Token != "" {
		text = "Updated and restarted"
	}
	m.change(r, func() { x.Detail = text })
	_ = m.check(ctx, s.System, s.Node, s.Name)
	return nil
}

// guest updates a container or an app, with the vault open.
func (m *Manager) guest(r *Run, x *Item) error {
	if err := m.vault.Ready(); err != nil {
		return errors.New("the vault was locked in the meantime")
	}
	ch := make(chan error, 1)
	s, _, err := m.sys.Act(x.System, x.Guest, plugin.Install, func(err error) { ch <- err })
	if err != nil {
		return err
	}
	err = <-ch // it always comes, because every action has a limit
	m.note(r.Actor, r.IP, "Update "+x.Name, s.Name, err, "")
	return err
}
