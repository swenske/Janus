package nodeproxy

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/swenske/Janus/dashboard/backend/internal/store"
	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
)

// fakeWAF plays a node's waf calls: it records the policies it was given
// and answers as a node with the extension does - or, with notInImage,
// as one without.
type fakeWAF struct {
	janusv1beta1.UnimplementedHAProxyServiceServer
	mu         sync.Mutex
	notInImage bool
	applies    []*janusv1beta1.WAFApplyPolicyRequest
}

var errNoWAF = status.Error(codes.FailedPrecondition, "the waf extension isn't in this node's image - optional modules are chosen when the image is built")

func (f *fakeWAF) WAFStatus(context.Context, *emptypb.Empty) (*janusv1beta1.WAFStatusResponse, error) {
	if f.notInImage {
		return &janusv1beta1.WAFStatusResponse{State: janusv1beta1.ModuleState_MODULE_STATE_NOT_ENABLED}, nil
	}
	return &janusv1beta1.WAFStatusResponse{
		State: janusv1beta1.ModuleState_MODULE_STATE_RUNNING, Mode: "detect", Configured: true,
		EngineVersion: "v0.9.2", RulesVersion: "4.32.0", Reached: "up", Inspected: "requests under /login", OnError: "pass",
		ProtectedFrontends: []string{"web"}, FrontendLines: "filter spoe engine coraza config /etc/haproxy/janus-waf.spoe",
	}, nil
}

func (f *fakeWAF) WAFGetPolicy(context.Context, *emptypb.Empty) (*janusv1beta1.WAFGetPolicyResponse, error) {
	if f.notInImage {
		return nil, errNoWAF
	}
	return &janusv1beta1.WAFGetPolicyResponse{Policy: []byte(`{"mode": "detect"}`)}, nil
}

func (f *fakeWAF) WAFApplyPolicy(_ context.Context, req *janusv1beta1.WAFApplyPolicyRequest) (*janusv1beta1.WAFApplyPolicyResponse, error) {
	if f.notInImage {
		return nil, errNoWAF
	}
	f.mu.Lock()
	f.applies = append(f.applies, req)
	f.mu.Unlock()
	if strings.Contains(string(req.GetPolicy()), "blok") {
		return &janusv1beta1.WAFApplyPolicyResponse{Errors: []string{`mode "blok": off, detect or block`}}, nil
	}
	return &janusv1beta1.WAFApplyPolicyResponse{Accepted: true, Warnings: []string{"every request of the protected frontends is inspected"}}, nil
}

// fakeLogs plays the node's log of one service.
type fakeLogs struct {
	janusv1beta1.UnimplementedSystemServiceServer
	lines  string
	absent bool
}

func (f *fakeLogs) Logs(req *janusv1beta1.LogsRequest, stream grpc.ServerStreamingServer[janusv1beta1.Data]) error {
	if f.absent || req.GetId() != "waf" {
		return status.Errorf(codes.NotFound, "no logs for service %q", req.GetId())
	}
	return stream.Send(&janusv1beta1.Data{Bytes: []byte(f.lines)})
}

func wafCalls(t *testing.T, waf *fakeWAF, logs *fakeLogs) func(method, path, body string) (int, string, map[string]any) {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	if waf != nil {
		janusv1beta1.RegisterHAProxyServiceServer(srv, waf)
	}
	if logs != nil {
		janusv1beta1.RegisterSystemServiceServer(srv, logs)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	node := &store.Node{ID: "waf-" + t.Name()}
	conns.Store(node.ID, conn)
	t.Cleanup(func() { closeNodeConn(node.ID) })
	mux := http.NewServeMux()
	registerWAFRoutes(mux, node)
	return func(method, path, body string) (int, string, map[string]any) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, strings.TrimSpace(rec.Body.String()), out
	}
}

const wafLog = `2026/12/31 13:28:40 extensions: started waf (waf, pid 76)
{"level":"info","time":"2026-12-31T13:28:41Z","message":"Starting coraza-spoa"}
{"level":"error","match":{"client":"198.51.100.7","file":"@owasp_crs/REQUEST-942-APPLICATION-ATTACK-SQLI.conf","line":1,"rule_id":942100,"msg":"SQL Injection Attack Detected via libinjection","data":"Matched Data: 1 UNION SELECT found within ARGS:id","severity":"critical","uri":"/login","unique_id":"AAAA","disruptive":false,"phase":"request-headers"},"time":"2026-12-31T13:30:00Z"}
{"level":"error","match":{"client":"198.51.100.7","rule_id":949110,"msg":"Inbound Anomaly Score Exceeded (Total Score: 20)","data":"","uri":"/login","unique_id":"AAAA","disruptive":true},"time":"2026-12-31T13:30:00Z"}
not json at all {"match"
{"level":"error","match":{"client":"2001:db8::9","rule_id":913100,"msg":"Found User-Agent associated with security scanner","uri":"/admin","unique_id":"BBBB","disruptive":false},"time":"2026-12-31T13:31:00Z"}
`

func TestWAFRelay(t *testing.T) {
	fake := &fakeWAF{}
	call := wafCalls(t, fake, &fakeLogs{lines: wafLog})

	code, body, st := call("GET", "/api/haproxy/waf/status", "")
	if code != http.StatusOK || st["state"] != "running" || st["mode"] != "detect" || st["rules_version"] != "4.32.0" || st["reached"] != "up" {
		t.Fatalf("status: %d %s", code, body)
	}
	// Never null where the page reads a list.
	if !strings.Contains(body, `"unprotected_frontends":[]`) || !strings.Contains(body, `"protected_frontends":["web"]`) {
		t.Errorf("the status' frontends: %s", body)
	}
	if code, body, p := call("GET", "/api/haproxy/waf/policy", ""); code != http.StatusOK || p["policy"] != `{"mode": "detect"}` || p["is_default"] != false {
		t.Errorf("policy: %d %s", code, body)
	}

	// Checked: nothing changes on the node; refused, with its complaints.
	code, body, res := call("POST", "/api/haproxy/waf/policy/check", `{"policy": "{\"mode\": \"blok\"}"}`)
	if code != http.StatusOK || res["accepted"] != false || !strings.Contains(body, `mode \"blok\"`) || !strings.Contains(body, `"warnings":[]`) {
		t.Errorf("check of a broken policy: %d %s", code, body)
	}
	if !fake.applies[0].GetValidateOnly() {
		t.Error("a check wasn't validate-only")
	}
	if code, _, _ := call("POST", "/api/haproxy/waf/policy/check", `{"policy": " "}`); code != http.StatusBadRequest {
		t.Errorf("a check of nothing: %d", code)
	}
	// Applied, with what is worth a look.
	code, body, res = call("PUT", "/api/haproxy/waf/policy", `{"policy": "{\"mode\": \"block\"}"}`)
	if code != http.StatusOK || res["accepted"] != true || !strings.Contains(body, "every request") {
		t.Errorf("apply: %d %s", code, body)
	}
	if last := fake.applies[len(fake.applies)-1]; last.GetValidateOnly() || string(last.GetPolicy()) != `{"mode": "block"}` {
		t.Errorf("what the node was given: %+v", last)
	}
	// An empty policy removes it.
	if code, _, res := call("PUT", "/api/haproxy/waf/policy", `{"policy": ""}`); code != http.StatusOK || res["accepted"] != true || len(fake.applies[len(fake.applies)-1].GetPolicy()) != 0 {
		t.Errorf("removing the policy: %d %v", code, res)
	}

	// What the engine matched, the newest first, from its log.
	code, body, got := call("GET", "/api/haproxy/waf/matches", "")
	matches, _ := got["matches"].([]any)
	if code != http.StatusOK || len(matches) != 3 {
		t.Fatalf("matches: %d %s", code, body)
	}
	first := matches[0].(map[string]any)
	if first["client"] != "2001:db8::9" || first["rule"] != float64(913100) || first["uri"] != "/admin" || first["request"] != "BBBB" || first["refuses"] != false {
		t.Errorf("the newest match: %v", first)
	}
	score := matches[1].(map[string]any)
	if score["rule"] != float64(949110) || score["refuses"] != true || score["request"] != "AAAA" || score["at_unix"] != float64(1798723800) {
		t.Errorf("the match that refuses: %v", score)
	}
	if sqli := matches[2].(map[string]any); sqli["message"] != "SQL Injection Attack Detected via libinjection" || !strings.Contains(sqli["data"].(string), "UNION SELECT") {
		t.Errorf("the oldest match: %v", sqli)
	}
	if _, _, got := call("GET", "/api/haproxy/waf/matches?limit=1", ""); len(got["matches"].([]any)) != 1 {
		t.Errorf("limit=1: %v", got["matches"])
	}
}

// A node without the extension - its image has none, or its release is
// from before it: the status says so, the rest is refused in the node's
// words, and there is nothing matched.
func TestWAFRelayWithoutTheExtension(t *testing.T) {
	call := wafCalls(t, &fakeWAF{notInImage: true}, &fakeLogs{absent: true})
	if code, body, st := call("GET", "/api/haproxy/waf/status", ""); code != http.StatusOK || st["state"] != "not_enabled" {
		t.Errorf("status: %d %s", code, body)
	}
	if code, body, _ := call("GET", "/api/haproxy/waf/policy", ""); code == http.StatusOK || !strings.Contains(body, "isn't in this node's image") {
		t.Errorf("policy: %d %s", code, body)
	}
	if code, body, got := call("GET", "/api/haproxy/waf/matches", ""); code != http.StatusOK || !strings.Contains(body, `"matches":[]`) {
		t.Errorf("matches: %d %s %v", code, body, got)
	}
	// An older release: no such call at all.
	old := wafCalls(t, nil, nil)
	if code, body, st := old("GET", "/api/haproxy/waf/status", ""); code != http.StatusOK || st["state"] != "not_enabled" {
		t.Errorf("status of an older node: %d %s", code, body)
	}
}
