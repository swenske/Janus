package provider

import (
	"fmt"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestTextCalls(t *testing.T) {
	offered := []Tool{{Name: "docs_search"}, {Name: "node_version"}}
	for _, c := range []struct {
		name, text, call, input, rest string
	}{
		{"qwen3 on LM Studio", "<function-call>\n{\"name\": \"docs_search\", \"arguments\": {\"query\": \"pre-release\", \"source\": \"janus\"}}\n</function-call>",
			"docs_search", `{"query": "pre-release", "source": "janus"}`, ""},
		{"Hermes' tag, text around", "Let me check.\n<tool_call>{\"name\":\"node_version\",\"arguments\":{\"node\":\"edge-1\"}}</tool_call>",
			"node_version", `{"node":"edge-1"}`, "Let me check."},
		{"arguments as a string", `<function_call>{"name":"node_version","arguments":"{\"node\":\"edge-2\"}"}</function_call>`,
			"node_version", `{"node":"edge-2"}`, ""},
		{"parameters, in a code block", "<tool_call>\n```json\n{\"name\":\"node_version\",\"parameters\":{\"node\":\"edge-3\"}}\n```\n</tool_call>",
			"node_version", `{"node":"edge-3"}`, ""},
		{"the whole answer one call", "```json\n{\"name\": \"docs_search\", \"arguments\": {\"query\": \"rescue\"}}\n```",
			"docs_search", `{"query": "rescue"}`, ""},
		{"no arguments", `<tool_call>{"name":"docs_search"}</tool_call>`, "docs_search", `{}`, ""},
	} {
		calls, rest := TextCalls(c.text, offered)
		if len(calls) != 1 || calls[0].Name != c.call || string(calls[0].Input) != c.input || rest != c.rest {
			t.Errorf("%s: %+v %q", c.name, calls, rest)
		}
	}
	for name, text := range map[string]string{
		"a tool not offered":          `<tool_call>{"name":"node_reboot","arguments":{"node":"edge-1"}}</tool_call>`,
		"an example in an answer":     "The call would be `{\"name\": \"docs_search\"}` and more text.",
		"a JSON answer, not a call":   `{"node": "edge-1", "version": "v1"}`,
		"arguments not an object":     `<tool_call>{"name":"docs_search","arguments":[1]}</tool_call>`,
		"plain text":                  "edge-1 runs v2026.12.15.",
		"two objects in one tag":      `<tool_call>{"name":"docs_search"}{"name":"node_version"}</tool_call>`,
		"a Python-like call in prose": "propose_sysctl(node=\"edge-1\")",
	} {
		if calls, rest := TextCalls(text, offered); len(calls) != 0 || rest != text {
			t.Errorf("%s: %+v %q", name, calls, rest)
		}
	}
	if calls, _ := TextCalls(`<tool_call>{"name":"docs_search"}</tool_call>`, nil); len(calls) != 0 {
		t.Error("a call without tools offered")
	}
}

// The OpenAI-compatible connector turns a call written as text into a
// call - replayed as one - and sends the turn's tool choice.
func TestOpenAITextCallAndChoice(t *testing.T) {
	const stream = `data: {"model":"qwen","choices":[{"delta":{"content":"<function-call>{\"name\": \"node_version\", "}}]}

data: {"choices":[{"delta":{"content":"\"arguments\": {\"node\": \"lb-1\"}}</function-call>"},"finish_reason":"stop"}]}

data: [DONE]

`
	var got [][]byte
	srv := serve(t, stream, &got, nil)
	p, _ := New(Config{Kind: OpenAI, BaseURL: srv.URL + "/v1", Model: "m"})
	req := toolReq
	req.Choice = ChoiceTool
	ans, err := p.Stream(context.Background(), req, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if ans.Stop != StopTools || len(ans.Message.Calls) != 1 || ans.Message.Calls[0].Name != "node_version" || ans.Message.Text != "" {
		t.Fatalf("%+v", ans)
	}
	if !strings.Contains(string(got[0]), `"tool_choice":"required"`) {
		t.Errorf("no tool choice: %s", got[0])
	}
	var am oaMessage
	if err := json.Unmarshal(ans.Message.Raw, &am); err != nil || len(am.ToolCalls) != 1 || am.Content != nil {
		t.Errorf("replayed as %s", ans.Message.Raw)
	}
	// Told to answer: the text stays text, no tool_choice "required".
	req.Choice = ChoiceNone
	ans, err = p.Stream(context.Background(), req, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if ans.Stop != StopEnd || len(ans.Message.Calls) != 0 || !strings.Contains(string(got[1]), `"tool_choice":"none"`) {
		t.Errorf("%+v %s", ans, got[1])
	}
	// The model's choice: no tool_choice sent.
	req.Choice = ChoiceAuto
	if _, err := p.Stream(context.Background(), req, func(Event) {}); err != nil || strings.Contains(string(got[2]), "tool_choice") {
		t.Errorf("%v %s", err, got[2])
	}
}

func TestGeminiChoice(t *testing.T) {
	for choice, want := range map[Choice]string{ChoiceTool: `"mode":"ANY"`, ChoiceNone: `"mode":"NONE"`, ChoiceAuto: ""} {
		var got [][]byte
		srv := serve(t, geminiSSE, &got, nil)
		p, _ := New(Config{Kind: Gemini, BaseURL: srv.URL, APIKey: "k", Model: "gemini-x"})
		req := toolReq
		req.Choice = choice
		if _, err := p.Stream(context.Background(), req, func(Event) {}); err != nil {
			t.Fatal(err)
		}
		if body := string(got[0]); (want == "" && strings.Contains(body, "toolConfig")) || (want != "" && !strings.Contains(body, want)) {
			t.Errorf("%q: %s", choice, body)
		}
	}
}

func TestOpenAIForcedCallsEnd(t *testing.T) {
	// Made to call a tool, the model calls the same one again and again
	// (llama.cpp's grammar with qwen3): the first is kept, the rest of
	// the stream isn't read.
	call := func(i int, name, args string) string {
		return fmt.Sprintf(`data: {"choices":[{"delta":{"tool_calls":[{"index":%d,"id":"c%d","function":{"name":%q,"arguments":%q}}]}}]}`+"\n\n", i, i, name, args)
	}
	stream := call(0, "docs_search", `{"query":"ports"}`) + call(1, "janus_releases", `{}`) + call(2, "docs_search", `{"query":"ports"}`) +
		call(3, "docs_search", `{"query":"ports"}`) + "data: [DONE]\n\n"
	var got [][]byte
	srv := serve(t, stream, &got, nil)
	p, _ := New(Config{Kind: OpenAI, BaseURL: srv.URL + "/v1", Model: "m"})
	req := toolReq
	req.Choice = ChoiceTool
	var events []string
	ans, err := p.Stream(context.Background(), req, func(e Event) {
		if e.Kind == EventCall {
			events = append(events, e.Text)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if ans.Stop != StopTools || len(ans.Message.Calls) != 2 || ans.Message.Calls[0].Name != "docs_search" || ans.Message.Calls[1].Name != "janus_releases" {
		t.Fatalf("%+v", ans.Message.Calls)
	}
	if len(events) != 2 {
		t.Errorf("call events %q", events)
	}
	// Free to call: every call is the model's.
	req.Choice = ChoiceAuto
	ans, err = p.Stream(context.Background(), req, func(Event) {})
	if err != nil || len(ans.Message.Calls) != 4 {
		t.Errorf("%v %+v", err, ans.Message.Calls)
	}
}
