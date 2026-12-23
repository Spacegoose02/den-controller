package plugin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Update is one thing that has a newer version. A server's packages count as
// one, because they are installed together.
type Update struct {
	ID       string    `json:"id"`   // for a guest, the same as Guest.ID
	Kind     string    `json:"kind"` // os, packages, container, app or plugin
	Name     string    `json:"name"`
	From     string    `json:"from,omitempty"`
	To       string    `json:"to,omitempty"`
	Count    int       `json:"count,omitempty"` // how many packages
	Security int       `json:"security,omitempty"`
	Packages []Package `json:"packages,omitempty"` // may be fewer than Count
	Note     string    `json:"note,omitempty"`
	Can      bool      `json:"can,omitempty"` // whether it can be installed from here; the manager sets it
}

type Package struct {
	Name     string `json:"name"`
	From     string `json:"from,omitempty"`
	To       string `json:"to"`
	Security bool   `json:"security,omitempty"`
}

// Updates is what a system said about its updates. Notes say what it couldn't
// tell, so that an empty list isn't taken for "all up to date".
type Updates struct {
	Items []Update `json:"items"`
	Notes []string `json:"notes"`
}

func (u *Updates) note(f string, a ...any) { u.Notes = append(u.Notes, fmt.Sprintf(f, a...)) }

// stale is how old a system's own check may be before we mention it.
const stale = 7 * 24 * time.Hour

func day(t time.Time) string { return t.Format("Jan 2, 2006") }

// ---------- Procyon ----------

// repo: available (1.2 → 1.3)
var procyonChange = regexp.MustCompile(`: available \((.+?) → (.+?)\)`)

// procyonUpdates reads the last check. With now set, Procyon first asks the
// image registries again, which changes nothing on the server.
func procyonUpdates(ctx context.Context, c *Client, now bool) (*Updates, error) {
	u := &Updates{}
	type app struct {
		App, Status, Checked string
		Images               []string
	}
	if now {
		if _, err := procyonCall(ctx, c, "updates_check", map[string]any{}); err != nil {
			u.note("Procyon couldn't check its apps again: %v", err)
		}
	}
	var list struct {
		LastCheck string
		Apps      []app
	}
	if err := procyonTool(ctx, c, "updates_list", &list); err != nil {
		return nil, err
	}
	unsure := 0
	for _, a := range list.Apps {
		if a.Status != "update available" {
			if a.Status == "not checked yet" || slices.ContainsFunc(a.Images, func(i string) bool { return strings.Contains(i, ": error") }) {
				unsure++
			}
			continue
		}
		x := Update{ID: "app/" + a.App, Kind: "app", Name: a.App}
		for _, i := range a.Images {
			if f := procyonChange.FindStringSubmatch(i); f != nil {
				x.From, x.To = f[1], f[2]
				break
			}
		}
		u.Items = append(u.Items, x)
	}
	if unsure > 0 {
		u.note("Procyon couldn't check %d of %d apps.", unsure, len(list.Apps))
	}

	var sys struct {
		Procyon *struct {
			Current, Latest string
			Available       bool
		}
		Count, Security int
		Packages        []Package
		PackagesError   string
		ListsUpdated    *time.Time
		RebootNeeded    bool
	}
	if err := procyonTool(ctx, c, "updates_system", &sys); err != nil {
		u.note("Update Procyon to see its server's own package updates.")
		// Older versions only mention their own update among the health checks.
		var doc struct {
			Results []struct{ ID, Status, Summary string }
		}
		if procyonTool(ctx, c, "doctor_check", &doc) == nil {
			for _, r := range doc.Results {
				if r.ID == "update" && r.Status == "info" {
					u.Items = append(u.Items, Update{ID: "os/procyon", Kind: "os", Name: "Procyon", Note: r.Summary})
				}
			}
		}
	} else {
		if p := sys.Procyon; p != nil && p.Available {
			u.Items = append(u.Items, Update{ID: "os/procyon", Kind: "os", Name: "Procyon", From: p.Current, To: p.Latest})
		}
		if sys.Count > 0 {
			u.Items = append(u.Items, Update{ID: "packages/", Kind: "packages", Name: "Server packages", Count: sys.Count, Security: sys.Security, Packages: sys.Packages})
		}
		if sys.PackagesError != "" {
			u.note("%s", upper(short(sys.PackagesError)))
		} else if sys.ListsUpdated != nil && time.Since(*sys.ListsUpdated) > stale {
			u.note("The server's package lists are from %s, so newer updates may be missing.", day(*sys.ListsUpdated))
		}
		if sys.RebootNeeded {
			u.note("The server needs a restart to finish an earlier update.")
		}
	}

	var cat struct {
		Plugins []struct {
			ID, Name, Version, Installed string
			Update                       bool
		}
	}
	if procyonTool(ctx, c, "plugins_catalog", &cat) == nil {
		for _, p := range cat.Plugins {
			if p.Update {
				u.Items = append(u.Items, Update{ID: "plugin/" + p.ID, Kind: "plugin", Name: cmp.Or(p.Name, p.ID), From: p.Installed, To: p.Version})
			}
		}
	}
	return u, nil
}

// ---------- Proxmox ----------

func proxmoxUpdates(ctx context.Context, c *Client, _ bool) (*Updates, error) {
	var nodes []struct{ Node, Status string }
	if err := pveGet(ctx, c, "/nodes", &nodes); err != nil {
		return nil, err
	}
	slices.SortFunc(nodes, func(a, b struct{ Node, Status string }) int { return cmp.Compare(a.Node, b.Node) })
	u := &Updates{}
	for _, n := range nodes {
		if n.Status != "online" {
			u.note("%s is offline, so its updates are unknown.", n.Node)
			continue
		}
		at := "/nodes/" + url.PathEscape(n.Node)
		var pkgs []struct{ Package, Version, OldVersion string }
		partly := false
		err := pveGet(ctx, c, at+"/apt/update", &pkgs)
		if errors.Is(err, ErrAuth) {
			// Before 9.x this needed the right to install packages. The list of
			// Proxmox's own packages is open to a read-only token.
			partly = true
			if err = pveGet(ctx, c, at+"/apt/versions", &pkgs); err == nil {
				k := pkgs[:0]
				for _, p := range pkgs {
					if p.OldVersion != "" && p.OldVersion != p.Version {
						k = append(k, p)
					}
				}
				pkgs = k
			}
		}
		if err != nil {
			u.note("%s didn't say which packages have updates: %v.", n.Node, err)
			continue
		}
		if len(pkgs) > 0 {
			x := Update{ID: "packages/" + n.Node, Kind: "packages", Name: n.Node, Count: len(pkgs)}
			for _, p := range pkgs {
				x.Packages = append(x.Packages, Package{Name: p.Package, From: p.OldVersion, To: p.Version})
				if p.Package == "pve-manager" {
					x.From, x.To = "Proxmox VE "+p.OldVersion, p.Version
				}
			}
			slices.SortFunc(x.Packages, func(a, b Package) int { return strings.Compare(a.Name, b.Name) })
			u.Items = append(u.Items, x)
		}
		if partly {
			u.note("%s only shows Proxmox's own packages to a read-only token. Newer versions of Proxmox VE show all of them.", n.Node)
		}
		// The list is only as good as the node's last look at its repositories.
		var tasks []struct {
			Status  string
			EndTime int64
		}
		if pveGet(ctx, c, at+"/tasks?typefilter=aptupdate&source=archive&limit=1", &tasks) == nil {
			switch {
			case len(tasks) == 0:
				u.note("%s has no record of a recent look for updates, so some may be missing.", n.Node)
			case tasks[0].Status != "OK":
				u.note("%s failed to look for updates on %s, so some may be missing. Check Updates → Repositories on that node.", n.Node, day(time.Unix(tasks[0].EndTime, 0)))
			case time.Since(time.Unix(tasks[0].EndTime, 0)) > stale:
				u.note("%s last looked for updates on %s, so newer ones may be missing.", n.Node, day(time.Unix(tasks[0].EndTime, 0)))
			}
		}
	}
	return u, nil
}

// ---------- Unraid ----------

// Unraid's own check adds notifications such as "Plugin - name [2026.12.01]"
// and "System - Unraid [7.3.1]". The first word depends on the language.
var unraidNotice = regexp.MustCompile(`^\S.* - (.+) \[(.+)\]$`)

// unraidReleases is where Unraid itself looks for new versions.
var unraidReleases = "https://releases.unraid.net/os"

func unraidUpdates(ctx context.Context, c *Client, _ bool) (*Updates, error) {
	u := &Updates{}
	var info struct {
		Info struct {
			Versions struct{ Core struct{ Unraid string } }
		}
	}
	if err := unraidQuery(ctx, c, `{info{versions{core{unraid}}}}`, &info); err != nil {
		return nil, err
	}
	have := info.Info.Versions.Core.Unraid

	var doc struct {
		Docker struct {
			Containers []struct {
				ID                string
				Names             []string
				IsUpdateAvailable *bool
			}
		}
	}
	if err := unraidQuery(ctx, c, `{docker{containers{id names isUpdateAvailable}}}`, &doc); err != nil {
		u.note("Unraid didn't say which containers have updates: %v.", err)
	}
	unknown := 0
	for _, x := range doc.Docker.Containers {
		if x.IsUpdateAvailable == nil {
			unknown++
		} else if *x.IsUpdateAvailable && len(x.Names) > 0 {
			u.Items = append(u.Items, Update{ID: "container/" + x.ID, Kind: "container", Name: strings.TrimPrefix(x.Names[0], "/")})
		}
	}
	if unknown > 0 {
		u.note("Unraid hasn't checked %d of %d containers. Press Check for Updates on its Docker page, or let it check by itself under Settings → Notifications.", unknown, len(doc.Docker.Containers))
	}

	var notes struct {
		Notifications struct {
			List []struct{ Title, Link, Timestamp string }
		}
	}
	if err := unraidQuery(ctx, c, `{notifications{list(filter:{type:UNREAD,offset:0,limit:200}){title link timestamp}}}`, &notes); err != nil {
		u.note("Unraid didn't share its notifications, so plugin updates are unknown.")
	}
	next := ""
	plugins := map[string]Update{}
	for _, n := range notes.Notifications.List {
		f := unraidNotice.FindStringSubmatch(n.Title)
		if f == nil {
			continue
		}
		switch n.Link {
		case "/Tools/Update":
			if newer(f[2], cmp.Or(next, have)) {
				next = f[2]
			}
		case "/Plugins":
			// Plugin versions are dates, so the text order is the right one.
			if old := plugins[f[1]]; f[2] > old.To {
				x := Update{ID: "plugin/" + f[1], Kind: "plugin", Name: f[1], To: f[2], Note: "From an Unraid notification. Archive it there if you've already updated."}
				plugins[f[1]] = x
			}
		}
	}
	for _, x := range plugins {
		u.Items = append(u.Items, x)
	}
	u.note("Plugin updates only show when Unraid is set to check them, under Settings → Notifications.")

	if v, err := unraidLatest(ctx, have); err == nil {
		next = v
	} else {
		u.note("Unraid's release server didn't answer, so a new Unraid version may be missing.")
	}
	if next != "" {
		u.Items = append(u.Items, Update{ID: "os/unraid", Kind: "os", Name: "Unraid", From: have, To: next})
	}
	slices.SortFunc(u.Items, func(a, b Update) int { return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.Name, b.Name)) })
	return u, nil
}

// unraidLatest asks Unraid's release server, as Unraid does, and returns the
// newer version or "". Only the installed version is sent.
func unraidLatest(ctx context.Context, have string) (string, error) {
	if have == "" {
		return "", errors.New("unknown version")
	}
	branch := "stable"
	if strings.Contains(have, "-") {
		branch = "next"
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "GET", unraidReleases+"?"+url.Values{"branch": {branch}, "current_version": {have}}.Encode(), nil)
	if err != nil {
		return "", err
	}
	// Its own client: the system's certificate and credential play no part here.
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var out struct {
		Version string
		IsNewer *bool
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil || res.StatusCode != 200 || out.IsNewer == nil {
		return "", errors.New("unexpected answer")
	}
	if *out.IsNewer && newer(out.Version, have) {
		return out.Version, nil
	}
	return "", nil
}

// newer compares versions such as 7.3.1 and 7.4.0-beta.2.
func newer(a, b string) bool {
	an, ap, _ := strings.Cut(a, "-")
	bn, bp, _ := strings.Cut(b, "-")
	x, y := strings.Split(an, "."), strings.Split(bn, ".")
	for i := range max(len(x), len(y)) {
		var p, q int
		if i < len(x) {
			p, _ = strconv.Atoi(x[i])
		}
		if i < len(y) {
			q, _ = strconv.Atoi(y[i])
		}
		if p != q {
			return p > q
		}
	}
	if ap == "" || bp == "" { // a final release is newer than its betas
		return ap == "" && bp != ""
	}
	return ap > bp
}

func upper(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
