package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"

	pb "github.com/swenske/Janus/gen/janus/v1alpha1"

	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
)

// mcpNode is a node's HAProxy: a configuration with a password, a
// server's state set.
type mcpNode struct {
	pb.UnimplementedHAProxyServiceServer
	mu  sync.Mutex
	set []string
}

func (*mcpNode) GetConfig(context.Context, *emptypb.Empty) (*pb.GetConfigResponse, error) {
	return &pb.GetConfigResponse{Config: []byte("global\n    stats socket /run/janus/haproxy-admin.sock\nuserlist ops\n    user admin insecure-password s3cr3t-hunter2\nbackend app\n    server app1 192.0.2.10:8080\n")}, nil
}

func (n *mcpNode) ServerSetState(_ context.Context, r *pb.ServerSetStateRequest) (*emptypb.Empty, error) {
	n.mu.Lock()
	n.set = append(n.set, r.Backend+"/"+r.Server+" "+r.State.String())
	n.mu.Unlock()
	return &emptypb.Empty{}, nil
}

// bearer sends an API token with each request.
type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

func mcpConnect(t *testing.T, url, token string) (*mcp.ClientSession, error) {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	return c.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: url + mcpPath, HTTPClient: &http.Client{Transport: bearer(token)}, MaxRetries: -1}, nil)
}

func text(r *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			b.WriteString(t.Text)
		}
	}
	return b.String()
}

func TestMCP(t *testing.T) {
	a := newAIApp(t)
	srv := httptest.NewServer(a.h)
	t.Cleanup(srv.Close)
	root, olga, rita := a.login(t, "root", "root-password"), a.login(t, "olga", "olga-password"), a.login(t, "rita", "rita-password")

	// A node olga sees and may change, its calls over a fake gRPC.
	fake := &mcpNode{}
	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	pb.RegisterHAProxyServiceServer(gs, fake)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	cc, err := grpc.NewClient("passthrough:///edge",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	node := &store.Node{Name: "edge-1", Address: "127.0.0.1:1", Fleet: true}
	if err := a.store.Add(node); err != nil {
		t.Fatal(err)
	}
	nodeproxy.SetConnForTests(node.ID, cc)
	t.Cleanup(func() { nodeproxy.Forget(node.ID) })

	token := func(cookie string, mcp bool) string {
		code, out := a.req(t, "POST", "/api/tokens", cookie, map[string]any{"name": "claude", "mcp": mcp})
		if code != http.StatusCreated {
			t.Fatalf("token: %d %s", code, out)
		}
		var tok struct {
			Token string
			MCP   bool
		}
		_ = json.Unmarshal([]byte(out), &tok)
		if tok.MCP != mcp {
			t.Fatalf("token's mcp: %s", out)
		}
		return tok.Token
	}
	olgaMCP, olgaPlain, ritaMCP := token(olga, true), token(olga, false), token(rita, true)
	pseudo := false
	set := func(mcpOn, proposals bool) {
		s := map[string]any{
			"policy":     map[string]any{"enabled": false, "min_role": "reader", "default_connector": "test", "retention_days": 30, "max_tool_calls": 10, "proposals": proposals, "pseudonymize": pseudo},
			"connectors": []map[string]any{{"id": "test", "name": "Test", "kind": "fake", "model": "test"}},
			"mcp":        mcpOn,
		}
		if code, body := a.req(t, "PUT", "/api/ai/settings", root, s); code != http.StatusOK {
			t.Fatalf("set: %d %s", code, body)
		}
	}

	// Off by default; a session, a token not made for it, refused; a
	// token made for it works nowhere else.
	init := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}}}
	if code, body := a.req(t, "POST", mcpPath, "Bearer "+olgaMCP, init); code != http.StatusForbidden || !strings.Contains(body, "turned off") {
		t.Errorf("off: %d %s", code, body)
	}
	set(true, true)
	if code, body := a.req(t, "POST", mcpPath, olga, init); code != http.StatusForbidden || !strings.Contains(body, "not a session") {
		t.Errorf("a session: %d %s", code, body)
	}
	if code, body := a.req(t, "POST", mcpPath, "Bearer "+olgaPlain, init); code != http.StatusForbidden || !strings.Contains(body, "made for MCP") {
		t.Errorf("a plain token: %d %s", code, body)
	}
	if code, body := a.req(t, "GET", "/api/nodes", "Bearer "+olgaMCP, nil); code != http.StatusForbidden || !strings.Contains(body, "MCP clients only") {
		t.Errorf("an MCP token elsewhere: %d %s", code, body)
	}
	if code, _ := a.req(t, "POST", mcpPath, "", init); code != http.StatusUnauthorized {
		t.Errorf("nothing: %d", code)
	}

	// The tools: reads for a reader, proposals too for an operator.
	names := func(s *mcp.ClientSession) map[string]bool {
		l, err := s.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, tl := range l.Tools {
			out[tl.Name] = true
		}
		return out
	}
	rs, err := mcpConnect(t, srv.URL, ritaMCP)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if n := names(rs); !n["fleet_nodes"] || !n["haproxy_config"] || n["propose_server_state"] || n["proposal_status"] {
		t.Errorf("a reader's tools: %v", n)
	}
	ops, err := mcpConnect(t, srv.URL, olgaMCP)
	if err != nil {
		t.Fatal(err)
	}
	defer ops.Close()
	if n := names(ops); !n["propose_server_state"] || !n["propose_haproxy_config"] || !n["proposal_status"] || !n["docs_search"] {
		t.Errorf("an operator's tools: %v", n)
	}
	call := func(s *mcp.ClientSession, name string, args map[string]any) (string, bool) {
		t.Helper()
		r, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return text(r), r.IsError
	}

	// A read: as the token's account, the secret removed, audited once
	// for the node - the JSON-RPC requests themselves aren't.
	out, isErr := call(rs, "haproxy_config", map[string]any{"node": "edge-1"})
	if isErr || !strings.Contains(out, "server app1") || strings.Contains(out, "s3cr3t-hunter2") {
		t.Errorf("haproxy_config: %v %s", isErr, out)
	}
	entries, err := a.audit.Recent(100, nil)
	if err != nil {
		t.Fatal(err)
	}
	reads, rpc := 0, 0
	for _, e := range entries {
		if e.Via == "mcp" && strings.HasPrefix(e.Path, mcpPath+"/tools/haproxy_config") && e.Subject != nil && e.Subject.Name == "edge-1" && e.User == "rita" {
			reads++
		}
		if e.Path == mcpPath {
			rpc++
		}
	}
	if reads != 1 || rpc != 0 {
		t.Errorf("audit: %d reads, %d requests: %+v", reads, rpc, entries)
	}
	if out, isErr := call(ops, "docs_search", map[string]any{"query": "timeout http-keep-alive"}); isErr || !strings.Contains(out, "keep-alive") {
		t.Errorf("docs_search: %v %.200s", isErr, out)
	}
	p, err := ops.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: "janus-expert"})
	if err != nil || len(p.Messages) != 1 || !strings.Contains(p.Messages[0].Content.(*mcp.TextContent).Text, "HAProxy") {
		t.Errorf("prompt: %v %+v", err, p)
	}

	// A proposal waits for olga's page; the client asks what became of it.
	out, isErr = call(ops, "propose_server_state", map[string]any{"node": "edge-1", "backend": "app", "server": "app1", "state": "drain", "reason": "maintenance"})
	if isErr || !strings.Contains(out, "Proposed as p") {
		t.Fatalf("propose: %v %s", isErr, out)
	}
	id := strings.Fields(strings.TrimPrefix(out, "Proposed as "))[0]
	id = strings.TrimSuffix(id, ":")
	code, body := a.req(t, "GET", "/api/ai/proposals", olga, nil)
	if code != http.StatusOK || !strings.Contains(body, id) || !strings.Contains(body, `"via":"claude"`) || !strings.Contains(body, `"state":"pending"`) {
		t.Fatalf("listed: %d %s", code, body)
	}
	if code, body := a.req(t, "GET", "/api/ai/proposals", rita, nil); code != http.StatusOK || strings.Contains(body, id) {
		t.Errorf("listed for another: %d %s", code, body)
	}
	if out, _ := call(ops, "proposal_status", map[string]any{"id": id}); !strings.Contains(out, "waiting for the user") {
		t.Errorf("status pending: %s", out)
	}
	// The token can't decide it; olga's page does, once.
	if code, _ := a.req(t, "POST", "/api/ai/proposals/"+id+"/approve", "Bearer "+olgaMCP, nil); code != http.StatusForbidden {
		t.Errorf("approved by the token: %d", code)
	}
	if len(fake.set) != 0 {
		t.Fatalf("applied before a decision: %v", fake.set)
	}
	if code, body := a.req(t, "POST", "/api/ai/proposals/"+id+"/approve", olga, nil); code != http.StatusOK || !strings.Contains(body, `"state":"applied"`) {
		t.Fatalf("approve: %d %s", code, body)
	}
	if len(fake.set) != 1 || fake.set[0] != "app/app1 STATE_DRAIN" {
		t.Errorf("applied: %v", fake.set)
	}
	if out, _ := call(ops, "proposal_status", map[string]any{"id": id}); !strings.Contains(out, "Approved by the user and applied") {
		t.Errorf("status applied: %s", out)
	}

	// Aliases: the node's name never leaves, its alias works as input.
	pseudo = true
	set(true, true)
	out, _ = call(rs, "fleet_nodes", map[string]any{})
	var fleet []struct{ Name string }
	if err := json.Unmarshal([]byte(out), &fleet); err != nil || len(fleet) != 1 || strings.Contains(out, "edge-1") {
		t.Fatalf("fleet_nodes aliased: %v %s", err, out)
	}
	if out, isErr := call(rs, "haproxy_config", map[string]any{"node": fleet[0].Name}); isErr || !strings.Contains(out, "server app1") || strings.Contains(out, "edge-1") {
		t.Errorf("an alias as input: %v %s", isErr, out)
	}
	pseudo = false

	// Proposals turned off: none offered; MCP off: refused again.
	set(true, false)
	if n := names(ops); n["propose_server_state"] || n["proposal_status"] {
		t.Errorf("proposals off: %v", n)
	}
	set(false, false)
	if _, err := ops.ListTools(context.Background(), nil); err == nil {
		t.Error("MCP turned off: still served")
	}
}
