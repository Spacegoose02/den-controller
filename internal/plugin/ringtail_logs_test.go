package plugin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
)

func TestRingtailLogs(t *testing.T) {
	var asked string
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		asked = r.Method + " " + r.URL.RequestURI()
		body := map[string]string{
			"/api/v1/servers":              `[{"id":"a1","name":"Survival"},{"id":"../x","name":"odd"}]`,
			"/api/v1/servers/a1/crashes":   `{"crashes":[{"id":1798000179000,"at":1798000179,"exit_code":3}]}`,
			"/api/v1/servers/a1/console":   `{"lines":[{"seq":1,"ts":1798000179123,"kind":"out","text":"Ready"},{"kind":"input","text":"den> save"},{"kind":"panel","text":"Stopped"}]}`,
			"/api/v1/servers/a1/crashes/7": `{"id":7,"lines":[{"kind":"out","text":"one"},{"kind":"err","text":"Segmentation fault"}]}`,
		}[r.URL.Path]
		if body == "" {
			w.WriteHeader(404)
		}
		_, _ = io.WriteString(w, body)
	})
	ctx := context.Background()
	if s, err := Ringtail.Logs.Sources(ctx, c, ""); err != nil || ids(s) != "console/a1" || len(s.Notes) != 1 {
		t.Errorf("%v %+v", err, s)
	}
	s, err := Ringtail.Logs.Sources(ctx, c, "a1")
	if err != nil || ids(s) != "console/a1 crash/a1/1798000179000" || len(s.Notes) != 0 {
		t.Errorf("%v %+v", err, s)
	}
	p, err := Ringtail.Logs.Read(ctx, c, LogQuery{Source: "console/a1", Lines: 5})
	if err != nil || text(p) != "Ready\nden> save\n[Ringtail] Stopped" || p.Lines[0].At != "2026-12-23T04:29:39.123Z" || asked != "GET /api/v1/servers/a1/console?lines=25" {
		t.Errorf("%v %+v %s", err, p, asked)
	}
	if p, err = Ringtail.Logs.Read(ctx, c, LogQuery{Source: "crash/a1/7", Lines: 5}); err != nil || text(p) != "one\nSegmentation fault" {
		t.Errorf("%v %+v", err, p)
	}
	for _, bad := range []string{"", "console/", "console/../me", "console/a1/stop", "crash/a1", "crash/a1/x", "stop/a1", "crash/a1/7/8"} {
		if _, err := Ringtail.Logs.Read(ctx, c, LogQuery{Source: bad}); !errors.Is(err, errLogSource) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
