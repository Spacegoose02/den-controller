package assistant

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Spacegoose02/den-controller/internal/plugin"
)

// compatible speaks OpenAI's chat API, which Ollama, LM Studio, llama.cpp and
// many services share.
type compatible struct {
	base, key, model string
	http             *http.Client
	tools            []obj
	messages         []message
}

type message struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCalls  []call `json:"tool_calls,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

type call struct {
	Index    int    `json:"-"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

var errNoList = errors.New("the service doesn't list its models")

const maxAnswer = 8 << 20

func newCompatible(c stored, key string, tools []Tool) *compatible {
	x := &compatible{base: c.URL, key: key, model: c.Model, messages: []message{{Role: "system", Content: prompt}},
		// A redirect could carry the key and the chat to another address.
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	for _, t := range tools {
		x.tools = append(x.tools, obj{"type": "function", "function": obj{"name": t.Name, "description": t.Description, "parameters": t.schema()}})
	}
	return x
}

func (x *compatible) do(ctx context.Context, method, path string, body any) (io.ReadCloser, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(b)
	}
	q, err := http.NewRequestWithContext(ctx, method, x.base+path, r)
	if err != nil {
		return nil, err
	}
	q.Header.Set("Content-Type", "application/json")
	if x.key != "" {
		q.Header.Set("Authorization", "Bearer "+x.key)
	}
	res, err := x.http.Do(q)
	if err != nil {
		return nil, fmt.Errorf("the model's server: %w", plugin.Explain(err))
	}
	if res.StatusCode == 200 {
		return res.Body, nil
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	switch {
	case res.StatusCode == 401 || res.StatusCode == 403:
		return nil, errors.New("the model's server refused the key")
	case res.StatusCode == 404 && method == "GET":
		return nil, errNoList
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return nil, errors.New("the model's server redirects to another address: use that one instead")
	}
	return nil, fmt.Errorf("the model's server answered with HTTP %d%s", res.StatusCode, reason(raw))
}

// reason finds the message in an error, which services write as a string or an object.
func reason(raw []byte) string {
	var e struct{ Error json.RawMessage }
	var o struct{ Message string }
	var s string
	if json.Unmarshal(raw, &e) != nil {
		return ""
	}
	if json.Unmarshal(e.Error, &s) != nil && json.Unmarshal(e.Error, &o) == nil {
		s = o.Message
	}
	if s == "" {
		return ""
	}
	return ": " + line(s, 300)
}

func (x *compatible) models(ctx context.Context) ([]string, error) {
	b, err := x.do(ctx, "GET", "/models", nil)
	if err != nil {
		return nil, err
	}
	defer b.Close()
	var v struct{ Data []struct{ ID string } }
	if json.NewDecoder(io.LimitReader(b, maxAnswer)).Decode(&v) != nil {
		return nil, errors.New("this address doesn't answer like a model server")
	}
	out := []string{}
	for _, m := range v.Data {
		out = append(out, m.ID)
	}
	return out, nil
}

func (x *compatible) user(text string) {
	// After a stopped answer there are two messages in a row, which some models refuse.
	if last := &x.messages[len(x.messages)-1]; last.Role == "user" {
		last.Content += "\n\n" + text
		return
	}
	x.messages = append(x.messages, message{Role: "user", Content: text})
}

func (x *compatible) results(list []toolResult) {
	for _, r := range list {
		if r.failed {
			r.text = "Error: " + r.text
		}
		x.messages = append(x.messages, message{Role: "tool", Content: r.text, ToolCallID: r.id})
	}
}

// thoughts hides reasoning that some servers leave at the start of the text.
type thoughts struct {
	held   string
	inside bool
	past   bool
}

const thinkOpen, thinkClose = "<think>", "</think>"

func (t *thoughts) pass(s string) string {
	if t.past {
		return s
	}
	t.held += s
	if !t.inside {
		h := strings.TrimLeft(t.held, " \r\n\t")
		if strings.HasPrefix(h, thinkOpen) {
			t.inside = true
		} else if strings.HasPrefix(thinkOpen, h) {
			return "" // too early to tell
		} else {
			t.past = true
			return h
		}
	}
	if _, after, ok := strings.Cut(t.held, thinkClose); ok {
		if after = strings.TrimLeft(after, " \r\n\t"); after != "" {
			t.past = true
			return after
		}
	}
	return ""
}

func (x *compatible) next(ctx context.Context, emit func(string)) ([]toolCall, error) {
	body := obj{"model": x.model, "messages": x.messages, "stream": true}
	if len(x.tools) > 0 {
		body["tools"] = x.tools
	}
	b, err := x.do(ctx, "POST", "/chat/completions", body)
	if err != nil {
		return nil, err
	}
	defer b.Close()
	var out strings.Builder
	var calls []call
	var hide thoughts
	finish, done := "", false
	in := bufio.NewScanner(io.LimitReader(b, maxAnswer))
	in.Buffer(make([]byte, 64<<10), 4<<20)
	for !done && in.Scan() {
		data, ok := strings.CutPrefix(in.Text(), "data:")
		if !ok {
			continue
		}
		if data = strings.TrimSpace(data); data == "[DONE]" {
			done = true
			continue
		}
		var e struct {
			Error   json.RawMessage
			Choices []struct {
				Delta struct {
					Content   string
					ToolCalls []struct {
						Index    int
						ID       string
						Function struct{ Name, Arguments string }
					} `json:"tool_calls"`
				}
				FinishReason string `json:"finish_reason"`
			}
		}
		if err := json.Unmarshal([]byte(data), &e); err != nil {
			return nil, errors.New("the model's server sent something that can't be read")
		}
		if len(e.Error) > 0 && string(e.Error) != "null" {
			return nil, fmt.Errorf("the model's server had a problem%s", reason([]byte(data)))
		}
		if len(e.Choices) == 0 {
			continue
		}
		c := e.Choices[0]
		if s := hide.pass(c.Delta.Content); s != "" {
			out.WriteString(s)
			emit(s)
		}
		for _, d := range c.Delta.ToolCalls {
			at := -1
			for i := range calls {
				// Some servers give every call the same index, and tell them apart by ID.
				if calls[i].Index == d.Index && (d.ID == "" || calls[i].ID == d.ID) {
					at = i
				}
			}
			if at < 0 {
				at = len(calls)
				calls = append(calls, call{Index: d.Index, ID: d.ID, Type: "function"})
			}
			calls[at].Function.Name += d.Function.Name
			calls[at].Function.Arguments += d.Function.Arguments
		}
		if c.FinishReason != "" {
			finish = c.FinishReason
		}
	}
	if err := in.Err(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("the connection to the model's server broke off")
	}
	switch {
	case finish == "" && !done:
		return nil, errors.New("the connection to the model's server broke off")
	case finish == "length":
		return nil, errors.New("the answer was cut off. The model may need a larger context size")
	case finish == "content_filter":
		return nil, errors.New("the service declined to answer this")
	}
	if out.Len() == 0 && len(calls) == 0 {
		return nil, nil
	}
	var list []toolCall
	for i := range calls {
		if calls[i].ID == "" {
			calls[i].ID = "call_" + rand.Text()[:12]
		}
		f := &calls[i].Function
		// The server reads this back later, so it has to be an object even when the model wrote something else.
		raw := json.RawMessage(f.Arguments)
		var o map[string]any
		if json.Unmarshal(raw, &o) != nil {
			f.Arguments = "{}"
		}
		list = append(list, toolCall{calls[i].ID, f.Name, raw})
	}
	x.messages = append(x.messages, message{Role: "assistant", Content: out.String(), ToolCalls: calls})
	return list, nil
}
