package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// DefaultOpenAIURL is the OpenAI API's.
const DefaultOpenAIURL = "https://api.openai.com/v1"

type openAI struct{ c Config }

func newOpenAI(c Config) (Provider, error) {
	if c.BaseURL == "" {
		c.BaseURL = DefaultOpenAIURL
	}
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
	return &openAI{c: c}, nil
}

func (o *openAI) headers() map[string]string {
	h := map[string]string{}
	if o.c.APIKey != "" {
		h["Authorization"] = "Bearer " + o.c.APIKey
		if u, err := url.Parse(o.c.BaseURL); err == nil && strings.HasSuffix(u.Hostname(), ".azure.com") {
			h["api-key"] = o.c.APIKey
		}
	}
	return h
}

func (o *openAI) Models(ctx context.Context) ([]string, error) {
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := get(ctx, o.c.HTTP, o.c.BaseURL+"/models", o.headers(), &out); err != nil {
		return nil, err
	}
	var ids []string
	for _, m := range out.Data {
		ids = append(ids, m.ID)
	}
	sort.Strings(ids)
	return ids, nil
}

type oaMessage struct {
	Role       string       `json:"role"`
	Content    *string      `json:"content"`
	ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
}

type oaToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string          `json:"name,omitempty"`
		Arguments json.RawMessage `json:"arguments,omitempty"`
	} `json:"function"`
}

func str(s string) *string { return &s }

func (o *openAI) Stream(ctx context.Context, r Request, on func(Event)) (Answer, error) {
	if o.c.Model == "" {
		return Answer{}, errors.New("openai: no model chosen")
	}
	msgs := []oaMessage{{Role: "system", Content: str(r.System)}}
	for _, m := range r.Messages {
		switch m.Role {
		case User:
			for _, res := range m.Results {
				c := res.Content
				if res.IsError {
					c = "Error: " + c
				}
				msgs = append(msgs, oaMessage{Role: "tool", ToolCallID: res.CallID, Content: str(or(c, "(empty)"))})
			}
			if m.Text != "" || m.Context != "" {
				msgs = append(msgs, oaMessage{Role: "user", Content: str(withContext(m))})
			}
		case Assistant:
			var am oaMessage
			if err := json.Unmarshal(m.Raw, &am); err != nil {
				return Answer{}, fmt.Errorf("a stored answer: %w", err)
			}
			msgs = append(msgs, am)
		}
	}
	type fn struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	}
	type tool struct {
		Type     string `json:"type"`
		Function fn     `json:"function"`
	}
	var tools []tool
	for _, t := range r.Tools {
		tools = append(tools, tool{"function", fn{t.Name, t.Description, t.Schema}})
	}
	body := map[string]any{
		"model": o.c.Model, "stream": true, "messages": msgs,
		"stream_options": map[string]bool{"include_usage": true},
	}
	if len(tools) > 0 {
		body["tools"] = tools
		if r.Choice != ChoiceAuto {
			body["tool_choice"] = string(r.Choice)
		}
	}
	if e := reasoningEffort(o.c.Effort); e != "" {
		body["reasoning_effort"] = e
	}
	resp, err := post(ctx, o.c.HTTP, o.c.BaseURL+"/chat/completions", o.headers(), body)
	if err != nil {
		return Answer{}, err
	}
	defer resp.Body.Close()

	var (
		text, thinking strings.Builder
		calls          []*oaToolCall
		finish         string
		usage          Usage
		model          string
	)
	err = events(resp.Body, func(data []byte) error {
		var ch struct {
			Model   string `json:"model"`
			Choices []struct {
				Delta struct {
					Content          *string      `json:"content"`
					ReasoningContent *string      `json:"reasoning_content"` // DeepSeek, vLLM
					Reasoning        *string      `json:"reasoning"`         // Ollama, OpenRouter
					ToolCalls        []oaToolCall `json:"tool_calls"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Usage *struct {
				Prompt     int64 `json:"prompt_tokens"`
				Completion int64 `json:"completion_tokens"`
				Details    struct {
					Cached int64 `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
			Error json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(data, &ch); err != nil {
			return fmt.Errorf("a stream chunk: %w", err)
		}
		if len(ch.Error) > 0 {
			return &Error{Message: errorMessage(append(append([]byte(`{"error":`), ch.Error...), '}'))}
		}
		if ch.Model != "" {
			model = ch.Model
		}
		if ch.Usage != nil {
			usage = Usage{Input: ch.Usage.Prompt, Output: ch.Usage.Completion, CacheRead: ch.Usage.Details.Cached}
		}
		for _, c := range ch.Choices {
			d := c.Delta
			if d.Content != nil && *d.Content != "" {
				text.WriteString(*d.Content)
				on(Event{Kind: EventText, Text: *d.Content})
			}
			for _, rs := range []*string{d.ReasoningContent, d.Reasoning} {
				if rs != nil && *rs != "" {
					thinking.WriteString(*rs)
					on(Event{Kind: EventThinking, Text: *rs})
				}
			}
			for _, tc := range d.ToolCalls {
				i := len(calls)
				if tc.Index != nil {
					i = *tc.Index
				} else if tc.ID == "" && len(calls) > 0 {
					i = len(calls) - 1 // a fragment of the last call
				}
				for len(calls) <= i {
					calls = append(calls, &oaToolCall{Type: "function"})
				}
				cur := calls[i]
				if tc.ID != "" {
					cur.ID = tc.ID
				}
				if tc.Function.Name != "" {
					cur.Function.Name += tc.Function.Name
					if r.Choice == ChoiceTool && callsAgain(calls, i) {
						calls = calls[:i]
						return errEnoughCalls
					}
					on(Event{Kind: EventCall, Text: cur.Function.Name})
				}
				cur.Function.Arguments = appendArgs(cur.Function.Arguments, tc.Function.Arguments)
			}
			if c.FinishReason != nil && *c.FinishReason != "" {
				finish = *c.FinishReason
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errEnoughCalls) {
		return Answer{}, err
	}

	answer := text.String()
	if len(calls) == 0 && r.Choice != ChoiceNone {
		// A call the model wrote as text that its server didn't take
		// for one (LM Studio with qwen3: <function-call>{...}).
		var found []Call
		if found, answer = TextCalls(answer, r.Tools); len(found) > 0 {
			for i, c := range found {
				calls = append(calls, &oaToolCall{ID: fmt.Sprintf("text_call_%d", i), Type: "function"})
				calls[i].Function.Name, calls[i].Function.Arguments = c.Name, c.Input
			}
		}
	}
	am := oaMessage{Role: "assistant"}
	if answer != "" || len(calls) == 0 {
		am.Content = str(answer)
	}
	ans := Answer{Model: or(model, o.c.Model), Usage: usage, Stop: StopEnd}
	for i, c := range calls {
		if c.ID == "" {
			c.ID = fmt.Sprintf("call_%d", i) // Ollama and llama.cpp may give none
		}
		args := argsString(c.Function.Arguments)
		raw, _ := json.Marshal(args)
		am.ToolCalls = append(am.ToolCalls, oaToolCall{ID: c.ID, Type: "function", Function: struct {
			Name      string          `json:"name,omitempty"`
			Arguments json.RawMessage `json:"arguments,omitempty"`
		}{c.Function.Name, raw}})
		ans.Message.Calls = append(ans.Message.Calls, Call{ID: c.ID, Name: c.Function.Name, Input: json.RawMessage(or(args, "{}"))})
	}
	ans.Message.Role, ans.Message.Text, ans.Message.Thinking = Assistant, answer, thinking.String()
	ans.Message.Raw, _ = json.Marshal(am)
	switch {
	case len(calls) > 0:
		ans.Stop = StopTools
	case finish == "length":
		ans.Stop = StopMaxTokens
	case finish == "content_filter":
		ans.Stop = StopRefusal
	}
	return ans, nil
}

// errEnoughCalls ends the reading of an answer made to call a tool
// once it starts a call again: under tool_choice "required", llama.cpp's
// grammar never let qwen3-30b end its turn - it wrote the same call a
// hundred times, until its limit, parallel_tool_calls false or not.
// The calls before are kept; closing the stream stops the server.
var errEnoughCalls = errors.New("enough calls")

// maxForcedCalls is how many calls an answer made to call a tool may
// make.
const maxForcedCalls = 4

// callsAgain says whether calls[i], whose name just came, repeats an
// earlier call's tool or goes past maxForcedCalls.
func callsAgain(calls []*oaToolCall, i int) bool {
	if i >= maxForcedCalls {
		return true
	}
	for _, c := range calls[:i] {
		if c.Function.Name == calls[i].Function.Name {
			return true
		}
	}
	return false
}

// reasoningEffort is the reasoning_effort an OpenAI-compatible server
// takes for a connector's effort: low, medium and high as they are, the
// levels above high as high (the ones the servers all know); "" none.
func reasoningEffort(e string) string {
	switch e {
	case "low", "medium", "high":
		return e
	case "xhigh", "max":
		return "high"
	}
	return ""
}

// appendArgs adds a fragment of a call's arguments: a JSON string
// (streamed in pieces, OpenAI's way) or an object (some local servers).
func appendArgs(cur, frag json.RawMessage) json.RawMessage {
	if len(frag) == 0 || string(frag) == "null" {
		return cur
	}
	var s string
	if json.Unmarshal(frag, &s) == nil {
		var prev string
		_ = json.Unmarshal(cur, &prev)
		b, _ := json.Marshal(prev + s)
		return b
	}
	return frag // a whole object
}

// argsString is the arguments as the JSON text of an object.
func argsString(a json.RawMessage) string {
	var s string
	if json.Unmarshal(a, &s) == nil {
		return s
	}
	return string(a)
}
