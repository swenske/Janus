package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// The bridge: a line in, a POST with the token and (after initialize)
// the agreed version; JSON and event-stream answers out as lines; a
// notification's 202 nothing; a refusal the request's JSON-RPC error.
func TestMCPBridge(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &m)
		mu.Lock()
		seen = append(seen, m.Method+" "+r.Header.Get("Authorization")+" "+r.Header.Get("MCP-Protocol-Version"))
		mu.Unlock()
		switch m.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "{\n \"jsonrpc\": \"2.0\", \"id\": 1,\n \"result\": {\"protocolVersion\": \"2025-06-18\"}}")
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\n")
			_, _ = io.WriteString(w, "data: \"result\":{\"tools\":[]}}\n\n")
		default:
			http.Error(w, `{"error":"MCP clients are turned off on this Controller"}`, http.StatusForbidden)
		}
	}))
	defer srv.Close()
	var out bytes.Buffer
	b := &mcpBridge{url: srv.URL, token: "janus_x_y", client: srv.Client(), out: &out}
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		``,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":"three","method":"tools/call"}`,
	}, "\n")
	if err := b.run(strings.NewReader(in)); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	got := map[string]string{}
	for _, l := range lines {
		var m struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("not a JSON line: %q", l)
		}
		got[string(m.ID)] = l
	}
	if len(lines) != 3 || !strings.Contains(got["1"], `"protocolVersion":"2025-06-18"`) || got["2"] != `{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}` ||
		!strings.Contains(got[`"three"`], `"error":{"code":-32000,"message":"the Controller answered 403 Forbidden: MCP clients are turned off on this Controller"}`) {
		t.Fatalf("answers:\n%s", out.String())
	}
	mu.Lock()
	defer mu.Unlock()
	for _, s := range seen {
		if !strings.Contains(s, "Bearer janus_x_y") {
			t.Errorf("no token: %s", s)
		}
		if !strings.HasPrefix(s, "initialize") && !strings.HasSuffix(s, " 2025-06-18") {
			t.Errorf("no version after initialize: %s", s)
		}
	}
}

// The context as an MCP client's configuration gives it, after the
// command (lab campaign 99: the guide's Claude Desktop configuration
// was refused, "flag provided but not defined: -context"), or before
// it as a global flag.
func TestMCPContext(t *testing.T) {
	for _, c := range []struct {
		global string
		args   []string
		want   string
	}{
		{"", []string{"-context", "prod"}, "prod"},
		{"", []string{"-context=prod"}, "prod"},
		{"lab", nil, "lab"},
		{"lab", []string{"-context", "prod"}, "prod"},
		{"", nil, ""},
	} {
		got, err := mcpContext(c.global, c.args)
		if err != nil || got != c.want {
			t.Errorf("mcpContext(%q, %q) = %q, %v; want %q", c.global, c.args, got, err, c.want)
		}
	}
	if _, err := mcpContext("", []string{"extra"}); err == nil {
		t.Error("an argument was accepted")
	}
}
