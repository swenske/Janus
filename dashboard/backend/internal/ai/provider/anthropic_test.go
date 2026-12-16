package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A recorded stream's shape: thinking (signed), text, a tool call.
const anthropicSSE = `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1200,"output_tokens":1,"cache_read_input_tokens":1000,"cache_creation_input_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Check the backends first."}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2lnbmF0dXJl"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Let me look at "}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"the backends."}}

event: content_block_stop
data: {"type":"content_block_stop","index":1}

event: content_block_start
data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"haproxy_backends","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"node\": \"ed"}}

event: content_block_delta
data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"ge-1\"}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":2}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":80}}

event: message_stop
data: {"type":"message_stop"}

`

func TestAnthropicStreamAndReplay(t *testing.T) {
	// Whatever the environment says, the settings win.
	t.Setenv("ANTHROPIC_API_KEY", "env-key")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "env-token")
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:1")
	t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "X-Leak: yes")
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The SDK sends a key as a bearer token.
		if r.Header.Get("Authorization") != "Bearer settings-key" || r.Header.Get("X-Leak") != "" {
			t.Errorf("headers: key %q auth %q leak %q", r.Header.Get("X-Api-Key"), r.Header.Get("Authorization"), r.Header.Get("X-Leak"))
		}
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, b)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, anthropicSSE)
	}))
	defer srv.Close()
	p, err := New(Config{Kind: Anthropic, BaseURL: srv.URL, APIKey: "settings-key", Fallbacks: true})
	if err != nil {
		t.Fatal(err)
	}
	var texts, thinking, calls []string
	req := Request{
		System:   "You are Janus's assistant.",
		Tools:    []Tool{{Name: "haproxy_backends", Description: "Backends.", Schema: json.RawMessage(`{"type":"object","properties":{"node":{"type":"string"}},"required":["node"],"additionalProperties":false}`)}},
		Messages: []Message{{Role: User, Text: "Why is edge-1 slow?", Context: "Role: reader. Page: overview."}},
	}
	ans, err := p.Stream(context.Background(), req, func(e Event) {
		switch e.Kind {
		case EventText:
			texts = append(texts, e.Text)
		case EventThinking:
			thinking = append(thinking, e.Text)
		case EventCall:
			calls = append(calls, e.Text)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(texts, "") != "Let me look at the backends." || len(thinking) != 1 || len(calls) != 1 {
		t.Errorf("events: %q %q %q", texts, thinking, calls)
	}
	if ans.Stop != StopTools || len(ans.Message.Calls) != 1 || string(ans.Message.Calls[0].Input) != `{"node": "edge-1"}` {
		t.Errorf("answer: %+v", ans)
	}
	if ans.Usage.Input != 1200 || ans.Usage.Output != 80 || ans.Usage.CacheRead != 1000 || ans.Model != "claude-opus-5-5" {
		t.Errorf("usage %+v model %s", ans.Usage, ans.Model)
	}
	first := string(bodies[0])
	for _, want := range []string{`"type":"adaptive"`, `"effort":"medium"`, `"fallbacks":"default"`, `"eager_input_streaming":true`, `"role":"system"`, `Role: reader`, `"additionalProperties":false`} {
		if !strings.Contains(first, want) {
			t.Errorf("request lacks %s:\n%s", want, first)
		}
	}

	// The next turn replays the answer as it came: thinking and its
	// signature, text, the call.
	req.Messages = append(req.Messages, ans.Message, Message{Role: User, Results: []Result{{CallID: "toolu_1", Name: "haproxy_backends", Content: "be_app: 2/3 UP"}}})
	if _, err := p.Stream(context.Background(), req, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Messages []struct {
			Role    string            `json:"role"`
			Content []json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(bodies[1], &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.Messages) != 4 || sent.Messages[2].Role != "assistant" {
		t.Fatalf("messages: %s", bodies[1])
	}
	replayed := string(bodies[1])
	for _, want := range []string{`"signature":"c2lnbmF0dXJl"`, `"thinking":"Check the backends first."`, `"id":"toolu_1"`, `"tool_use_id":"toolu_1"`, `be_app: 2/3 UP`} {
		if !strings.Contains(replayed, want) {
			t.Errorf("replay lacks %s", want)
		}
	}
}

func TestAnthropicErrorKeepsTheAPIsWords(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
	}))
	defer srv.Close()
	p, _ := New(Config{Kind: Anthropic, BaseURL: srv.URL, APIKey: "bad"})
	_, err := p.Stream(context.Background(), Request{Messages: []Message{{Role: User, Text: "hi"}}}, func(Event) {})
	e, ok := err.(*Error)
	if !ok || e.Status != 401 || e.Message != "invalid x-api-key" {
		t.Fatalf("%T %v", err, err)
	}
}

// Claude's thinking takes tool_choice auto or none: a forced call is
// left out, "none" goes as it is.
func TestAnthropicChoice(t *testing.T) {
	pv, err := newAnthropic(Config{APIKey: "k", Model: "claude-x", MaxTokens: 100})
	if err != nil {
		t.Fatal(err)
	}
	a := pv.(*anthropicProvider)
	for choice, want := range map[Choice]string{ChoiceTool: "", ChoiceAuto: "", ChoiceNone: `"tool_choice":{"type":"none"}`} {
		req := toolReq
		req.Choice = choice
		p, err := a.params(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(p)
		if body := string(b); (want == "" && strings.Contains(body, "tool_choice")) || (want != "" && !strings.Contains(body, want)) {
			t.Errorf("%q: %s", choice, body)
		}
	}
}
