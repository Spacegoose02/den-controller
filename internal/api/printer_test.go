package api

import (
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestPrinterJob adds a printer, which needs no credential, and cancels a job on it.
func TestPrinterJob(t *testing.T) {
	r := newRig(t)
	r.ready()
	var looks atomic.Int32 // after the cancel
	var cancelled atomic.Bool
	attr := func(tag byte, name, value string) string {
		return string([]byte{tag, 0, byte(len(name))}) + name + string([]byte{0, byte(len(value))}) + value
	}
	num := func(n byte) string { return string([]byte{0, 0, 0, n}) }
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, _ := io.ReadAll(q.Body)
		out := "\x02\x00\x00\x00\x00\x00\x00\x01"
		switch binary.BigEndian.Uint16(b[2:]) {
		case 0x0b:
			out += "\x04" + attr(0x23, "printer-state", num(4)) + attr(0x23, "operations-supported", num(8)) + attr(0x23, "", num(0x3c))
		case 0x0a:
			// A real printer keeps a cancelled job in the queue for a moment.
			if !cancelled.Load() || looks.Add(1) < 2 {
				out += "\x02" + attr(0x21, "job-id", num(7)) + attr(0x23, "job-state", num(5)) + attr(0x42, "job-name", "Letter")
			}
		case 0x08:
			cancelled.Store(true)
		}
		io.WriteString(w, out+"\x03")
	}))
	defer ts.Close()
	at := "/api/systems/" + r.want(200, "POST", "/api/systems", map[string]any{"kind": "printer", "name": "Office", "url": ts.URL})["id"].(string)
	state := func(parts ...string) {
		t.Helper()
		var raw string
		for range 400 {
			_, out := r.call("GET", "/api/audit", nil)
			_, list := r.call("GET", "/api/systems", nil)
			raw = out["raw"].(string) + list["raw"].(string)
			ok := true
			for _, p := range parts {
				ok = ok && strings.Contains(raw, p)
			}
			if ok {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("no %q in %s", parts, raw)
	}
	state(`"summary":"Printing, 1 job"`)
	r.want(200, "POST", "/api/vault/passphrase", map[string]string{"old": "", "new": "a vault passphrase"})
	r.want(200, "PUT", at+"/control", map[string]any{"secrets": map[string]string{"user": "sam"}})
	r.want(422, "POST", at+"/actions", map[string]string{"guest": "job/7", "action": "stop"})
	r.want(422, "POST", at+"/actions", map[string]string{"guest": "printer", "action": "stop"}) // this one can't pause
	r.want(200, "POST", at+"/actions", map[string]string{"guest": "printer", "action": "identify"})
	r.want(200, "POST", at+"/actions", map[string]string{"guest": "job/7", "action": "cancel"})
	state(`"action":"Cancel","target":"Letter on Office","result":"ok"`, `"action":"Identify"`, `"summary":"Printing, queue empty"`)
	if looks.Load() < 2 {
		t.Error("the cancel counted as done while the job was still there")
	}
}
