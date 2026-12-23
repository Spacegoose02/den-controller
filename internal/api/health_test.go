package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHealth(t *testing.T) {
	r := newRig(t)
	r.ready()
	n := 0
	ntfy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { n++ }))
	defer ntfy.Close()

	v := r.want(200, "GET", "/api/health/notify", nil)
	if v["ntfyOn"] != false || len(v["pushKey"].(string)) != 87 {
		t.Fatalf("%v", v)
	}
	if out := r.want(422, "POST", "/api/health/notify/test", nil); out["error"] != "add a phone or turn on ntfy first" {
		t.Errorf("%v", out)
	}
	in := map[string]any{"tell": v["tell"], "downAfter": 3, "over": true, "remind": false, "private": false, "ntfyOn": true, "ntfyUrl": ntfy.URL, "ntfyTopic": "den", "ntfyToken": "tk_x"}
	v = r.want(200, "PUT", "/api/health/notify", in)
	if v["downAfter"] != 3.0 || v["remind"] != false || v["hasToken"] != true || v["ntfyToken"] != nil {
		t.Errorf("%v", v)
	}
	r.want(200, "POST", "/api/health/notify/test", nil)
	if n != 1 {
		t.Errorf("%d messages", n)
	}
	in["tell"] = map[string]string{"disk": "sometimes"}
	r.want(422, "PUT", "/api/health/notify", in)
	r.want(422, "POST", "/api/health/devices", map[string]any{"name": "x", "subscription": map[string]any{"endpoint": "http://192.168.1.10/", "keys": map[string]string{}}})
	r.want(404, "DELETE", "/api/health/devices/1", nil)

	if err := r.s.Health.Event("", "", "warn", "Something happened"); err != nil {
		t.Fatal(err)
	}
	r.want(404, "POST", "/api/health/alerts/1/snooze", map[string]int{"hours": 1}) // already over
	r.want(200, "GET", "/api/health/alerts", nil)
	r.want(200, "GET", "/api/health/alerts/past", nil)
	r.want(404, "POST", "/api/health/mute/x", map[string]int{"hours": 1})
	r.want(422, "POST", "/api/health/mute/x", map[string]int{"hours": 9999})
	r.want(404, "GET", "/api/health/history/x?range=day", nil)
	r.want(422, "GET", "/api/health/history/x?range=ages", nil)

	// Where alerts go is worth proving that it's you.
	r.later(10 * time.Minute)
	if out := r.want(403, "PUT", "/api/health/notify", in); out["code"] != "confirm" {
		t.Errorf("%v", out)
	}
}
