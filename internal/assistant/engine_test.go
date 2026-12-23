package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// serve answers each request with the next script and keeps what was asked.
func serve(t *testing.T, scripts ...string) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var asked []map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		asked = append(asked, b)
		if len(asked) > len(scripts) {
			w.WriteHeader(500)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, scripts[len(asked)-1])
	}))
	t.Cleanup(ts.Close)
	return ts, &asked
}

func sse(typ string, lines ...string) string {
	var b strings.Builder
	for _, l := range lines {
		if typ == Claude {
			var x struct{ Type string }
			json.Unmarshal([]byte(l), &x)
			fmt.Fprintf(&b, "event: %s\n", x.Type)
		}
		fmt.Fprintf(&b, "data: %s\n\n", l)
	}
	return b.String()
}

func claudeTurn(stop string, blocks ...string) string {
	l := []string{`{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"x","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":1}}}`}
	l = append(l, blocks...)
	l = append(l, `{"type":"message_delta","delta":{"stop_reason":"`+stop+`","stop_sequence":null},"usage":{"output_tokens":5}}`, `{"type":"message_stop"}`)
	return sse(Claude, l...)
}

var testTools = []Tool{{Name: "system_details", Description: "d", Properties: obj{"system": text("name")}, Required: []string{"system"}}}

func TestClaudeEngine(t *testing.T) {
	ts, asked := serve(t,
		claudeTurn("tool_use",
			`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2lnbmVk"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t1","name":"system_details","input":{}}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"system\":"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"Lab\"}"}}`,
			`{"type":"content_block_stop","index":1}`),
		claudeTurn("end_turn",
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"All "}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"good."}}`,
			`{"type":"content_block_stop","index":0}`),
		claudeTurn("max_tokens",
			`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t2","name":"system_details","input":{}}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"system\":\"La"}}`,
			`{"type":"content_block_stop","index":0}`))
	e := newClaude(stored{Provider: Claude, URL: ts.URL, Model: "claude-opus-5-6"}, "key", testTools)
	e.user("How is Lab?")
	var said string
	emit := func(s string) { said += s }
	calls, err := e.next(context.Background(), emit)
	if err != nil || len(calls) != 1 || calls[0].name != "system_details" || string(calls[0].input) != `{"system":"Lab"}` {
		t.Fatalf("calls %v %v", calls, err)
	}
	e.results([]toolResult{{"t1", "{}", false}})
	if calls, err = e.next(context.Background(), emit); err != nil || len(calls) != 0 || said != "All good." {
		t.Fatalf("%v %v %q", calls, err, said)
	}
	// The thinking block goes back unchanged, or the service refuses the conversation.
	raw, _ := json.Marshal((*asked)[1]["messages"])
	if !strings.Contains(string(raw), `"signature":"c2lnbmVk"`) || !strings.Contains(string(raw), `"tool_use_id":"t1"`) {
		t.Errorf("the second request lacks the first answer: %s", raw)
	}
	e.user("And now?")
	if calls, err = e.next(context.Background(), emit); err == nil || len(calls) != 0 {
		t.Errorf("a tool call that was cut off ran: %v %v", calls, err)
	}
}

func TestCompatibleEngine(t *testing.T) {
	ts, asked := serve(t,
		sse(Compatible,
			`{"choices":[{"delta":{"role":"assistant","content":"<thi"}}]}`,
			`{"choices":[{"delta":{"content":"nk>secret plan</think>\n\n"}}]}`,
			`{"choices":[{"delta":{"content":"Looking."}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"system_details","arguments":"{\"sys"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"tem\":\"Lab\"}"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"b","function":{"name":"system_details","arguments":"not json"}}]},"finish_reason":"tool_calls"}]}`,
			`[DONE]`),
		sse(Compatible, `{"choices":[{"delta":{"content":"Fine."},"finish_reason":"stop"}]}`),
		sse(Compatible, `{"choices":[{"delta":{"content":"Half an ans"}}]}`),
		sse(Compatible, `{"error":{"message":"out of memory"}}`))
	e := newCompatible(stored{URL: ts.URL, Model: "m"}, "", testTools)
	e.user("Hi")
	var said string
	emit := func(s string) { said += s }
	calls, err := e.next(context.Background(), emit)
	if err != nil || len(calls) != 2 || string(calls[0].input) != `{"system":"Lab"}` || string(calls[1].input) != "not json" || said != "Looking." {
		t.Fatalf("%v %v %q", calls, err, said)
	}
	e.results([]toolResult{{"a", "{}", false}, {"b", "bad", true}})
	if _, err = e.next(context.Background(), emit); err != nil || said != "Looking.Fine." {
		t.Fatalf("%v %q", err, said)
	}
	raw, _ := json.Marshal((*asked)[1]["messages"])
	if strings.Contains(string(raw), "secret plan") || strings.Contains(string(raw), "not json") || !strings.Contains(string(raw), `"tool_call_id":"b"`) {
		t.Errorf("second request: %s", raw)
	}
	e.user("Again")
	if _, err = e.next(context.Background(), emit); err == nil {
		t.Error("an answer that broke off counted as whole")
	}
	e.user("Again")
	if _, err = e.next(context.Background(), emit); err == nil || !strings.Contains(err.Error(), "out of memory") {
		t.Errorf("got %v", err)
	}
	if last := e.messages[len(e.messages)-1]; last.Content != "Again\n\nAgain" {
		t.Errorf("two messages in a row: %+v", last)
	}
}

func TestThoughts(t *testing.T) {
	for in, want := range map[string]string{"plain": "plain", "<b>x": "<b>x", "<think>a</think>b": "b", "a <think>b</think>": "a <think>b</think>", "<think>never ends": ""} {
		var h thoughts
		got := ""
		for _, r := range in {
			got += h.pass(string(r))
		}
		if got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
}

func TestCleanBase(t *testing.T) {
	for in, want := range map[string]string{
		"http://192.168.1.10:11434": "http://192.168.1.10:11434/v1", "https://ai.example.com/api/v1/": "https://ai.example.com/api/v1", "ai.example.com": "https://ai.example.com/v1",
		"https://u:p@ai.example.com": "", "ftp://x": "", "": "", "https://ai.example.com/?key=1": "",
	} {
		if got, _ := cleanBase(in, true); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
	if _, err := cleanBase("http://192.168.1.10", false); err == nil {
		t.Error("http was accepted without asking")
	}
}
