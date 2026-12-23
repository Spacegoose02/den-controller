package api

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLogs(t *testing.T) {
	r := newRig(t)
	if got, _ := r.call("GET", "/api/systems/x/log?source=a", nil); got != 401 {
		t.Errorf("signed out: %d", got)
	}
	r.ready()
	ts := httptest.NewServer(&lab{state: "running"})
	defer ts.Close()
	at := "/api/systems/" + r.want(200, "POST", "/api/systems", map[string]any{"kind": "proxmox", "name": "Lab", "url": ts.URL, "allowHttp": true,
		"secrets": map[string]string{"tokenId": "den@pve!c", "token": "look-secret"}})["id"].(string)
	for range 200 {
		if d := r.want(200, "GET", at, nil)["status"].(map[string]any)["data"]; d != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	list := r.want(200, "GET", at+"/logs?guest="+url.QueryEscape("n1/qemu/100"), nil)
	if n := len(list["items"].([]any)); n != 2 {
		t.Errorf("%d logs: %v", n, list)
	}
	r.want(422, "GET", at+"/logs?guest=n1/qemu/999", nil)
	r.want(200, "GET", at+"/logs", nil)
	out := r.want(200, "GET", at+"/log?source=journal/n1", nil)
	if n := len(out["lines"].([]any)); n != 3 || out["hidden"] != float64(2) {
		t.Errorf("%v", out)
	}
	_, all := r.call("GET", at+"/log?source=journal/n1&text=code", nil)
	for _, l := range all["lines"].([]any) {
		if s := l.(map[string]any)["text"].(string); strings.Contains(s, "ABCD") || strings.Contains(s, "look-secret") {
			t.Errorf("a secret got through: %s", s)
		}
	}
	for _, bad := range []string{"source=journal/n1&lines=0", "source=journal/n1&lines=9999", "source=journal/n1&lines=x", "source=journal/n1&level=x", "source=../x", "", "source=journal/n1&text=" + strings.Repeat("a", 201)} {
		r.want(422, "GET", at+"/log?"+bad, nil)
	}
	r.want(404, "GET", "/api/systems/none/log?source=a", nil)
}
