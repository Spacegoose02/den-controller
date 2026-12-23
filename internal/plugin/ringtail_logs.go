package plugin

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// A game server's logs are its console and Ringtail's crash reports.
var ringtailLogs = &Logs{Guests: []string{"game"}, Sources: ringtailLogSources, Read: ringtailLogRead}

type ringtailLine struct {
	TS         int64 // milliseconds
	Kind, Text string
}

func ringtailLogSources(ctx context.Context, c *Client, guest string) (*LogSources, error) {
	s := &LogSources{}
	if guest == "" {
		var list []ringtailServer
		if err := ringtail(ctx, c, "GET", "/servers", &list); err != nil {
			return nil, err
		}
		for _, x := range list {
			if ringtailID.MatchString(x.ID) {
				s.add("Game servers", "console/"+x.ID, x.Name)
			}
		}
		s.note("Ringtail shares the consoles of its game servers, but not a log of its own.")
		return s, nil
	}
	if !ringtailID.MatchString(guest) {
		return nil, errLogSource
	}
	s.add("", "console/"+guest, "Console")
	var r struct {
		Crashes []struct {
			ID int64
			At int64
		}
	}
	if err := ringtail(ctx, c, "GET", "/servers/"+guest+"/crashes", &r); err != nil {
		s.note("Ringtail didn't list the crashes: %v", err)
	}
	for _, x := range r.Crashes {
		name := fmt.Sprintf("Crash %d", x.ID)
		if x.At > 0 {
			name = time.Unix(x.At, 0).UTC().Format("Jan 2 15:04 UTC")
		}
		s.add("Crashes", fmt.Sprintf("crash/%s/%d", guest, x.ID), name)
	}
	return s, nil
}

func ringtailLogRead(ctx context.Context, c *Client, q LogQuery) (*LogPage, error) {
	kind, rest, _ := strings.Cut(q.Source, "/")
	id, crash, one := strings.Cut(rest, "/")
	if !ringtailID.MatchString(id) {
		return nil, errLogSource
	}
	var r struct{ Lines []ringtailLine }
	p := &LogPage{}
	switch {
	case kind == "console" && !one:
		// Ringtail holds 1000 lines and starts empty when it restarts.
		if err := ringtail(ctx, c, "GET", fmt.Sprintf("/servers/%s/console?lines=%d", id, min(q.want(), 1000)), &r); err != nil {
			return nil, err
		}
	case kind == "crash" && pveVMID.MatchString(crash):
		if err := ringtail(ctx, c, "GET", "/servers/"+id+"/crashes/"+crash, &r); err != nil {
			return nil, err
		}
		r.Lines = r.Lines[max(0, len(r.Lines)-q.want()):]
	default:
		return nil, errLogSource
	}
	for _, l := range r.Lines {
		x := LogLine{Text: l.Text}
		if l.TS > 0 {
			x.At = time.UnixMilli(l.TS).UTC().Format(time.RFC3339Nano)
		}
		if l.Kind == "panel" {
			x.Text = "[Ringtail] " + l.Text
		}
		p.Lines = append(p.Lines, x)
	}
	return p, nil
}
