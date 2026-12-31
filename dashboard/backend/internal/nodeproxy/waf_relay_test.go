package nodeproxy

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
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
	// matches are what the node says the engine matched, the newest
	// first; asked, the limits it was asked with.
	matches []*janusv1beta1.WAFMatch
	asked   []uint32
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
		PolicyChangedUnix: 1798723830, RuleMatches: 7, RefusedRequests: 1, DetectedRequests: 2,
		UnjudgedRequests: 38, OutdatedFrontends: []string{"old"},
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

func (f *fakeWAF) WAFMatches(_ context.Context, req *janusv1beta1.WAFMatchesRequest) (*janusv1beta1.WAFMatchesResponse, error) {
	if f.notInImage {
		return nil, errNoWAF
	}
	f.mu.Lock()
	f.asked = append(f.asked, req.GetLimit())
	f.mu.Unlock()
	n := min(int(req.GetLimit()), len(f.matches))
	return &janusv1beta1.WAFMatchesResponse{Matches: f.matches[:n], More: n < len(f.matches)}, nil
}

func wafCalls(t *testing.T, waf *fakeWAF) func(method, path, body string) (int, string, map[string]any) {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	if waf != nil {
		janusv1beta1.RegisterHAProxyServiceServer(srv, waf)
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

func TestWAFRelay(t *testing.T) {
	fake := &fakeWAF{matches: []*janusv1beta1.WAFMatch{
		{AtUnix: 1798723860, Client: "2001:db8::9", Uri: "/admin", Rule: 949110, Message: "Inbound Anomaly Score Exceeded (Total Score: 5)", From: "rule_set", Request: "BBBB", Blocking: true},
		{AtUnix: 1798723860, Client: "2001:db8::9", Uri: "/admin", Rule: 913100, Message: "Found User-Agent associated with security scanner", Data: "Matched Data: sqlmap found within REQUEST_HEADERS:user-agent: sqlmap/1.8.2", Severity: "critical", From: "rule_set", Request: "BBBB", Blocking: true},
		{AtUnix: 1798723800, Client: "198.51.100.7", Uri: "/login/private/x", Rule: 1000001, Message: "ours", From: "policy", Request: "AAAA"},
	}}
	call := wafCalls(t, fake)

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

	// What the engine matched: the node's own account, as it gives it.
	code, body, got := call("GET", "/api/haproxy/waf/matches", "")
	matches, _ := got["matches"].([]any)
	if code != http.StatusOK || len(matches) != 3 || got["more"] != false {
		t.Fatalf("matches: %d %s", code, body)
	}
	match := func(i int) map[string]any { return matches[i].(map[string]any) }
	if m := match(0); m["rule"] != float64(949110) || m["blocking"] != true || m["request"] != "BBBB" || m["client"] != "2001:db8::9" || m["severity"] != "" || m["at_unix"] != float64(1798723860) {
		t.Errorf("the evaluation that refused: %v", m)
	}
	if m := match(1); m["rule"] != float64(913100) || m["from"] != "rule_set" || m["severity"] != "critical" || m["uri"] != "/admin" || !strings.Contains(m["data"].(string), "sqlmap") {
		t.Errorf("the rule that scored: %v", m)
	}
	if m := match(2); m["rule"] != float64(1000001) || m["from"] != "policy" || m["blocking"] != false || m["message"] != "ours" {
		t.Errorf("a rule of the policy's own: %v", m)
	}
	// The limit is the node's to apply - it never cuts a request -, 200
	// when none is asked, never more than the relay's most.
	_, _, got = call("GET", "/api/haproxy/waf/matches?limit=2", "")
	if n := len(got["matches"].([]any)); n != 2 || got["more"] != true {
		t.Errorf("limit=2: %d matches, more %v", n, got["more"])
	}
	call("GET", "/api/haproxy/waf/matches?limit=100000", "")
	if want := []uint32{200, 2, wafMatchLimit}; !slices.Equal(fake.asked, want) {
		t.Errorf("the limits the node was asked with: %v, want %v", fake.asked, want)
	}
	// The status says what the engine matched, and when the policy changed.
	if _, body, _ := call("GET", "/api/haproxy/waf/status", ""); !strings.Contains(body, `"policy_changed_unix":1798723830`) || !strings.Contains(body, `"refused_requests":1`) || !strings.Contains(body, `"detected_requests":2`) || !strings.Contains(body, `"rule_matches":7`) || !strings.Contains(body, `"unjudged_requests":38`) || !strings.Contains(body, `"outdated_frontends":["old"]`) {
		t.Errorf("the status' counts: %s", body)
	}
}

// A node without the extension - its image has none, or its release is
// from before it: the status says so, the rest is refused in the node's
// words, and there is nothing matched.
func TestWAFRelayWithoutTheExtension(t *testing.T) {
	call := wafCalls(t, &fakeWAF{notInImage: true})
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
	old := wafCalls(t, nil)
	if code, body, st := old("GET", "/api/haproxy/waf/status", ""); code != http.StatusOK || st["state"] != "not_enabled" {
		t.Errorf("status of an older node: %d %s", code, body)
	}
}
