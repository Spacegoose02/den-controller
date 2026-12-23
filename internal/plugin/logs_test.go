package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func ids(s *LogSources) string {
	var out []string
	for _, x := range s.Items {
		out = append(out, x.ID)
	}
	return strings.Join(out, " ")
}

func TestUnraidLogs(t *testing.T) {
	var asked map[string]any
	answer := ""
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Variables map[string]any }
		_ = json.NewDecoder(r.Body).Decode(&in)
		asked = in.Variables
		_, _ = io.WriteString(w, answer)
	})
	ctx := context.Background()
	answer = `{"data":{"logFiles":[{"name":"docker.log","size":10},{"name":"wtmp","size":9},{"name":"syslog","size":5},{"name":"empty","size":0},{"name":"syslog.1.gz","size":5},{"name":"apcupsd.events","size":3}]}}`
	s, err := Unraid.Logs.Sources(ctx, c, "")
	if err != nil || ids(s) != "file/syslog file/apcupsd.events file/docker.log" {
		t.Errorf("%v %+v", err, s)
	}
	answer = `{"data":{"logFile":{"content":"a\nb\n"}}}`
	p, err := Unraid.Logs.Read(ctx, c, LogQuery{Source: "file/syslog", Lines: 5})
	if err != nil || text(p) != "a\nb" || asked["path"] != "/var/log/syslog" || asked["lines"] != float64(25) {
		t.Errorf("%v %+v %v", err, p, asked)
	}
	for _, bad := range []string{"file/../passwd", "file/..", "file/", "container/", "x", "file/a/b"} {
		if _, err := Unraid.Logs.Read(ctx, c, LogQuery{Source: bad}); !errors.Is(err, errLogSource) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	answer = `{"data":{"docker":{"logs":{"lines":[{"timestamp":"2026-12-23T10:00:00.000Z","message":"hi"}]}}}}`
	p, err = Unraid.Logs.Read(ctx, c, LogQuery{Source: "container/s:c1", Lines: 5, Text: "h"})
	if err != nil || p.Lines[0].At != "2026-12-23T10:00:00.000Z" || len(p.Notes) != 1 || asked["id"] != "s:c1" || asked["tail"] != float64(MaxLogLines) {
		t.Errorf("%v %+v %v", err, p, asked)
	}
	answer = `{"errors":[{"message":"Cannot query field \"logs\" on type \"Docker\"."}]}`
	if _, err = Unraid.Logs.Read(ctx, c, LogQuery{Source: "container/s:c1"}); err == nil || !strings.Contains(err.Error(), "update it") {
		t.Error(err)
	}
}

func TestProxmoxLogs(t *testing.T) {
	const upid = "UPID:n1:0001:0002:0003:vzdump:100:root@pam:"
	journal := 200
	var got string
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.RequestURI()
		switch p := strings.TrimPrefix(r.URL.Path, "/api2/json/nodes"); {
		case r.Method != "GET":
			t.Errorf("sent %s", r.Method)
		case p == "":
			_, _ = io.WriteString(w, `{"data":[{"node":"n2","status":"offline"},{"node":"n1","status":"online"}]}`)
		case p == "/n1/journal":
			w.WriteHeader(journal)
			_, _ = io.WriteString(w, `{"data":["s=0a;i=1;b=2;m=3;t=4;x=5","Dec 23 10:00:00 n1 kernel: hi","s=0a;i=2;b=2;m=3;t=4;x=5"],"success":1}`)
		case p == "/n1/tasks":
			_, _ = io.WriteString(w, `{"data":[{"upid":"UPID:n1:1:2:3:qmstart:100:root@pam:","type":"qmstart","id":"100","user":"root@pam","starttime":200},{"upid":"`+upid+`","type":"vzdump","id":"100","user":"root@pam","starttime":100,"endtime":190,"status":"got timeout"}]}`)
		case strings.HasSuffix(p, "/log"):
			_, _ = io.WriteString(w, `{"data":[{"n":1,"t":"one"},{"n":2,"t":"two"}]}`)
		default:
			w.WriteHeader(404)
		}
	})
	c.Secret = func(n string) (string, error) { return map[string]string{"tokenId": "den@pve!c", "token": "x"}[n], nil }
	ctx := context.Background()
	s, err := Proxmox.Logs.Sources(ctx, c, "")
	if err != nil || ids(s) != "journal/n1 tasks/n1 task/"+upid || len(s.Notes) != 1 {
		t.Errorf("%v %+v", err, s)
	}
	s, err = Proxmox.Logs.Sources(ctx, c, "n1/qemu/100")
	if err != nil || !strings.HasPrefix(ids(s), "tasks/n1/100 task/UPID") || len(s.Items) != 3 || !strings.Contains(got, "vmid=100") {
		t.Errorf("%v %+v %s", err, s, got)
	}
	read := func(src string) string {
		p, err := Proxmox.Logs.Read(ctx, c, LogQuery{Source: src, Lines: 5})
		if err != nil {
			return err.Error()
		}
		return text(p)
	}
	if s := read("journal/n1"); s != "Dec 23 10:00:00 n1 kernel: hi" {
		t.Error(s)
	}
	if s := read("tasks/n1/100"); s != "vzdump 100 by root@pam: got timeout after 1m30s\nqmstart 100 by root@pam: still running" {
		t.Error(s)
	}
	if s := read("task/" + upid); s != "one\ntwo" || !strings.Contains(got, "/nodes/n1/tasks/UPID") {
		t.Error(s, got)
	}
	journal = 403
	if s := read("journal/n1"); !strings.Contains(s, "Sys.Syslog") {
		t.Error(s)
	}
	for _, bad := range []string{"journal/n1/../x", "journal/n1?a", "tasks/n1/1&x=1", "tasks/../x", "task/UPID:../x:1:", "task/x", ""} {
		if s := read(bad); s != errLogSource.Error() {
			t.Errorf("%s: %s", bad, s)
		}
	}
}

// Reading system logs is allowed for monitoring, but it isn't part of controls.
func TestProxmoxSyslogRight(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"/":{"Sys.Audit":1,"Sys.Syslog":1}}}`)
	})
	c.Secret = func(n string) (string, error) { return map[string]string{"tokenId": "den@pve!c", "token": "x"}[n], nil }
	if err := Proxmox.ReadOnly(context.Background(), c); err != nil {
		t.Error(err)
	}
}

func TestProcyonLogs(t *testing.T) {
	results := map[string]string{
		"logs_sources": `{"containers":[{"name":"web-1","app":"web"},{"name":"other","app":""}],"failedUnits":["x.service"],"units":["ssh.service (running)"]}`,
		"logs_read":    "(older lines cut)\n2026-12-23 10:00:00.000 [web-1] ERR: boom\n2026-12-23 10:00:01.000 [web-1] error words are fine\n",
		"app_logs":     "…(earlier output cut)\nhalf a line\nweb-1  | whole line\n",
	}
	c := procyon(t, "[]", results, false)
	ctx := context.Background()
	if s, err := Procyon.Logs.Sources(ctx, c, ""); err != nil || ids(s) != "system kernel procyon containers unit:x.service container:web-1 container:other" {
		t.Errorf("%v %+v", err, s)
	}
	if s, err := Procyon.Logs.Sources(ctx, c, "app/web"); err != nil || ids(s) != "app/web container:web-1" {
		t.Errorf("%v %+v", err, s)
	}
	q := LogQuery{Source: "containers", Lines: 5, Level: LogError}
	p, err := Procyon.Logs.Read(ctx, c, q)
	if err != nil {
		t.Fatal(err)
	}
	p.Clean(q, nil)
	if len(p.Lines) != 2 || p.Lines[0].Level != LogError || len(p.Notes) != 1 || p.Searched != 0 {
		t.Errorf("%+v", p)
	}
	if p, err = Procyon.Logs.Read(ctx, c, LogQuery{Source: "app/web", Lines: 5}); err != nil || text(p) != "web-1  | whole line" || len(p.Notes) != 1 {
		t.Errorf("%v %+v", err, p)
	}
	results["logs_sources"] = `"{\"containers\":[…(cut)"`
	if s, err := Procyon.Logs.Sources(ctx, c, ""); err != nil || len(s.Items) != 4 || len(s.Notes) != 1 {
		t.Errorf("%v %+v", err, s)
	}
	delete(results, "logs_read")
	if _, err = Procyon.Logs.Read(ctx, c, q); err == nil {
		t.Error("a refused read counts as an empty log")
	}
}

func TestEveryKindShowsLogs(t *testing.T) {
	for _, k := range []Kind{Unraid, Proxmox, Procyon} {
		if k.Logs == nil || slices.Contains(k.Logs.Guests, "") {
			t.Errorf("%s", k.ID)
		}
	}
}
