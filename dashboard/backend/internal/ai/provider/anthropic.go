package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// DefaultAnthropicModel is a new Anthropic connector's model.
const DefaultAnthropicModel = "claude-opus-5-5"

type anthropicProvider struct {
	c      Config
	client anthropic.Client
}

func newAnthropic(c Config) (Provider, error) {
	if c.APIKey == "" {
		return nil, errors.New("anthropic: an API key (Claude Console)")
	}
	if c.Model == "" {
		c.Model = DefaultAnthropicModel
	}
	// Nothing from the environment: no ANTHROPIC_* variable, profile or
	// federation - the connector's settings only.
	opts := []option.RequestOption{option.WithoutEnvironmentDefaults(), option.WithAPIKey(c.APIKey), option.WithMaxRetries(2)}
	if c.HTTP != nil {
		opts = append(opts, option.WithHTTPClient(c.HTTP))
	}
	if c.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(c.BaseURL))
	}
	return &anthropicProvider{c: c, client: anthropic.NewClient(opts...)}, nil
}

func (a *anthropicProvider) Models(ctx context.Context) ([]string, error) {
	var out []string
	it := a.client.Models.ListAutoPaging(ctx, anthropic.ModelListParams{})
	for it.Next() {
		out = append(out, it.Current().ID)
	}
	return out, apiError(it.Err())
}

func (a *anthropicProvider) params(r Request) (anthropic.BetaMessageNewParams, error) {
	p := anthropic.BetaMessageNewParams{
		Model:     anthropic.Model(a.c.Model),
		MaxTokens: a.c.MaxTokens,
		System:    []anthropic.BetaTextBlockParam{{Text: r.System}},
		Thinking: anthropic.BetaThinkingConfigParamUnion{OfAdaptive: &anthropic.BetaThinkingConfigAdaptiveParam{
			Display: anthropic.BetaThinkingConfigAdaptiveDisplaySummarized,
		}},
		OutputConfig: anthropic.BetaOutputConfigParam{Effort: anthropic.BetaOutputConfigEffort(or(a.c.Effort, "medium"))},
		// The prefix - tools, system, history - cached up to the last
		// message.
		CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
	}
	if a.c.Fallbacks {
		p.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
		p.Betas = append(p.Betas, anthropic.AnthropicBetaServerSideFallback2026_07_01)
	}
	for _, t := range r.Tools {
		var s struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		}
		if err := json.Unmarshal(t.Schema, &s); err != nil {
			return p, fmt.Errorf("tool %s: %w", t.Name, err)
		}
		tp := anthropic.BetaToolParam{
			Name:        t.Name,
			Description: anthropic.String(t.Description),
			InputSchema: anthropic.BetaToolInputSchemaParam{
				Properties:  s.Properties,
				Required:    s.Required,
				ExtraFields: map[string]any{"additionalProperties": false},
			},
			// The input streams as it's written; ai/tools validates it.
			EagerInputStreaming: anthropic.Bool(true),
		}
		p.Tools = append(p.Tools, anthropic.BetaToolUnionParam{OfTool: &tp})
	}
	// Thinking takes tool_choice auto or none only: a forced call
	// (ChoiceTool) is left to the model - Claude searches unasked.
	if r.Choice == ChoiceNone && len(p.Tools) > 0 {
		p.ToolChoice = anthropic.BetaToolChoiceUnionParam{OfNone: &anthropic.BetaToolChoiceNoneParam{}}
	}
	for _, m := range r.Messages {
		switch m.Role {
		case User:
			var blocks []anthropic.BetaContentBlockParamUnion
			for _, res := range m.Results {
				blocks = append(blocks, toolResult(res))
			}
			if m.Text != "" {
				blocks = append(blocks, anthropic.NewBetaTextBlock(m.Text))
			}
			p.Messages = append(p.Messages, anthropic.NewBetaUserMessage(blocks...))
			if m.Context != "" {
				// The operator's channel, after the user's message: the
				// cached prefix stays, and the model weighs it as the
				// Controller's, not the user's.
				p.Messages = append(p.Messages, anthropic.NewBetaSystemMessage(anthropic.BetaSystemMessageOutputConfigParam{},
					anthropic.BetaSystemMessageParamContentUnion{OfText: &anthropic.BetaTextBlockParam{Text: m.Context}}))
			}
		case Assistant:
			var msg anthropic.BetaMessage
			if err := json.Unmarshal(m.Raw, &msg); err != nil {
				return p, fmt.Errorf("a stored answer: %w", err)
			}
			p.Messages = append(p.Messages, msg.ToParam())
		}
	}
	return p, nil
}

func toolResult(res Result) anthropic.BetaContentBlockParamUnion {
	tr := anthropic.BetaToolResultBlockParam{ToolUseID: res.CallID, IsError: anthropic.Bool(res.IsError)}
	if len(res.Sources) > 0 && !res.IsError {
		for _, s := range res.Sources {
			tr.Content = append(tr.Content, anthropic.BetaToolResultBlockParamContentUnion{OfSearchResult: &anthropic.BetaSearchResultBlockParam{
				Source:    s.URL,
				Title:     s.Title,
				Content:   []anthropic.BetaTextBlockParam{{Text: s.Text}},
				Citations: anthropic.BetaCitationsConfigParam{Enabled: anthropic.Bool(true)},
			}})
		}
	} else {
		tr.Content = []anthropic.BetaToolResultBlockParamContentUnion{{OfText: &anthropic.BetaTextBlockParam{Text: or(res.Content, "(empty)")}}}
	}
	return anthropic.BetaContentBlockParamUnion{OfToolResult: &tr}
}

func (a *anthropicProvider) Stream(ctx context.Context, r Request, on func(Event)) (Answer, error) {
	p, err := a.params(r)
	if err != nil {
		return Answer{}, err
	}
	stream := a.client.Beta.Messages.NewStreaming(ctx, p)
	defer stream.Close()
	var msg anthropic.BetaMessage
	for stream.Next() {
		ev := stream.Current()
		if err := msg.Accumulate(ev); err != nil {
			return Answer{}, err
		}
		switch e := ev.AsAny().(type) {
		case anthropic.BetaRawContentBlockStartEvent:
			if tu, ok := e.ContentBlock.AsAny().(anthropic.BetaToolUseBlock); ok {
				on(Event{Kind: EventCall, Text: tu.Name})
			}
		case anthropic.BetaRawContentBlockDeltaEvent:
			switch d := e.Delta.AsAny().(type) {
			case anthropic.BetaTextDelta:
				on(Event{Kind: EventText, Text: d.Text})
			case anthropic.BetaThinkingDelta:
				on(Event{Kind: EventThinking, Text: d.Thinking})
			}
		}
	}
	if err := stream.Err(); err != nil {
		return Answer{}, apiError(err)
	}
	return anthropicAnswer(msg)
}

func anthropicAnswer(msg anthropic.BetaMessage) (Answer, error) {
	raw, err := json.Marshal(msg)
	if err != nil {
		return Answer{}, err
	}
	out := Answer{Model: string(msg.Model), Message: Message{Role: Assistant, Raw: raw}, Usage: Usage{
		Input: msg.Usage.InputTokens, Output: msg.Usage.OutputTokens,
		CacheRead: msg.Usage.CacheReadInputTokens, CacheWrite: msg.Usage.CacheCreationInputTokens,
	}}
	var text, thinking []string
	for _, b := range msg.Content {
		switch v := b.AsAny().(type) {
		case anthropic.BetaTextBlock:
			text = append(text, v.Text)
		case anthropic.BetaThinkingBlock:
			if v.Thinking != "" {
				thinking = append(thinking, v.Thinking)
			}
		case anthropic.BetaToolUseBlock:
			out.Message.Calls = append(out.Message.Calls, Call{ID: v.ID, Name: v.Name, Input: json.RawMessage(v.JSON.Input.Raw())})
		}
	}
	out.Message.Text = strings.Join(text, "")
	out.Message.Thinking = strings.Join(thinking, "\n\n")
	switch msg.StopReason {
	case anthropic.BetaStopReasonToolUse:
		out.Stop = StopTools
	case anthropic.BetaStopReasonMaxTokens:
		out.Stop = StopMaxTokens
	case anthropic.BetaStopReasonRefusal:
		out.Stop = StopRefusal
	default:
		out.Stop = StopEnd
	}
	return out, nil
}

func apiError(err error) error {
	var e *anthropic.Error
	if errors.As(err, &e) {
		msg := e.Error()
		// The SDK's message quotes the request's URL and body: keep the
		// API's own words.
		var body struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(e.RawJSON()), &body) == nil && body.Error.Message != "" {
			msg = body.Error.Message
		}
		return &Error{Status: e.StatusCode, Message: msg}
	}
	return err
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
