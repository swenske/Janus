package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/auth"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
)

// aiSealer binds the purpose, like the master key.
type aiSealer struct{}

func (aiSealer) Seal(p []byte, purpose string) ([]byte, error) {
	return append([]byte(purpose+"|"), p...), nil
}

func (aiSealer) Open(b []byte, purpose string) ([]byte, error) {
	if !bytes.HasPrefix(b, []byte(purpose+"|")) {
		return nil, errors.New("does not open")
	}
	return b[len(purpose)+1:], nil
}

func newAIApp(t *testing.T) *authApp {
	t.Helper()
	a := newAuthApp(t)
	a.dataDir = t.TempDir()
	if err := a.startAI(aiSealer{}, false, true); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAIRoutesNeedTheirRole(t *testing.T) {
	a := newAIApp(t)
	root, olga, rita := a.login(t, "root", "root-password"), a.login(t, "olga", "olga-password"), a.login(t, "rita", "rita-password")
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/ai/settings"}, {"PUT", "/api/ai/settings"}, {"POST", "/api/ai/connectors/test"},
	} {
		if code, _ := a.req(t, tc.method, tc.path, "", nil); code != http.StatusUnauthorized {
			t.Errorf("%s %s with nothing: %d", tc.method, tc.path, code)
		}
		if code, _ := a.req(t, tc.method, tc.path, olga, nil); code != http.StatusForbidden {
			t.Errorf("%s %s as an operator: %d", tc.method, tc.path, code)
		}
	}
	for _, path := range []string{"/api/ai/status", "/api/ai/conversations", "/api/ai/conversations/0123456789abcdef01234567", "/api/ai/proposals", "/api/ai/proposals/p0", "/api/ai/captures/0123456789abcdef0123456789abcdef"} {
		if code, _ := a.req(t, "GET", path, "", nil); code != http.StatusUnauthorized {
			t.Errorf("GET %s with nothing: %d", path, code)
		}
	}
	// Off by default: nobody chats.
	if code, body := a.req(t, "POST", "/api/ai/conversations", root, map[string]string{}); code != http.StatusForbidden || !strings.Contains(body, "turned off") {
		t.Errorf("off: %d %s", code, body)
	}
	if code, body := a.req(t, "GET", "/api/ai/status", rita, nil); code != http.StatusOK || !strings.Contains(body, `"allowed":false`) {
		t.Errorf("status: %d %s", code, body)
	}

	// No connector yet: a list the page can add to, never null - "Add a
	// connector" blanked the page (v2026.12.09-2).
	if code, body := a.req(t, "GET", "/api/ai/settings", root, nil); code != http.StatusOK || !strings.Contains(body, `"connectors":[]`) {
		t.Errorf("fresh settings: %d %s", code, body)
	}

	// An admin turns it on for operators and up.
	s := map[string]any{
		"policy":     map[string]any{"enabled": true, "min_role": "operator", "default_connector": "test", "retention_days": 30, "max_tool_calls": 10},
		"connectors": []map[string]any{{"id": "test", "name": "Test", "kind": "fake", "model": "test", "api_key": "sk-ant-api03-thekeythekeythekeythekey"}},
	}
	if code, body := a.req(t, "PUT", "/api/ai/settings", root, s); code != http.StatusOK || strings.Contains(body, "thekey") || !strings.Contains(body, `"has_key":{"test":true}`) {
		t.Fatalf("set: %d %s", code, body)
	}
	if code, body := a.req(t, "GET", "/api/ai/status", rita, nil); !strings.Contains(body, "needs the operator role") {
		t.Errorf("a reader: %d %s", code, body)
	}
	if code, _ := a.req(t, "POST", "/api/ai/conversations", rita, map[string]string{}); code != http.StatusForbidden {
		t.Errorf("a reader started one: %d", code)
	}
	// A token can't chat (the page's only; MCP is for programs).
	code, out := a.req(t, "POST", "/api/tokens", olga, map[string]any{"name": "t"})
	if code >= 300 {
		t.Fatalf("token: %d %s", code, out)
	}
	var tok struct{ Token string }
	_ = json.Unmarshal([]byte(out), &tok)
	if code, _ := a.req(t, "POST", "/api/ai/conversations", "Bearer "+tok.Token, map[string]string{}); code != http.StatusForbidden {
		t.Errorf("a token started one: %d", code)
	}

	// olga asks; the test connector lists the fleet, then answers.
	code, out = a.req(t, "POST", "/api/ai/conversations", olga, map[string]string{})
	var conv struct {
		ID   string `json:"id"`
		Host string `json:"host"`
	}
	if err := json.Unmarshal([]byte(out), &conv); code != http.StatusCreated || err != nil || conv.ID == "" {
		t.Fatalf("create: %d %s", code, out)
	}
	path := "/api/ai/conversations/" + conv.ID
	if code, body := a.req(t, "POST", path+"/messages", olga, map[string]string{"text": "What runs here?", "page": "#/nodes"}); code != http.StatusAccepted {
		t.Fatalf("ask: %d %s", code, body)
	}
	_, events := a.req(t, "GET", path+"/events?since=0", olga, nil)
	if !strings.Contains(events, "event: tool") || !strings.Contains(events, "event: end") || !strings.Contains(events, `"type":"done"`) {
		t.Errorf("events:\n%s", events)
	}
	_, body := a.req(t, "GET", path, olga, nil)
	var got struct {
		Entries []struct{ Kind, Text, Tool string }
		Running bool
	}
	_ = json.Unmarshal([]byte(body), &got)
	if len(got.Entries) != 5 || got.Entries[1].Kind != "identity" || got.Entries[3].Tool != "fleet_nodes" || !strings.Contains(got.Entries[4].Text, "test connector") || got.Running {
		t.Errorf("conversation: %s", body)
	}
	// Only its author sees it.
	if code, _ := a.req(t, "GET", path, root, nil); code != http.StatusNotFound {
		t.Errorf("root read olga's: %d", code)
	}
	if _, l := a.req(t, "GET", "/api/ai/conversations", olga, nil); !strings.Contains(l, "What runs here?") {
		t.Errorf("list: %s", l)
	}
	// Never in a backup.
	dir := filepath.Join(a.dataDir, "ai", "conversations")
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Fatalf("conversations on disk: %d", len(ents))
	}
	info, _ := os.Stat(dir)
	if !backupSkipped("ai/conversations", fakeDirEntry{info}) {
		t.Error("a backup would take the conversations")
	}
	if !backupSkipped("ai/captures", fakeDirEntry{info}) {
		t.Error("a backup would take the packet captures")
	}
	// An account deleted takes its conversations.
	if code, _ := a.req(t, "DELETE", "/api/users/olga", root, nil); code != http.StatusNoContent {
		t.Fatalf("delete olga: %d", code)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Error("olga's conversations stayed")
	}
}

type fakeDirEntry struct{ os.FileInfo }

func (f fakeDirEntry) Type() os.FileMode          { return f.Mode().Type() }
func (f fakeDirEntry) Info() (os.FileInfo, error) { return f.FileInfo, nil }

func TestAIOffByEnvironment(t *testing.T) {
	a := newAuthApp(t)
	a.dataDir = t.TempDir()
	if err := a.startAI(aiSealer{}, true, true); err != nil {
		t.Fatal(err)
	}
	root := a.login(t, "root", "root-password")
	s := map[string]any{
		"policy":     map[string]any{"enabled": true, "min_role": "reader", "default_connector": "test", "retention_days": 30, "max_tool_calls": 10},
		"connectors": []map[string]any{{"id": "test", "name": "Test", "kind": "fake", "model": "test"}},
	}
	if code, body := a.req(t, "PUT", "/api/ai/settings", root, s); code != http.StatusConflict || !strings.Contains(body, "JANUS_CONTROLLER_AI=off") {
		t.Errorf("locked: %d %s", code, body)
	}
}

// A proposal is decided from its author's session only, once; an
// approval needs the policy and a node the author still sees.
func TestAIProposalDecisions(t *testing.T) {
	a := newAIApp(t)
	root, olga := a.login(t, "root", "root-password"), a.login(t, "olga", "olga-password")
	set := func(proposals bool) {
		s := map[string]any{
			"policy":     map[string]any{"enabled": true, "min_role": "operator", "default_connector": "test", "retention_days": 30, "max_tool_calls": 10, "proposals": proposals},
			"connectors": []map[string]any{{"id": "test", "name": "Test", "kind": "fake", "model": "test"}},
		}
		if code, body := a.req(t, "PUT", "/api/ai/settings", root, s); code != http.StatusOK {
			t.Fatalf("set: %d %s", code, body)
		}
	}
	set(true)
	if code, body := a.req(t, "GET", "/api/ai/status", olga, nil); !strings.Contains(body, `"proposals":true`) {
		t.Fatalf("status: %d %s", code, body)
	}
	open := func() proposals.Proposal {
		return a.ai.agent.Board.Open("olga", proposals.Proposal{Kind: "server_state", Node: "gone", NodeName: "gone"},
			func(context.Context, nodeproxy.User) (string, error) { t.Error("applied"); return "", nil }, func(proposals.Proposal) {})
	}
	p := open()
	path := "/api/ai/proposals/" + p.ID
	if code, _ := a.req(t, "POST", path+"/approve", "", nil); code != http.StatusUnauthorized {
		t.Errorf("approved with nothing: %d", code)
	}
	if code, _ := a.req(t, "POST", path+"/approve", root, nil); code != http.StatusNotFound {
		t.Errorf("approved by someone else: %d", code)
	}
	if code, body := a.req(t, "POST", path+"/approve", olga, nil); code != http.StatusForbidden || !strings.Contains(body, "no longer see") {
		t.Errorf("approved on a node olga doesn't see: %d %s", code, body)
	}
	set(false)
	if code, body := a.req(t, "POST", path+"/approve", olga, nil); code != http.StatusForbidden || !strings.Contains(body, "turned off") {
		t.Errorf("approved with the policy off: %d %s", code, body)
	}
	if code, body := a.req(t, "POST", path+"/reject", olga, nil); code != http.StatusOK || !strings.Contains(body, `"state":"rejected"`) {
		t.Errorf("rejected: %d %s", code, body)
	}
	if code, _ := a.req(t, "POST", path+"/reject", olga, nil); code != http.StatusConflict {
		t.Errorf("decided twice: %d", code)
	}
	if code, body := a.req(t, "POST", path+"/confirm", olga, nil); code != http.StatusConflict || !strings.Contains(body, "no trial") {
		t.Errorf("confirmed with no trial: %d %s", code, body)
	}
	if code, body := a.req(t, "GET", path, olga, nil); code != http.StatusOK || !strings.Contains(body, `"state":"rejected"`) {
		t.Errorf("read back: %d %s", code, body)
	}
	if code, _ := a.req(t, "GET", path, root, nil); code != http.StatusNotFound {
		t.Errorf("read by someone else: %d", code)
	}
	// A token never decides.
	code, out := a.req(t, "POST", "/api/tokens", olga, map[string]any{"name": "t"})
	if code >= 300 {
		t.Fatalf("token: %d %s", code, out)
	}
	var tok struct{ Token string }
	_ = json.Unmarshal([]byte(out), &tok)
	p = open()
	if code, _ := a.req(t, "POST", "/api/ai/proposals/"+p.ID+"/reject", "Bearer "+tok.Token, nil); code != http.StatusForbidden && code != http.StatusUnauthorized {
		t.Errorf("a token decided: %d", code)
	}
}

// A node the assistant names wrong: the error gives the names to use.
func TestAIUnknownNodeNamesThem(t *testing.T) {
	a := newAIApp(t)
	for _, name := range []string{"edge-2", "edge-1"} {
		if err := a.store.Add(&store.Node{Name: name, Address: "127.0.0.1:1", Fleet: true}); err != nil {
			t.Fatal(err)
		}
	}
	e := &aiEnv{a: a.app, p: principal{User: "admin", Role: auth.Admin, Base: auth.Admin}}
	_, _, err := e.Node("bfe...")
	if err == nil || !strings.Contains(err.Error(), `no node "bfe..." among those you see - give a node's name, copied exactly: edge-1, edge-2`) {
		t.Fatalf("%v", err)
	}
	if _, _, err := e.Change("1b7c7510e.."); err == nil || !strings.Contains(err.Error(), "edge-1, edge-2") {
		t.Fatalf("%v", err)
	}
	// A typo, a lost digit: the error says which it may be.
	for typed, want := range map[string]string{"egde-2": `did you mean edge-2? Call again with "edge-2" now`, "edge-??": "did you mean edge-1 or edge-2?"} {
		if _, _, err := e.Node(typed); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", typed, err)
		}
	}
	// gpt-oss writes a non-breaking hyphen.
	if n, _, err := e.Node("Edge\u20111"); err != nil || n.Name != "edge-1" {
		t.Errorf("Edge\u20111: %v", err)
	}
}

func TestEditDistance(t *testing.T) {
	for _, c := range []struct {
		a, b string
		d    int
	}{{"egde-2", "edge-2", 1}, {"sdlpbub01", "sdlbpub01", 1}, {"edge-1", "edge-1", 0}, {"edge", "edge-12", 3}, {"", "ab", 2}} {
		if got := editDistance(c.a, c.b); got != c.d {
			t.Errorf("%q %q: %d, want %d", c.a, c.b, got, c.d)
		}
	}
}
