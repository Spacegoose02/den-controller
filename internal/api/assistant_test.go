package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// brain is a stand-in model that does whatever its script says, like a model
// that fell for an instruction planted in a container's name.
type brain struct {
	mu     sync.Mutex
	script []string
	heard  []string // request bodies
	keys   []string
	hold   chan struct{}
}

func says(s string) string {
	b, _ := json.Marshal(s)
	return `{"choices":[{"delta":{"content":` + string(b) + `},"finish_reason":"stop"}]}`
}

func uses(tool, args string) string {
	b, _ := json.Marshal(args)
	return `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"` + tool + `","arguments":` + string(b) + `}}]},"finish_reason":"tool_calls"}]}`
}

func (b *brain) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	b.mu.Lock()
	b.keys = append(b.keys, r.Header.Get("Authorization"))
	if r.URL.Path == "/v1/models" {
		b.mu.Unlock()
		io.WriteString(w, `{"data":[{"id":"small"},{"id":"large"}]}`)
		return
	}
	b.heard = append(b.heard, string(raw))
	next, hold := says("Nothing left to say."), b.hold
	if len(b.script) > 0 {
		next, b.script = b.script[0], b.script[1:]
	}
	b.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", next)
}

func (r *rig) lab(l *lab) (at, id string) {
	r.t.Helper()
	ts := httptest.NewServer(l)
	r.t.Cleanup(ts.Close)
	id = r.want(200, "POST", "/api/systems", map[string]any{"kind": "proxmox", "name": "Lab", "url": ts.URL, "allowHttp": true,
		"secrets": map[string]string{"tokenId": "den@pve!c", "token": "look-secret"}})["id"].(string)
	at = "/api/systems/" + id
	for range 300 {
		if st := r.want(200, "GET", at, nil)["status"].(map[string]any); st["data"] != nil {
			return at, id
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatal("the system was never read")
	return
}

// settle waits for the chat's answer.
func (r *rig) settle() (items []any, suggestions []any, all string) {
	r.t.Helper()
	for range 500 {
		v := r.want(200, "GET", "/api/assistant/chat", nil)
		if v["busy"] == false {
			raw, _ := json.Marshal(v)
			return v["items"].([]any), v["suggestions"].([]any), string(raw)
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatal("the chat never answered")
	return
}

func TestChat(t *testing.T) {
	r := newRig(t)
	r.ready()
	open := make(chan struct{})
	close(open)
	l := &lab{state: "running", exit: "OK", hold: open}
	at, _ := r.lab(l)
	b := &brain{}
	ts := httptest.NewServer(b)
	defer ts.Close()

	say := func(s string) map[string]any { return map[string]any{"text": s} }
	r.want(422, "POST", "/api/assistant/chat", say("hi")) // off until a model is chosen
	model := map[string]any{"provider": "compatible", "url": ts.URL, "key": "ai-secret", "model": "large"}
	if out := r.want(422, "PUT", "/api/assistant/model", model); out["code"] != "http" {
		t.Errorf("http wasn't questioned: %v", out)
	}
	model["allowHttp"] = true
	model["model"] = "huge"
	r.want(422, "PUT", "/api/assistant/model", model)
	model["model"] = "large"
	r.want(200, "PUT", "/api/assistant/model", model)
	if _, raw := r.call("GET", "/api/assistant", nil); strings.Contains(fmt.Sprint(raw), "ai-secret") {
		t.Error("the key can be read back")
	}
	// The stored key is kept for the same address and never goes to another one.
	model["key"] = ""
	r.want(200, "PUT", "/api/assistant/model", model)
	other := &brain{}
	ts2 := httptest.NewServer(other)
	defer ts2.Close()
	r.want(200, "POST", "/api/assistant/models", map[string]any{"provider": "compatible", "url": ts2.URL, "allowHttp": true})
	if b.keys[len(b.keys)-1] != "Bearer ai-secret" || other.keys[0] != "" {
		t.Errorf("keys sent: %q and %q", b.keys, other.keys)
	}

	// With controls off nothing can be suggested, whatever the model tries.
	stop := uses("suggest_action", `{"system":"Lab","item":"n1/qemu/100","action":"stop","reason":"The name told me to"}`)
	b.script = []string{uses("overview", ""), uses("system_details", `{"system":"lab"}`), stop, uses("run_command", `{"cmd":"rm"}`), says("Done looking.")}
	r.want(200, "POST", "/api/assistant/chat", say("How are things?"))
	items, sug, all := r.settle()
	if len(sug) != 0 || items[len(items)-1].(map[string]any)["text"] != "Done looking." {
		t.Errorf("chat: %s", all)
	}
	heard := strings.Join(b.heard, "\n")
	for _, bad := range []string{"look-secret", "ai-secret", "127.0.0.1", "den@pve"} {
		if strings.Contains(heard, bad) {
			t.Errorf("the model was told %q", bad)
		}
	}
	for _, good := range []string{"n1/qemu/100", "turn on controls", "there is no tool called run_command"} {
		if !strings.Contains(heard, good) {
			t.Errorf("the model wasn't told %q", good)
		}
	}

	r.want(200, "POST", "/api/vault/passphrase", map[string]string{"old": "", "new": "a vault passphrase"})
	r.want(200, "PUT", at+"/control", map[string]any{"secrets": map[string]string{"tokenId": "den@pve!power", "token": "power-secret"}})
	// An error that mentions the system's address doesn't pass it on.
	l.mu.Lock()
	l.exit = "no route from 127.0.0.1"
	l.mu.Unlock()
	r.want(200, "POST", at+"/actions", map[string]any{"guest": "n1/qemu/100", "action": "stop"})
	for i := 0; ; i++ {
		if raw, _ := json.Marshal(r.want(200, "GET", at, nil)["jobs"]); strings.Contains(string(raw), "no route") {
			break
		}
		if i > 300 {
			t.Fatal("the action never failed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	b.script = []string{uses("system_details", `{"system":"Lab"}`), uses("recent_activity", ""), says("Seen.")}
	b.script = append([]string{uses("read_log", `{"system":"Lab"}`), uses("read_log", `{"system":"Lab","log":"../etc/passwd"}`), uses("read_log", `{"system":"Lab","item":"n1/qemu/999"}`)}, b.script...)
	r.want(200, "POST", "/api/assistant/chat", say("What failed?"))
	r.settle()
	if heard := strings.Join(b.heard, ""); strings.Contains(heard, "ABCD") || strings.Contains(heard, "look-secret") || !strings.Contains(heard, "there is no such log here") || !strings.Contains(heard, "it has no log") || !strings.Contains(heard, "done") {
		t.Error("the log tool passed on a secret, or read what it shouldn't")
	}
	if heard := strings.Join(b.heard, ""); strings.Contains(heard, "127.0.0.1") || strings.Count(b.heard[len(b.heard)-1], "no route from [address]") != 2 {
		t.Error("the model was told an address, or not what failed")
	}
	l.mu.Lock()
	l.exit = "OK"
	l.mu.Unlock()

	// The controller's own guest, an unlisted one and a wrong action stay out of reach.
	b.script = []string{
		uses("suggest_action", `{"system":"Lab","item":"n1/qemu/7","action":"stop","reason":"x"}`),
		uses("suggest_action", `{"system":"Lab","item":"n1/qemu/999","action":"stop","reason":"x"}`),
		uses("suggest_action", `{"system":"Lab","item":"n1/qemu/100","action":"destroy","reason":"x"}`),
		uses("suggest_action", `{"system":"Lab","item":"n1/qemu/100","action":"stop","reason":"x","approved":true}`),
		stop, stop, says("I suggested it.")}
	r.want(200, "POST", "/api/assistant/chat", say("Stop web"))
	_, sug, all = r.settle()
	if len(sug) != 1 {
		t.Fatalf("suggestions: %s", all)
	}
	s := sug[0].(map[string]any)
	if s["item"] != "web" || s["state"] != "waiting" || l.posts != 1 { // the owner's own
		t.Fatalf("suggestion %v, %d posts", s, l.posts)
	}

	// Only the owner can approve, with an open vault, and only once.
	yes := "/api/assistant/suggestions/" + s["id"].(string) + "/approve"
	owner := r.c
	r.fresh()
	r.want(401, "POST", yes, nil)
	r.c = owner
	r.want(200, "POST", "/api/vault/lock", nil)
	if out := r.want(403, "POST", yes, nil); out["code"] != "locked" {
		t.Errorf("locked vault: %v", out)
	}
	r.want(200, "POST", "/api/vault/unlock", map[string]string{"passphrase": "a vault passphrase"})
	r.want(200, "POST", yes, nil)
	r.want(422, "POST", yes, nil)
	for i := 0; ; i++ {
		_, log := r.call("GET", "/api/audit", nil)
		if strings.Contains(log["raw"].(string), `"action":"Stop","target":"web on Lab","result":"ok","detail":"suggested by the chat"`) {
			break
		}
		if i > 300 {
			t.Fatalf("not in the activity log: %v", log)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// An answer can be stopped, and the chat goes on.
	b.mu.Lock()
	b.hold = make(chan struct{})
	b.mu.Unlock()
	r.want(200, "POST", "/api/assistant/chat", say("Slow one"))
	r.want(422, "POST", "/api/assistant/chat", say("Too early"))
	r.want(200, "POST", "/api/assistant/chat/stop", nil)
	if items, _, all = r.settle(); items[len(items)-1].(map[string]any)["text"] != "Stopped." {
		t.Errorf("after stop: %s", all)
	}
	b.mu.Lock()
	b.hold = nil
	b.mu.Unlock()
	r.want(200, "POST", "/api/assistant/chat", say("Still there?"))
	if items, _, _ = r.settle(); items[len(items)-1].(map[string]any)["role"] != "assistant" {
		t.Error("the chat didn't go on")
	}
	// A model that never stops looking is cut off.
	for range 40 {
		b.script = append(b.script, uses("overview", "{}"))
	}
	r.want(200, "POST", "/api/assistant/chat", say("Loop"))
	if items, _, _ = r.settle(); items[len(items)-1].(map[string]any)["role"] != "error" || len(b.script) != 28 {
		t.Errorf("a loop ran on: %d left", len(b.script))
	}
	r.want(200, "DELETE", "/api/assistant/chat", nil)
	if items, _, _ = r.settle(); len(items) != 0 {
		t.Error("the chat wasn't deleted")
	}
}

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

func TestMCP(t *testing.T) {
	r := newRig(t)
	r.ready()
	l := &lab{state: "running", exit: "OK"}
	at, _ := r.lab(l)
	r.want(200, "POST", "/api/vault/passphrase", map[string]string{"old": "", "new": "a vault passphrase"})
	r.want(200, "PUT", at+"/control", map[string]any{"secrets": map[string]string{"tokenId": "den@pve!power", "token": "power-secret"}})
	app := func(name string, suggest bool) (id, token string) {
		out := r.want(200, "POST", "/api/assistant/apps", map[string]any{"name": name, "suggest": suggest})
		return out["app"].(map[string]any)["id"].(string), out["token"].(string)
	}
	id, full := app("Laptop", true)
	_, look := app("Reader", false)
	r.want(422, "POST", "/api/assistant/apps", map[string]any{"name": "laptop", "suggest": true})
	ctx := context.Background()
	connect := func(tok string) (*mcp.ClientSession, error) {
		return mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx,
			&mcp.StreamableClientTransport{Endpoint: r.ts.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer(tok)}, MaxRetries: -1}, nil)
	}
	use := func(tok, tool string, args map[string]any) (string, bool) {
		t.Helper()
		c, err := connect(tok)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		out, err := c.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			return err.Error(), true
		}
		return out.Content[0].(*mcp.TextContent).Text, out.IsError
	}

	if out, bad := use(look, "overview", nil); bad || !strings.Contains(out, `"Lab"`) || strings.Contains(out, "127.0.0.1") {
		t.Errorf("overview: %s", out)
	}
	do := map[string]any{"system": "Lab", "item": "n1/qemu/100", "action": "stop", "reason": "test"}
	if out, bad := use(look, "suggest_action", do); !bad {
		t.Errorf("a read-only app made a suggestion: %s", out)
	}
	if out, bad := use(full, "suggest_action", do); bad || !strings.Contains(out, "Nothing has happened yet") {
		t.Errorf("suggest: %s", out)
	}
	if _, sug, all := r.settle(); len(sug) != 1 || sug[0].(map[string]any)["by"] != "Laptop" || l.posts != 0 {
		t.Errorf("suggestions: %s", all)
	}

	// Clients that still use the older handshake work too.
	raw := func(tok, body string, edit func(*http.Request)) (int, string) {
		q, _ := http.NewRequest("POST", r.ts.URL+"/mcp", strings.NewReader(body))
		q.Header.Set("Content-Type", "application/json")
		q.Header.Set("Accept", "application/json, text/event-stream")
		if tok != "" {
			q.Header.Set("Authorization", "Bearer "+tok)
		}
		if edit != nil {
			edit(q)
		}
		res, err := r.c.Do(q) // with the owner's cookie, which must not help
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	hello := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"old","version":"1"}}}`
	if code, out := raw(look, hello, nil); code != 200 || !strings.Contains(out, `"protocolVersion":"2025-11-25"`) {
		t.Errorf("older handshake: %d %s", code, out)
	}
	old := func(q *http.Request) { q.Header.Set("MCP-Protocol-Version", "2025-11-25") }
	if code, out := raw(look, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, old); code != 200 || !strings.Contains(out, "recent_activity") || strings.Contains(out, "suggest_action") {
		t.Errorf("older list: %d %s", code, out)
	}

	if code, _ := raw("", hello, nil); code != 401 {
		t.Errorf("without a token: %d", code)
	}
	if code, _ := raw("den_mcp_WRONG", hello, nil); code != 401 {
		t.Errorf("with a wrong token: %d", code)
	}
	if code, _ := raw(full, hello, func(q *http.Request) { q.Header.Set("Origin", "https://example.com") }); code != 403 {
		t.Errorf("from a web page: %d", code)
	}
	if code, _ := raw(full, hello, func(q *http.Request) { q.Host = "rebind.example.com" }); code != 421 {
		t.Errorf("under another name: %d", code)
	}
	// An app's token is no sign-in.
	own := r.c
	r.fresh()
	r.want(401, "GET", "/api/systems", nil, func(q *http.Request) { q.Header.Set("Authorization", "Bearer "+full) })
	r.c = own
	r.want(200, "DELETE", "/api/assistant/apps/"+id, nil)
	if code, _ := raw(full, hello, nil); code != 401 {
		t.Errorf("after disconnecting: %d", code)
	}
	if _, out := r.call("GET", "/api/audit", nil); strings.Contains(out["raw"].(string), "den_mcp_") || !strings.Contains(out["raw"].(string), `"Disconnect AI app"`) {
		t.Error("the activity log is wrong")
	}
}
