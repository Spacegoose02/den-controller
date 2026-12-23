package plugin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Logs describes how a kind of system shows its logs, with the read-only
// credential.
type Logs struct {
	// Guests are the kinds of guest that have logs of their own.
	Guests []string
	// Sources lists the logs of a guest, or of the server when guest is "".
	// The first one is shown first. Notes say what can't be read, and why.
	Sources func(ctx context.Context, c *Client, guest string) (*LogSources, error)
	// Read returns the newest lines, oldest first, as the system sent them.
	// Clean has to run before anyone sees them.
	Read func(ctx context.Context, c *Client, q LogQuery) (*LogPage, error)
}

type LogSource struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Group string `json:"group,omitempty"`
}

type LogSources struct {
	Items []LogSource `json:"items"`
	Notes []string    `json:"notes"`
}

func (s *LogSources) add(group, id, name string) {
	s.Items = append(s.Items, LogSource{id, name, group})
}
func (s *LogSources) note(f string, a ...any) { s.Notes = append(s.Notes, fmt.Sprintf(f, a...)) }

type LogQuery struct {
	Source string
	Lines  int
	Level  string // "", LogWarn for warnings and errors, or LogError
	Text   string // only lines with this text, in any case
}

const (
	LogWarn  = "warn"
	LogError = "err"
	// MaxLogLines is the most lines that are read, and so also searched, at once.
	MaxLogLines = 2000
)

// want is how many lines to ask a system for that can't filter by itself. The
// few extra ones let Clean see a secret that is announced on the line before.
func (q LogQuery) want() int {
	if q.Level != "" || q.Text != "" {
		return MaxLogLines
	}
	return min(q.Lines+20, MaxLogLines)
}

type LogLine struct {
	At      string `json:"at,omitempty"` // RFC 3339, when it isn't part of the text
	Level   string `json:"level,omitempty"`
	Text    string `json:"text"`
	leveled bool   // the system told the level
}

type LogPage struct {
	Lines []LogLine `json:"lines"`
	Notes []string  `json:"notes"`
	// Hidden is how many values that look secret were taken out.
	Hidden int `json:"hidden"`
	// Searched is how many lines the filter looked at, or 0 when the system filtered.
	Searched int `json:"searched"`
	// filtered is true when the system has already applied the query's filter.
	filtered bool
}

func textLines(s string) []LogLine {
	var out []LogLine
	for l := range strings.SplitSeq(strings.TrimRight(s, "\r\n"), "\n") {
		out = append(out, LogLine{Text: l})
	}
	return out
}

var errLogSource = errors.New("this log doesn't exist")

// noField recognizes a query that this version of Unraid doesn't know yet.
func noField(err error) bool {
	return err != nil && strings.Contains(err.Error(), "Cannot query field")
}

// ---------- Unraid ----------

var unraidLogs = &Logs{Guests: []string{"container"}, Sources: unraidLogSources, Read: unraidLogRead}

// These files in /var/log aren't text.
var binaryLog = regexp.MustCompile(`^(wtmp|btmp|lastlog|faillog|utmp)|\.(gz|xz|bz2|zst|zip|db|journal|pid)$`)

func unraidLogSources(ctx context.Context, c *Client, guest string) (*LogSources, error) {
	s := &LogSources{}
	if guest != "" {
		s.add("", guest, "Container log")
		return s, nil
	}
	var r struct {
		LogFiles []struct {
			Name string
			Size num
		}
	}
	if err := unraidQuery(ctx, c, `{logFiles{name size}}`, &r); err != nil {
		if noField(err) {
			return nil, errors.New("this version of Unraid can't share its logs: update it")
		}
		return nil, err
	}
	slices.SortFunc(r.LogFiles, func(a, b struct {
		Name string
		Size num
	}) int {
		return cmp.Or(rank(a.Name, "syslog"), -rank(b.Name, "syslog"), strings.Compare(a.Name, b.Name))
	})
	for _, f := range r.LogFiles {
		if f.Size == 0 || f.Name != path.Base(f.Name) || binaryLog.MatchString(f.Name) {
			continue
		}
		name := f.Name
		if name == "syslog" {
			name = "System log"
		}
		s.add("", "file/"+f.Name, name)
	}
	if len(s.Items) == 0 {
		s.note("Unraid listed no log files.")
	}
	return s, nil
}

// rank puts one name before all others.
func rank(name, first string) int {
	if name == first {
		return -1
	}
	return 0
}

func unraidLogRead(ctx context.Context, c *Client, q LogQuery) (*LogPage, error) {
	kind, name, _ := strings.Cut(q.Source, "/")
	switch {
	case kind == "file" && name != "" && name == path.Base(name) && name != "..":
		var r struct{ LogFile struct{ Content string } }
		err := unraidCall(ctx, c, `query($path:String!,$lines:Int){logFile(path:$path,lines:$lines){content}}`,
			map[string]any{"path": "/var/log/" + name, "lines": q.want()}, &r)
		if err != nil {
			return nil, err
		}
		p := &LogPage{}
		if r.LogFile.Content != "" {
			p.Lines = textLines(r.LogFile.Content)
		}
		return p, nil
	case kind == "container" && name != "":
		var r struct {
			Docker struct {
				Logs struct {
					Lines []struct{ Timestamp, Message string }
				}
			}
		}
		err := unraidCall(ctx, c, `query($id:PrefixedID!,$tail:Int){docker{logs(id:$id,tail:$tail){lines{timestamp message}}}}`,
			map[string]any{"id": name, "tail": q.want()}, &r)
		if noField(err) {
			return nil, errors.New("this version of Unraid can't share container logs: update it")
		}
		if err != nil {
			return nil, err
		}
		p := &LogPage{Notes: []string{"Unraid shares only a container's normal output. What it writes to its error output is missing here, so also look at the log on Unraid's Docker page."}}
		for _, l := range r.Docker.Logs.Lines {
			p.Lines = append(p.Lines, LogLine{At: l.Timestamp, Text: l.Message})
		}
		return p, nil
	}
	return nil, errLogSource
}

// ---------- Proxmox ----------

var proxmoxLogs = &Logs{Guests: []string{"vm", "lxc"}, Sources: proxmoxLogSources, Read: proxmoxLogRead}

const syslogPriv = "Sys.Syslog"

var pveNode = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

type pveTaskInfo struct {
	UPID, Type, ID, User, Status string
	StartTime, EndTime           int64
}

func (t pveTaskInfo) bad() bool {
	return t.EndTime > 0 && t.Status != "OK" && !strings.HasPrefix(t.Status, "WARNINGS")
}

func pveTasks(ctx context.Context, c *Client, node, more string) ([]pveTaskInfo, error) {
	var ts []pveTaskInfo
	err := pveGet(ctx, c, "/nodes/"+node+"/tasks?source=all"+more, &ts)
	slices.SortStableFunc(ts, func(a, b pveTaskInfo) int { return cmp.Compare(b.StartTime, a.StartTime) })
	return ts, err
}

func proxmoxLogSources(ctx context.Context, c *Client, guest string) (*LogSources, error) {
	s := &LogSources{}
	each := func(group string, ts []pveTaskInfo) {
		for _, t := range ts {
			if pveTask.MatchString(t.UPID) {
				s.add(group, "task/"+t.UPID, time.Unix(t.StartTime, 0).UTC().Format("Jan 2 15:04 UTC")+", "+strings.TrimSpace(t.Type+" "+t.ID))
			}
		}
	}
	if guest != "" {
		m := pveGuest.FindStringSubmatch(guest)
		if m == nil {
			return nil, errLogSource
		}
		s.add("", "tasks/"+m[1]+"/"+m[3], "What Proxmox did")
		s.note("Proxmox can't see the logs inside a guest. This shows what Proxmox did with it, such as starts, stops and backups.")
		ts, err := pveTasks(ctx, c, m[1], "&limit=20&vmid="+m[3])
		if err != nil {
			return nil, err
		}
		each("One task in full", ts)
		return s, nil
	}
	var nodes []struct{ Node, Status string }
	if err := pveGet(ctx, c, "/nodes", &nodes); err != nil {
		return nil, err
	}
	slices.SortFunc(nodes, func(a, b struct{ Node, Status string }) int { return cmp.Compare(a.Node, b.Node) })
	for _, n := range nodes {
		if !pveNode.MatchString(n.Node) {
			continue
		}
		if n.Status != "online" {
			s.note("%s is offline, so its logs can't be read.", n.Node)
			continue
		}
		s.add(n.Node, "journal/"+n.Node, n.Node+": system log")
		s.add(n.Node, "tasks/"+n.Node, n.Node+": tasks")
		if ts, err := pveTasks(ctx, c, n.Node, "&limit=10&errors=1"); err == nil {
			// Running tasks are listed too, whatever the filter says.
			each(n.Node+": failed tasks", slices.DeleteFunc(ts, func(t pveTaskInfo) bool { return !t.bad() }))
		}
	}
	return s, nil
}

func proxmoxLogRead(ctx context.Context, c *Client, q LogQuery) (*LogPage, error) {
	kind, rest, _ := strings.Cut(q.Source, "/")
	node, vmid, one := strings.Cut(rest, "/")
	p := &LogPage{}
	switch {
	case kind == "journal" && pveNode.MatchString(rest):
		var lines []string
		err := pveGet(ctx, c, fmt.Sprintf("/nodes/%s/journal?lastentries=%d", rest, q.want()), &lines)
		if errors.Is(err, ErrAuth) {
			return nil, fmt.Errorf("the token may not read system logs. In Proxmox, create a role with only %s and add it on path / for both the user and the token, beside PVEAuditor", syslogPriv)
		}
		if err != nil {
			return nil, err
		}
		for _, l := range lines {
			if !pveCursor.MatchString(l) {
				p.Lines = append(p.Lines, LogLine{Text: l})
			}
		}
		return p, nil
	case kind == "tasks" && pveNode.MatchString(node) && (!one || pveVMID.MatchString(vmid)):
		more := fmt.Sprintf("&limit=%d", min(q.want(), 500))
		if one {
			more += "&vmid=" + vmid
		}
		ts, err := pveTasks(ctx, c, node, more)
		if err != nil {
			return nil, err
		}
		slices.Reverse(ts)
		for _, t := range ts {
			l := LogLine{At: time.Unix(t.StartTime, 0).UTC().Format(time.RFC3339), leveled: true}
			state := "still running"
			if t.EndTime > 0 {
				state = fmt.Sprintf("%s after %s", cmp.Or(t.Status, "ended"), time.Duration(t.EndTime-t.StartTime)*time.Second)
			}
			l.Text = fmt.Sprintf("%s by %s: %s", strings.TrimSpace(t.Type+" "+t.ID), t.User, state)
			if t.bad() {
				l.Level = LogError
			} else if strings.HasPrefix(t.Status, "WARNINGS") {
				l.Level = LogWarn
			}
			p.Lines = append(p.Lines, l)
		}
		return p, nil
	case kind == "task" && pveTask.MatchString(rest):
		var lines []struct{ T string }
		node := strings.Split(rest, ":")[1]
		if !pveNode.MatchString(node) {
			return nil, errLogSource
		}
		// Proxmox counts from the start, so read it all to get to the end.
		if err := pveGet(ctx, c, "/nodes/"+node+"/tasks/"+url.PathEscape(rest)+"/log?limit=100000", &lines); err != nil {
			return nil, err
		}
		for _, l := range lines[max(0, len(lines)-q.want()):] {
			p.Lines = append(p.Lines, LogLine{Text: l.T})
		}
		return p, nil
	}
	return nil, errLogSource
}

var (
	pveVMID = regexp.MustCompile(`^[0-9]+$`)
	// The journal's answer begins and ends with a cursor.
	pveCursor = regexp.MustCompile(`^s=[0-9a-f]+;i=[0-9a-f]+;`)
)

// ---------- Procyon ----------

var procyonLogs = &Logs{Guests: []string{"app"}, Sources: procyonLogSources, Read: procyonLogRead}

func procyonLogSources(ctx context.Context, c *Client, guest string) (*LogSources, error) {
	s := &LogSources{}
	app := strings.TrimPrefix(guest, "app/")
	if guest != "" {
		s.add("", guest, "App log")
	} else {
		s.add("", "system", "System log")
		s.add("", "kernel", "Kernel")
		s.add("", "procyon", "Procyon")
		s.add("", "containers", "All containers together")
	}
	text, err := procyonCall(ctx, c, "logs_sources", map[string]any{})
	if errors.Is(err, ErrAuth) {
		return nil, err
	}
	var r struct {
		Containers  []struct{ Name, App string }
		FailedUnits []string
	}
	if err == nil {
		err = json.Unmarshal([]byte(text), &r)
	}
	if err != nil {
		// Procyon cuts a very long list, and then it can't be read.
		s.note("Procyon didn't list its containers and services one by one.")
		return s, nil
	}
	for _, u := range r.FailedUnits {
		if guest == "" {
			s.add("Failed services", "unit:"+u, u)
		}
	}
	for _, x := range r.Containers {
		if guest == "" || x.App == app {
			s.add("One container", "container:"+x.Name, x.Name)
		}
	}
	return s, nil
}

// Procyon writes "2026-12-01 10:00:00.000 [name] ERR: text".
var procyonLevel = regexp.MustCompile(`^(?:\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3} )?(?:\[[^\]]*\] )?(ERR|WARN): `)

func procyonLogRead(ctx context.Context, c *Client, q LogQuery) (*LogPage, error) {
	p := &LogPage{}
	if app, ok := strings.CutPrefix(q.Source, "app/"); ok && app != "" {
		// This tool also hides the passwords in the app's own settings.
		text, err := procyonCall(ctx, c, "app_logs", map[string]any{"name": app})
		if err != nil {
			return nil, err
		}
		if rest, cut := strings.CutPrefix(text, "…(earlier output cut)\n"); cut {
			// The first line may have lost its start, and with it the word that marks a secret.
			_, text, _ = strings.Cut(rest, "\n")
			p.Notes = append(p.Notes, "Procyon sends only the newest part of an app's log. Pick one of its containers to search further back.")
		}
		if strings.TrimSpace(text) != "" {
			p.Lines = textLines(text)
		}
		return p, nil
	}
	level := map[string]string{"": "all", LogWarn: "warn", LogError: "err"}[q.Level]
	text, err := procyonCall(ctx, c, "logs_read", map[string]any{"source": q.Source, "lines": min(q.Lines, 500), "level": level, "grep": q.Text})
	if err != nil {
		return nil, err
	}
	p.filtered = true
	if text == "(no matching lines)" {
		return p, nil
	}
	if rest, cut := strings.CutPrefix(text, "(older lines cut)\n"); cut {
		text = rest
		p.Notes = append(p.Notes, "Procyon sends only the newest part of a log. Search to look further back.")
	}
	p.Lines = textLines(text)
	for i, l := range p.Lines {
		if m := procyonLevel.FindStringSubmatch(l.Text); m != nil {
			p.Lines[i].Level, p.Lines[i].leveled = strings.ToLower(m[1]), true
		}
	}
	return p, nil
}
