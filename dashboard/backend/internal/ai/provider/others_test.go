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

func serve(t *testing.T, stream string, got *[][]byte, check func(*http.Request)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if check != nil {
			check(r)
		}
		b, _ := io.ReadAll(r.Body)
		*got = append(*got, b)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
	}))
	t.Cleanup(srv.Close)
	return srv
}

var toolReq = Request{
	System:   "sys",
	Tools:    []Tool{{Name: "node_version", Description: "d", Schema: json.RawMessage(`{"type":"object","properties":{"node":{"type":"string"}},"required":["node"],"additionalProperties":false}`)}},
	Messages: []Message{{Role: User, Text: "version of lb-1?", Context: "Role: admin."}},
}

// OpenAI's way: arguments streamed as string pieces, usage last.
const openaiSSE = `data: {"model":"gpt-x","choices":[{"delta":{"role":"assistant","content":"Checking."}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_abc","type":"function","function":{"name":"node_version","arguments":""}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"node\":"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"lb-1\"}"}}]}}]}

data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":500,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":300}}}

data: [DONE]

`

// Ollama's way: a whole call in one chunk, its arguments an object, no
// id, reasoning in "reasoning".
const ollamaSSE = `data: {"model":"qwen3","choices":[{"delta":{"reasoning":"The user wants a version."}}]}

data: {"model":"qwen3","choices":[{"delta":{"tool_calls":[{"function":{"name":"node_version","arguments":{"node":"lb-1"}}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`

func TestOpenAI(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "env-key")
	t.Setenv("OPENAI_BASE_URL", "http://127.0.0.1:1")
	for name, stream := range map[string]string{"openai": openaiSSE, "ollama": ollamaSSE} {
		var got [][]byte
		srv := serve(t, stream, &got, func(r *http.Request) {
			if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer k" {
				t.Errorf("%s: %s %q", name, r.URL.Path, r.Header.Get("Authorization"))
			}
		})
		p, _ := New(Config{Kind: OpenAI, BaseURL: srv.URL + "/v1/", APIKey: "k", Model: "m"})
		ans, err := p.Stream(context.Background(), toolReq, func(Event) {})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if ans.Stop != StopTools || len(ans.Message.Calls) != 1 || ans.Message.Calls[0].Name != "node_version" {
			t.Fatalf("%s: %+v", name, ans)
		}
		var in struct{ Node string }
		if err := json.Unmarshal(ans.Message.Calls[0].Input, &in); err != nil || in.Node != "lb-1" {
			t.Errorf("%s: input %s", name, ans.Message.Calls[0].Input)
		}
		if !strings.Contains(string(got[0]), "controller_context") || !strings.Contains(string(got[0]), `"role":"system","content":"sys"`) {
			t.Errorf("%s: request %s", name, got[0])
		}
		// replay + the result
		req := toolReq
		req.Messages = append(append([]Message{}, toolReq.Messages...), ans.Message,
			Message{Role: User, Results: []Result{{CallID: ans.Message.Calls[0].ID, Name: "node_version", Content: "v2026.12.09"}}})
		if _, err := p.Stream(context.Background(), req, func(Event) {}); err != nil {
			t.Fatal(err)
		}
		second := string(got[1])
		for _, want := range []string{`"role":"tool","content":"v2026.12.09","tool_call_id":"` + ans.Message.Calls[0].ID + `"`, `"arguments":"{\"node\":\"lb-1\"}"`} {
			if !strings.Contains(second, want) {
				t.Errorf("%s: replay lacks %s:\n%s", name, want, second)
			}
		}
		if strings.Contains(second, "reasoning") {
			t.Errorf("%s: reasoning sent back", name)
		}
	}
}

// The connector's effort goes as reasoning_effort - none when unset,
// so a model that doesn't reason isn't refused for it.
func TestOpenAIEffort(t *testing.T) {
	for effort, want := range map[string]string{"": "", "low": `"reasoning_effort":"low"`, "high": `"reasoning_effort":"high"`, "max": `"reasoning_effort":"high"`} {
		var got [][]byte
		srv := serve(t, openaiSSE, &got, nil)
		p, _ := New(Config{Kind: OpenAI, BaseURL: srv.URL + "/v1", Model: "m", Effort: effort})
		if _, err := p.Stream(context.Background(), toolReq, func(Event) {}); err != nil {
			t.Fatal(err)
		}
		if body := string(got[0]); (want == "" && strings.Contains(body, "reasoning_effort")) || (want != "" && !strings.Contains(body, want)) {
			t.Errorf("effort %q: %s", effort, body)
		}
	}
}

const geminiSSE = `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Looking at lb-1.","thought":true}]}}],"modelVersion":"gemini-x"}

data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"node_version","args":{"node":"lb-1"}},"thoughtSignature":"c2ln"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":400,"candidatesTokenCount":15,"thoughtsTokenCount":30}}

`

func TestGemini(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "env-key")
	t.Setenv("GOOGLE_API_KEY", "env-key")
	var got [][]byte
	srv := serve(t, geminiSSE, &got, func(r *http.Request) {
		if r.URL.Path != "/v1beta/models/gemini-x:streamGenerateContent" || r.URL.Query().Get("alt") != "sse" || r.Header.Get("X-Goog-Api-Key") != "k" {
			t.Errorf("%s %s %q", r.URL.Path, r.URL.RawQuery, r.Header.Get("X-Goog-Api-Key"))
		}
	})
	p, _ := New(Config{Kind: Gemini, BaseURL: srv.URL, APIKey: "k", Model: "gemini-x"})
	ans, err := p.Stream(context.Background(), toolReq, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if ans.Stop != StopTools || len(ans.Message.Calls) != 1 || ans.Message.Thinking != "Looking at lb-1." || ans.Usage.Output != 45 {
		t.Fatalf("%+v", ans)
	}
	req := toolReq
	req.Messages = append(append([]Message{}, toolReq.Messages...), ans.Message,
		Message{Role: User, Results: []Result{{CallID: ans.Message.Calls[0].ID, Name: "node_version", Content: "v1"}}})
	if _, err := p.Stream(context.Background(), req, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	second := string(got[1])
	for _, want := range []string{`"thoughtSignature":"c2ln"`, `"functionResponse":{"name":"node_version","response":{"content":"v1"}}`, `"parametersJsonSchema"`} {
		if !strings.Contains(second, want) {
			t.Errorf("replay lacks %s:\n%s", want, second)
		}
	}
}

func TestProviderErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"model 'llama9' not found"}`)
	}))
	defer srv.Close()
	p, _ := New(Config{Kind: OpenAI, BaseURL: srv.URL, Model: "llama9"})
	_, err := p.Stream(context.Background(), toolReq, func(Event) {})
	if e, ok := err.(*Error); !ok || e.Status != 404 || e.Message != "model 'llama9' not found" {
		t.Fatalf("%v", err)
	}
}
