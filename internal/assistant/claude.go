package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

type claude struct {
	client anthropic.Client
	params anthropic.MessageNewParams
}

func newClaude(c stored, key string, tools []Tool) *claude {
	// Nothing from the environment may change where the key goes.
	x := &claude{client: anthropic.NewClient(option.WithoutEnvironmentDefaults(), option.WithBaseURL(c.URL), option.WithAPIKey(key))}
	// Thinking and effort stay at each model's own defaults, because the owner
	// picks the model and they don't all accept the same settings.
	x.params = anthropic.MessageNewParams{Model: c.Model, MaxTokens: 16000,
		System:       []anthropic.TextBlockParam{{Text: prompt}},
		CacheControl: anthropic.NewCacheControlEphemeralParam()}
	for _, t := range tools {
		s := t.schema()
		x.params.Tools = append(x.params.Tools, anthropic.ToolUnionParam{OfTool: &anthropic.ToolParam{
			Name: t.Name, Description: anthropic.String(t.Description),
			InputSchema: anthropic.ToolInputSchemaParam{Properties: s["properties"], Required: s["required"].([]string),
				ExtraFields: map[string]any{"additionalProperties": false}},
		}})
	}
	return x
}

func (x *claude) models(ctx context.Context) ([]string, error) {
	var out []string
	p := x.client.Models.ListAutoPaging(ctx, anthropic.ModelListParams{})
	for p.Next() {
		out = append(out, p.Current().ID)
	}
	return out, claudeError(p.Err())
}

func (x *claude) user(text string) {
	x.params.Messages = append(x.params.Messages, anthropic.NewUserMessage(anthropic.NewTextBlock(text)))
}

func (x *claude) results(list []toolResult) {
	var b []anthropic.ContentBlockParamUnion
	for _, r := range list {
		b = append(b, anthropic.NewToolResultBlock(r.id, r.text, r.failed))
	}
	x.params.Messages = append(x.params.Messages, anthropic.NewUserMessage(b...))
}

func (x *claude) next(ctx context.Context, emit func(string)) ([]toolCall, error) {
	s := x.client.Messages.NewStreaming(ctx, x.params)
	defer s.Close()
	var m anthropic.Message
	for s.Next() {
		e := s.Current()
		if err := m.Accumulate(e); err != nil {
			return nil, errors.New("Claude's answer couldn't be read")
		}
		if d, ok := e.AsAny().(anthropic.ContentBlockDeltaEvent); ok {
			if t, ok := d.Delta.AsAny().(anthropic.TextDelta); ok && t.Text != "" {
				emit(t.Text)
			}
		}
	}
	if err := s.Err(); err != nil {
		return nil, claudeError(err)
	}
	// An answer that was cut off isn't kept, and its tools don't run.
	switch m.StopReason {
	case anthropic.StopReasonEndTurn, anthropic.StopReasonStopSequence, anthropic.StopReasonToolUse:
	case anthropic.StopReasonRefusal:
		return nil, errors.New("Claude declined to answer this. If it keeps happening, start a new chat")
	case anthropic.StopReasonMaxTokens:
		return nil, errors.New("the answer got too long and was cut off")
	case anthropic.StopReasonModelContextWindowExceeded:
		return nil, errors.New("this chat is full: start a new one")
	default:
		return nil, fmt.Errorf("Claude stopped early (%s)", line(string(m.StopReason), 60))
	}
	if len(m.Content) == 0 {
		return nil, nil
	}
	x.params.Messages = append(x.params.Messages, m.ToParam())
	if m.StopReason != anthropic.StopReasonToolUse {
		return nil, nil
	}
	var calls []toolCall
	for _, b := range m.Content {
		if t, ok := b.AsAny().(anthropic.ToolUseBlock); ok {
			calls = append(calls, toolCall{t.ID, t.Name, json.RawMessage(t.JSON.Input.Raw())})
		}
	}
	return calls, nil
}

func claudeError(err error) error {
	var e *anthropic.Error
	if err == nil || !errors.As(err, &e) {
		if err != nil && !errors.Is(err, context.Canceled) {
			return fmt.Errorf("Claude can't be reached: %s", line(err.Error(), 200))
		}
		return err
	}
	switch {
	case e.StatusCode == 401 || e.StatusCode == 403:
		return errors.New("Anthropic refused the API key")
	case e.StatusCode == 429:
		return errors.New("your Anthropic account has reached a limit: try again later")
	case e.StatusCode >= 500:
		return errors.New("Claude is busy or has a problem right now: try again in a minute")
	}
	return fmt.Errorf("Anthropic said: %s", line(e.Message, 300))
}
