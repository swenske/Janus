package nodeproxy

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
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

// wafLog is the engine's log as a real node keeps it (coraza-spoa 0.9.2,
// Core Rule Set 4.32.0; the fields the relay doesn't read left out): a
// request judged in detect mode - a rule, the score's evaluation, the
// scores' report, none "disruptive" -, then in block mode - where the
// engine says it of every match, of a rule that only scores too - a rule
// of the policy's own, and one request under the threshold.
const wafLog = `2026/12/31 13:28:40 extensions: started waf (waf, pid 76)
{"level":"info","time":"2026-12-31T13:28:41Z","message":"Starting coraza-spoa"}
{"level":"error","match":{"client":"198.51.100.7","file":"@owasp_crs/REQUEST-942-APPLICATION-ATTACK-SQLI.conf","line":6500,"rule_id":942100,"msg":"SQL Injection Attack Detected via libinjection","data":"Matched Data: 1 UNION SELECT found within ARGS:id","severity":"critical","tags":["OWASP_CRS"],"uri":"/login?id=1+UNION+SELECT","unique_id":"AAAA","disruptive":false,"phase":"request-body"},"time":"2026-12-31T13:30:00Z"}
{"level":"error","match":{"client":"198.51.100.7","file":"@owasp_crs/REQUEST-949-BLOCKING-EVALUATION.conf","rule_id":949110,"msg":"Inbound Anomaly Score Exceeded (Total Score: 5)","data":"","severity":"unknown","tags":["anomaly-evaluation","OWASP_CRS"],"uri":"/login?id=1+UNION+SELECT","unique_id":"AAAA","disruptive":false},"time":"2026-12-31T13:30:00Z"}
{"level":"error","match":{"client":"198.51.100.7","file":"@owasp_crs/RESPONSE-980-CORRELATION.conf","rule_id":980170,"msg":"Anomaly Scores: (Inbound Scores: blocking=5, detection=5, per_pl=5-0-0-0, threshold=5) - (Outbound Scores: blocking=0, detection=0, per_pl=0-0-0-0, threshold=4) - (SQLI=5, XSS=0, RFI=0, LFI=0, RCE=0, PHPI=0, HTTP=0, SESS=0, COMBINED_SCORE=5)","data":"","severity":"unknown","tags":["reporting","OWASP_CRS"],"uri":"/login?id=1+UNION+SELECT","unique_id":"AAAA","disruptive":false},"time":"2026-12-31T13:30:00Z"}
not json at all {"match"
{"level":"info","time":"2026-12-31T13:30:30Z","message":"Received SIGHUP, reloading configuration..."}
{"level":"error","match":{"client":"2001:db8::9","file":"@owasp_crs/REQUEST-913-SCANNER-DETECTION.conf","rule_id":913100,"msg":"Found User-Agent associated with security scanner","data":"Matched Data: sqlmap found within REQUEST_HEADERS:user-agent: sqlmap/1.8.2","severity":"critical","uri":"/admin","unique_id":"BBBB","disruptive":true},"time":"2026-12-31T13:31:00Z"}
{"level":"error","match":{"client":"2001:db8::9","file":"@owasp_crs/REQUEST-949-BLOCKING-EVALUATION.conf","rule_id":949110,"msg":"Inbound Anomaly Score Exceeded (Total Score: 5)","data":"","severity":"unknown","uri":"/admin","unique_id":"BBBB","disruptive":true},"time":"2026-12-31T13:31:00Z"}
{"level":"error","match":{"client":"2001:db8::9","file":"","line":9830,"rule_id":1000001,"msg":"ours","data":"","severity":"unknown","tags":[],"uri":"/login/private/x","unique_id":"CCCC","disruptive":true},"time":"2026-12-31T13:31:05Z"}
{"level":"warn","match":{"client":"2001:db8::9","file":"@owasp_crs/REQUEST-920-PROTOCOL-ENFORCEMENT.conf","rule_id":920350,"msg":"Host header is a numeric IP address","data":"192.0.2.10:8080","severity":"warning","uri":"/login","unique_id":"DDDD","disruptive":true},"time":"2026-12-31T13:31:10Z"}
{"level":"error","match":{"client":"2001:db8::9","file":"@coraza.conf-recommended","rule_id":200002,"msg":"Failed to parse request body.","data":"","severity":"critical","uri":"/login","unique_id":"EEEE","disruptive":true},"time":"2026-12-31T13:31:12Z"}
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
	if code != http.StatusOK || len(matches) != 8 || got["more"] != false {
		t.Fatalf("matches: %d %s", code, body)
	}
	match := func(i int) map[string]any { return matches[i].(map[string]any) }
	// Whose rule each is: the engine's own settings', the rule set's, the
	// policy's - and what the rule set's weigh.
	if m := match(0); m["rule"] != float64(200002) || m["from"] != "engine" || m["severity"] != "critical" || m["request"] != "EEEE" {
		t.Errorf("the newest match, a check of the engine's own: %v", m)
	}
	if m := match(1); m["rule"] != float64(920350) || m["from"] != "rule_set" || m["severity"] != "warning" || m["blocking"] != true || m["data"] != "192.0.2.10:8080" {
		t.Errorf("a match under the threshold: %v", m)
	}
	if m := match(2); m["rule"] != float64(1000001) || m["from"] != "policy" || m["severity"] != "" || m["uri"] != "/login/private/x" {
		t.Errorf("a rule of the policy's own: %v", m)
	}
	// In block mode the engine says "disruptive" of every match, in detect
	// mode of none - the evaluation of a request's score included.
	if m := match(3); m["rule"] != float64(949110) || m["blocking"] != true || m["request"] != "BBBB" || m["client"] != "2001:db8::9" || m["severity"] != "" {
		t.Errorf("the evaluation that refused: %v", m)
	}
	if m := match(4); m["rule"] != float64(913100) || m["blocking"] != true || m["request"] != "BBBB" || m["uri"] != "/admin" {
		t.Errorf("the rule that scored, while blocking: %v", m)
	}
	if m := match(5); m["rule"] != float64(980170) || m["blocking"] != false || m["request"] != "AAAA" || !strings.Contains(m["message"].(string), "blocking=5") {
		t.Errorf("the scores' report: %v", m)
	}
	if m := match(6); m["rule"] != float64(949110) || m["blocking"] != false || m["request"] != "AAAA" || m["at_unix"] != float64(1798723800) {
		t.Errorf("the evaluation in detect mode: %v", m)
	}
	if m := match(7); m["message"] != "SQL Injection Attack Detected via libinjection" || !strings.Contains(m["data"].(string), "UNION SELECT") || m["from"] != "rule_set" || m["blocking"] != false {
		t.Errorf("the oldest match: %v", m)
	}
	// A limit says that there is more, and never cuts a request: the three
	// newest are whole, the next two would be half of BBBB's.
	for limit, want := range map[int]int{1: 1, 3: 3, 4: 3, 5: 5, 7: 5, 8: 8} {
		_, _, got := call("GET", "/api/haproxy/waf/matches?limit="+strconv.Itoa(limit), "")
		if n := len(got["matches"].([]any)); n != want || got["more"] != (limit < 8) {
			t.Errorf("limit=%d: %d matches, more %v - want %d", limit, n, got["more"], want)
		}
	}
}

// Two requests judged at once mix their lines in the engine's log: the one
// a limit cuts through is left out wherever its matches are, and a
// request alone over the limit keeps its newest.
func TestWAFLogWholeRequests(t *testing.T) {
	line := func(request string, rule int) string {
		return `{"level":"error","match":{"client":"198.51.100.7","file":"@owasp_crs/x.conf","rule_id":` + strconv.Itoa(rule) + `,"msg":"m","uri":"/","unique_id":"` + request + `"},"time":"2026-12-31T13:30:00Z"}` + "\n"
	}
	log := line("OLD", 1) + line("MIXED", 2) + line("NEW", 3) + line("MIXED", 4) + line("NEW", 5)
	got, more := parseWAFLog(log, 3)
	if !more || len(got) != 2 || got[0].Rule != 5 || got[1].Rule != 3 {
		t.Errorf("a request the limit cuts through: %+v, more %v", got, more)
	}
	got, more = parseWAFLog(line("ONE", 1)+line("ONE", 2)+line("ONE", 3), 2)
	if !more || len(got) != 2 || got[0].Rule != 3 || got[1].Rule != 2 {
		t.Errorf("one request over the limit: %+v, more %v", got, more)
	}
	if got, more := parseWAFLog("", 5); more || got == nil || len(got) != 0 {
		t.Errorf("an empty log: %+v, more %v", got, more)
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
