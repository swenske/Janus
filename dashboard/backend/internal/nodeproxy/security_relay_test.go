package nodeproxy

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/swenske/Janus/dashboard/backend/internal/store"
	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/pki"
)

// fakeSecurity plays a node's SecurityService: it records what it was
// asked, and answers as a node with the extension does - or, with
// notInImage, as one without.
type fakeSecurity struct {
	janusv1beta1.UnimplementedSecurityServiceServer
	mu         sync.Mutex
	notInImage bool
	applies    []*janusv1beta1.SecurityApplyPolicyRequest
	lists      []*janusv1beta1.SecurityDecisionsRequest
	decides    []*janusv1beta1.SecurityDecideRequest
	revokes    []*janusv1beta1.SecurityRevokeRequest
	reports    []*janusv1beta1.SecurityReportRequest
	refreshes  []string
	// Fingerprints: what was asked, what was decided, and whether a
	// frontend counts them.
	fpLimits  []uint32
	fpDecides []*janusv1beta1.SecurityFingerprintDecideRequest
	untracked bool
	// The trial: how long an applied policy waits, what Confirm answers,
	// and the connection and the user of each call.
	trial        time.Duration
	confirmError error
	applyPeers   []string
	confirmPeers []string
	confirmUsers []string
}

var errNoSecurity = status.Error(codes.FailedPrecondition, "the security extension isn't in this node's image - optional modules are chosen when the image is built")

func (f *fakeSecurity) SecurityStatus(context.Context, *emptypb.Empty) (*janusv1beta1.SecurityStatusResponse, error) {
	if f.notInImage {
		return &janusv1beta1.SecurityStatusResponse{State: janusv1beta1.ModuleState_MODULE_STATE_NOT_ENABLED}, nil
	}
	return &janusv1beta1.SecurityStatusResponse{
		State: janusv1beta1.ModuleState_MODULE_STATE_RUNNING, Mode: janusv1beta1.SecurityMode_SECURITY_MODE_OBSERVE, Configured: true,
		RefusedByDecisions: 7, RefusedByLists: 12, Observed: 3, Decisions: 2, Allowed: 1, EngineVersion: "1.2.3",
		ProtectedFrontends: []string{"web"},
		Lists: []*janusv1beta1.SecurityList{{
			Name: "drop", Action: janusv1beta1.SecurityAction_SECURITY_ACTION_BLOCK, Cause: "reputation", Enabled: true,
			Entries: 1500, Skipped: 2, FetchedAtUnix: 1700000000, NextFetchUnix: 1700086400, Hits: 12, Source: "https://lists.example.net/drop.txt",
		}},
		RefusedByCountries: 4,
		Countries: &janusv1beta1.SecurityCountries{
			Source: "https://lists.example.net/{country}-{family}.txt",
			Rules:  []*janusv1beta1.SecurityCountryRule{{Name: "nas", Scope: "node", Only: true, Countries: []string{"fr"}, Ports: []uint32{6690}, Blocks: true, Matches: 4}},
			Data:   []*janusv1beta1.SecurityCountryData{{List: "country.fr.6", Country: "fr", Family: 6, Via: "pushed", Wanted: true}},
		},
		Recent: []*janusv1beta1.SecurityHit{{AtUnix: 1700000100, Address: "198.51.100.7", Port: 443, By: "decision", Refused: true}},
	}, nil
}

func (f *fakeSecurity) SecurityGetPolicy(context.Context, *emptypb.Empty) (*janusv1beta1.SecurityGetPolicyResponse, error) {
	if f.notInImage {
		return nil, errNoSecurity
	}
	return &janusv1beta1.SecurityGetPolicyResponse{Policy: []byte(`{"mode": "observe"}`)}, nil
}

func (f *fakeSecurity) SecurityApplyPolicy(ctx context.Context, req *janusv1beta1.SecurityApplyPolicyRequest) (*janusv1beta1.SecurityApplyPolicyResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applies = append(f.applies, req)
	if strings.Contains(string(req.GetPolicy()), "blok") {
		return &janusv1beta1.SecurityApplyPolicyResponse{Errors: []string{`mode "blok": off, observe or block`}}, nil
	}
	resp := &janusv1beta1.SecurityApplyPolicyResponse{Accepted: true, Warnings: []string{"probes and auth need HAProxy 3.2 or later"}}
	if !req.GetValidateOnly() {
		f.applyPeers = append(f.applyPeers, peerOf(ctx))
		resp.RevertAtUnix = time.Now().Add(f.trial).Unix()
	}
	return resp, nil
}

func (f *fakeSecurity) SecurityConfirm(ctx context.Context, _ *emptypb.Empty) (*janusv1beta1.SecurityConfirmResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.confirmPeers = append(f.confirmPeers, peerOf(ctx))
	md, _ := metadata.FromIncomingContext(ctx)
	f.confirmUsers = append(f.confirmUsers, strings.Join(md.Get(pki.AsUserKey), ","))
	if f.confirmError != nil {
		return nil, f.confirmError
	}
	return &janusv1beta1.SecurityConfirmResponse{}, nil
}

func (f *fakeSecurity) SecurityDecisions(_ context.Context, req *janusv1beta1.SecurityDecisionsRequest) (*janusv1beta1.SecurityDecisionsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists = append(f.lists, req)
	return &janusv1beta1.SecurityDecisionsResponse{Total: 40, Decisions: []*janusv1beta1.SecurityDecision{
		{Target: "198.51.100.7", Action: janusv1beta1.SecurityAction_SECURITY_ACTION_BLOCK, Cause: "manual", Origin: "operator", By: "rita", Note: "scanning the shop", SinceUnix: 1700000000, UntilUnix: 1700043200, Hits: 9},
		{Target: "203.0.113.0/24", Action: janusv1beta1.SecurityAction_SECURITY_ACTION_ALLOW, Cause: "manual", Origin: "operator", By: "rita", SinceUnix: 1700000000},
	}}, nil
}

func (f *fakeSecurity) SecurityDecide(_ context.Context, req *janusv1beta1.SecurityDecideRequest) (*janusv1beta1.SecurityDecideResponse, error) {
	if f.notInImage {
		return nil, errNoSecurity
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.decides = append(f.decides, req)
	resp := &janusv1beta1.SecurityDecideResponse{}
	for _, t := range req.GetTargets() {
		switch {
		case t == "10.0.2.2" && !req.GetForce():
			return nil, status.Error(codes.InvalidArgument, "invalid request: 10.0.2.2 holds 10.0.2.2, the address this request comes from: say force to block yourself")
		case t == "16.0.0.0/7":
			return nil, status.Error(codes.InvalidArgument, "invalid request: 16.0.0.0/7 is wider than a /8: never blocked as one prefix")
		}
		resp.Decisions = append(resp.Decisions, &janusv1beta1.SecurityDecision{Target: t, Action: req.GetAction(), Cause: "manual", Origin: "operator", Note: req.GetNote(), SinceUnix: 1700000000})
	}
	return resp, nil
}

func (f *fakeSecurity) SecurityRevoke(_ context.Context, req *janusv1beta1.SecurityRevokeRequest) (*janusv1beta1.SecurityRevokeResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revokes = append(f.revokes, req)
	return &janusv1beta1.SecurityRevokeResponse{Revoked: uint32(len(req.GetTargets()))}, nil
}

func (f *fakeSecurity) SecurityExplain(_ context.Context, req *janusv1beta1.SecurityExplainRequest) (*janusv1beta1.SecurityExplainResponse, error) {
	if req.GetAddress() != "198.51.100.7" {
		return nil, status.Errorf(codes.InvalidArgument, "%q isn't an address", req.GetAddress())
	}
	return &janusv1beta1.SecurityExplainResponse{
		Address: req.GetAddress(), Verdict: janusv1beta1.SecurityAction_SECURITY_ACTION_BLOCK, Reason: "a decision blocks 198.51.100.7 (manual, by rita)",
		Countries: []string{"aq"},
		Lists:     []string{"drop"}, Score: map[string]uint32{"probe": 15},
		Decisions: []*janusv1beta1.SecurityDecision{{Target: "198.51.100.7", Action: janusv1beta1.SecurityAction_SECURITY_ACTION_BLOCK, Cause: "manual"}},
	}, nil
}

func (f *fakeSecurity) SecurityReport(_ context.Context, req *janusv1beta1.SecurityReportRequest) (*janusv1beta1.SecurityReportResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reports = append(f.reports, req)
	return &janusv1beta1.SecurityReportResponse{Score: 11, Blocked: true}, nil
}

func (f *fakeSecurity) SecurityListRefresh(_ context.Context, req *janusv1beta1.SecurityListRefreshRequest) (*janusv1beta1.SecurityListRefreshResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.GetName() == "nosuch" {
		return nil, status.Error(codes.InvalidArgument, `invalid request: the policy has no list "nosuch"`)
	}
	f.refreshes = append(f.refreshes, req.GetName())
	return &janusv1beta1.SecurityListRefreshResponse{}, nil
}

func (f *fakeSecurity) SecurityFingerprints(_ context.Context, req *janusv1beta1.SecurityFingerprintsRequest) (*janusv1beta1.SecurityFingerprintsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fpLimits = append(f.fpLimits, req.GetLimit())
	if f.untracked {
		return &janusv1beta1.SecurityFingerprintsResponse{}, nil
	}
	return &janusv1beta1.SecurityFingerprintsResponse{Tracked: true, Fingerprints: []*janusv1beta1.SecurityFingerprint{
		{Fingerprint: "7587a1ac9a4f17b4e4e5fe226716f4df", Seen: 1200, Rate: 40, Refused: true, Note: "the scraper of last night", By: "rita", SinceUnix: 1700000000, UntilUnix: 1700604800},
		{Fingerprint: "cd08e31494f9531f560d64c695473da9", Seen: 31, Rate: 2},
	}}, nil
}

func (f *fakeSecurity) SecurityFingerprintDecide(_ context.Context, req *janusv1beta1.SecurityFingerprintDecideRequest) (*janusv1beta1.SecurityFingerprintDecideResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fpDecides = append(f.fpDecides, req)
	if len(req.GetFingerprint()) != 32 {
		return nil, status.Error(codes.InvalidArgument, "invalid request: a fingerprint is 32 hexadecimal digits, as `security fingerprints` shows them")
	}
	return &janusv1beta1.SecurityFingerprintDecideResponse{}, nil
}

func peerOf(ctx context.Context) string {
	p, _ := peer.FromContext(ctx)
	return p.Addr.String()
}

// securityNode is a node whose janusd serves fake (none: a release from
// before the extension), reached over the shared connection.
func securityNode(t *testing.T, fake *fakeSecurity) *store.Node {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	if fake != nil {
		janusv1beta1.RegisterSecurityServiceServer(srv, fake)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	node := &store.Node{ID: "security-" + t.Name()}
	conns.Store(node.ID, conn)
	t.Cleanup(func() { closeNodeConn(node.ID) })
	return node
}

// securityCalls serves node's page and returns how a test calls it: the
// status and the body, as JSON when it is some.
func securityCalls(t *testing.T, node *store.Node) func(method, path, body string) (int, string, map[string]any) {
	t.Helper()
	mux := http.NewServeMux()
	registerSecurityRoutes(mux, node)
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

// The relay's reads: the module's state, its policy, its decisions and
// what it knows of an address, in the words the page shows.
func TestSecurityReads(t *testing.T) {
	fake := &fakeSecurity{}
	call := securityCalls(t, securityNode(t, fake))

	code, body, st := call("GET", "/api/security/status", "")
	if code != http.StatusOK || st["state"] != "running" || st["mode"] != "observe" || st["engine_version"] != "1.2.3" || st["refused_by_lists"] != float64(12) {
		t.Fatalf("status: %d %s", code, body)
	}
	list := st["lists"].([]any)[0].(map[string]any)
	if list["name"] != "drop" || list["action"] != "block" || list["entries"] != float64(1500) || list["source"] != "https://lists.example.net/drop.txt" {
		t.Errorf("the status' list: %v", list)
	}
	hit := st["recent"].([]any)[0].(map[string]any)
	if hit["address"] != "198.51.100.7" || hit["by"] != "decision" || hit["refused"] != true {
		t.Errorf("the status' last match: %v", hit)
	}
	// Never null where the page reads a list.
	if !strings.Contains(body, `"unprotected_frontends":[]`) || !strings.Contains(body, `"protected_frontends":["web"]`) {
		t.Errorf("the status' frontends: %s", body)
	}

	countries := st["countries"].(map[string]any)
	rule := countries["rules"].([]any)[0].(map[string]any)
	if rule["name"] != "nas" || rule["scope"] != "node" || rule["only"] != true || rule["ports"].([]any)[0] != float64(6690) || rule["matches"] != float64(4) || len(rule["frontends"].([]any)) != 0 || st["refused_by_countries"] != float64(4) {
		t.Errorf("the status' rule by country: %v", rule)
	}
	if d := countries["data"].([]any)[0].(map[string]any); d["list"] != "country.fr.6" || d["family"] != float64(6) || d["wanted"] != true {
		t.Errorf("the status' country: %v", d)
	}

	if code, body, p := call("GET", "/api/security/policy", ""); code != http.StatusOK || p["policy"] != `{"mode": "observe"}` || p["is_default"] != false {
		t.Errorf("policy: %d %s", code, body)
	}

	code, body, ds := call("GET", "/api/security/decisions?contains=198.51.100.7&action=block&limit=5", "")
	if code != http.StatusOK || ds["total"] != float64(40) {
		t.Fatalf("decisions: %d %s", code, body)
	}
	first := ds["decisions"].([]any)[0].(map[string]any)
	if first["target"] != "198.51.100.7" || first["action"] != "block" || first["by"] != "rita" || first["until_unix"] != float64(1700043200) || first["hits"] != float64(9) {
		t.Errorf("the first decision: %v", first)
	}
	if second := ds["decisions"].([]any)[1].(map[string]any); second["action"] != "allow" || second["until_unix"] != float64(0) {
		t.Errorf("the second decision: %v", second)
	}
	if got := fake.lists[0]; got.GetContains() != "198.51.100.7" || got.GetAction() != janusv1beta1.SecurityAction_SECURITY_ACTION_BLOCK || got.GetLimit() != 5 {
		t.Errorf("the node was asked for %v", got)
	}
	if code, body, _ := call("GET", "/api/security/decisions?action=drop", ""); code != http.StatusBadRequest || !strings.Contains(body, "block, allow or observe") {
		t.Errorf("decisions with an unknown action: %d %s", code, body)
	}
	if len(fake.lists) != 1 {
		t.Errorf("an unknown action still reached the node")
	}

	code, body, e := call("GET", "/api/security/explain?address=198.51.100.7", "")
	if code != http.StatusOK || e["verdict"] != "block" || e["reason"] != "a decision blocks 198.51.100.7 (manual, by rita)" {
		t.Fatalf("explain: %d %s", code, body)
	}
	if e["score"].(map[string]any)["probe"] != float64(15) || e["lists"].([]any)[0] != "drop" || e["countries"].([]any)[0] != "aq" || !strings.Contains(body, `"recent":[]`) {
		t.Errorf("explain: %s", body)
	}
	if code, body, _ := call("GET", "/api/security/explain?address=example.org", ""); code != http.StatusBadRequest || !strings.Contains(body, "isn't an address") {
		t.Errorf("explain of a name: %d %s", code, body)
	}
}

// The relay's changes reach the node as asked; what the node refuses
// comes back in its words - a block it would make if forced as a 409,
// which the page answers with "Block anyway".
func TestSecurityChanges(t *testing.T) {
	fake := &fakeSecurity{}
	call := securityCalls(t, securityNode(t, fake))

	code, body, out := call("POST", "/api/security/decisions", `{"targets":["198.51.100.7","2001:db8:bad::/48"],"action":"block","duration_seconds":43200,"note":"scanning the shop"}`)
	if code != http.StatusOK || len(out["decisions"].([]any)) != 2 {
		t.Fatalf("block: %d %s", code, body)
	}
	if got := fake.decides[0]; got.GetAction() != janusv1beta1.SecurityAction_SECURITY_ACTION_BLOCK || got.GetDurationSeconds() != 43200 || got.GetNote() != "scanning the shop" || got.GetForce() || len(got.GetTargets()) != 2 {
		t.Errorf("the node was asked to decide %v", got)
	}
	if code, body, _ := call("POST", "/api/security/decisions", `{"targets":["203.0.113.50"],"action":"allow"}`); code != http.StatusOK {
		t.Fatalf("allow: %d %s", code, body)
	}
	if got := fake.decides[1]; got.GetAction() != janusv1beta1.SecurityAction_SECURITY_ACTION_ALLOW || got.GetDurationSeconds() != 0 {
		t.Errorf("the node was asked to decide %v", got)
	}
	// Neither block nor allow: refused before the node is asked.
	for _, action := range []string{"", "observe", "drop"} {
		if code, body, _ := call("POST", "/api/security/decisions", `{"targets":["203.0.113.50"],"action":"`+action+`"}`); code != http.StatusBadRequest || !strings.Contains(body, "block or allow") {
			t.Errorf("action %q: %d %s", action, code, body)
		}
	}
	if len(fake.decides) != 2 {
		t.Errorf("an action that is neither block nor allow reached the node")
	}
	// One's own address: the node's sentence and a 409, then through
	// with force. A prefix it never blocks stays a plain refusal.
	code, body, _ = call("POST", "/api/security/decisions", `{"targets":["10.0.2.2"],"action":"block"}`)
	if code != http.StatusConflict || !strings.Contains(body, "the address this request comes from: say force to block yourself") {
		t.Errorf("blocking the caller's address: %d %s", code, body)
	}
	if code, body, _ := call("POST", "/api/security/decisions", `{"targets":["10.0.2.2"],"action":"block","force":true}`); code != http.StatusOK {
		t.Errorf("blocking the caller's address with force: %d %s", code, body)
	}
	if code, body, _ := call("POST", "/api/security/decisions", `{"targets":["16.0.0.0/7"],"action":"block","force":true}`); code != http.StatusBadRequest || !strings.Contains(body, "never blocked as one prefix") {
		t.Errorf("blocking a /7: %d %s", code, body)
	}

	code, body, out = call("DELETE", "/api/security/decisions?target=198.51.100.7&target=2001:db8:bad::/48", "")
	if code != http.StatusOK || out["revoked"] != float64(2) {
		t.Fatalf("unblock: %d %s", code, body)
	}
	if got := fake.revokes[0].GetTargets(); len(got) != 2 || got[0] != "198.51.100.7" || got[1] != "2001:db8:bad::/48" {
		t.Errorf("the node was asked to end %v", got)
	}
	if code, _, _ := call("DELETE", "/api/security/decisions", ""); code != http.StatusBadRequest || len(fake.revokes) != 1 {
		t.Errorf("unblock without a target: %d, %d calls to the node", code, len(fake.revokes))
	}

	code, body, out = call("POST", "/api/security/report", `{"address":"198.51.100.7","cause":"auth","weight":3,"note":"3 failed sign-ins"}`)
	if code != http.StatusOK || out["score"] != float64(11) || out["blocked"] != true {
		t.Fatalf("report: %d %s", code, body)
	}
	if got := fake.reports[0]; got.GetAddress() != "198.51.100.7" || got.GetCause() != "auth" || got.GetWeight() != 3 || got.GetNote() != "3 failed sign-ins" {
		t.Errorf("the node was reported %v", got)
	}

	if code, body, _ := call("POST", "/api/security/lists/refresh", `{"name":"drop"}`); code != http.StatusOK {
		t.Fatalf("refresh: %d %s", code, body)
	}
	if code, body, _ := call("POST", "/api/security/lists/refresh", `{}`); code != http.StatusOK {
		t.Fatalf("refresh of every list: %d %s", code, body)
	}
	if len(fake.refreshes) != 2 || fake.refreshes[0] != "drop" || fake.refreshes[1] != "" {
		t.Errorf("the node was asked to fetch %q", fake.refreshes)
	}
	if code, body, _ := call("POST", "/api/security/lists/refresh", `{"name":"nosuch"}`); code != http.StatusBadRequest || !strings.Contains(body, "no list") {
		t.Errorf("refresh of a list the policy doesn't have: %d %s", code, body)
	}

	// A policy's check is the apply's validate-only call: its errors and
	// its warnings, nothing applied.
	code, body, out = call("POST", "/api/security/policy/check", `{"policy":"{\"mode\": \"blok\"}"}`)
	if code != http.StatusOK || out["accepted"] != false || !strings.Contains(body, "off, observe or block") {
		t.Errorf("check of a broken policy: %d %s", code, body)
	}
	code, body, out = call("POST", "/api/security/policy/check", `{"policy":"{\"mode\": \"block\"}"}`)
	if code != http.StatusOK || out["accepted"] != true || !strings.Contains(body, "HAProxy 3.2") {
		t.Errorf("check of a valid policy: %d %s", code, body)
	}
	for _, a := range fake.applies {
		if !a.GetValidateOnly() {
			t.Errorf("a check applied the policy %s", a.GetPolicy())
		}
	}
}

// The TLS fingerprints: listed as HAProxy counted them, refused for a
// time with a note, let in again - and a node whose frontends count none
// says so, for the page to show the lines.
func TestSecurityFingerprints(t *testing.T) {
	fake := &fakeSecurity{}
	call := securityCalls(t, securityNode(t, fake))

	code, body, out := call("GET", "/api/security/fingerprints?limit=50", "")
	if code != http.StatusOK || out["tracked"] != true || len(out["fingerprints"].([]any)) != 2 {
		t.Fatalf("fingerprints: %d %s", code, body)
	}
	first := out["fingerprints"].([]any)[0].(map[string]any)
	if first["fingerprint"] != "7587a1ac9a4f17b4e4e5fe226716f4df" || first["seen"] != float64(1200) || first["rate"] != float64(40) || first["refused"] != true ||
		first["note"] != "the scraper of last night" || first["by"] != "rita" || first["until_unix"] != float64(1700604800) {
		t.Errorf("the first fingerprint: %v", first)
	}
	if second := out["fingerprints"].([]any)[1].(map[string]any); second["refused"] != false || second["until_unix"] != float64(0) || second["by"] != "" {
		t.Errorf("the second fingerprint: %v", second)
	}
	if len(fake.fpLimits) != 1 || fake.fpLimits[0] != 50 {
		t.Errorf("the node was asked for %v", fake.fpLimits)
	}
	// No frontend counts them: an empty list, never null, and tracked false.
	fake.untracked = true
	if code, body, out := call("GET", "/api/security/fingerprints", ""); code != http.StatusOK || out["tracked"] != false || !strings.Contains(body, `"fingerprints":[]`) {
		t.Errorf("fingerprints of a node that counts none: %d %s", code, body)
	}

	if code, body, _ := call("POST", "/api/security/fingerprints", `{"fingerprint":" cd08e31494f9531f560d64c695473da9 ","duration_seconds":604800,"note":"a scanner"}`); code != http.StatusOK {
		t.Fatalf("refuse: %d %s", code, body)
	}
	if got := fake.fpDecides[0]; got.GetFingerprint() != "cd08e31494f9531f560d64c695473da9" || !got.GetRefuse() || got.GetDurationSeconds() != 604800 || got.GetNote() != "a scanner" {
		t.Errorf("the node was asked to refuse %v", got)
	}
	if code, body, _ := call("POST", "/api/security/fingerprints", `{"fingerprint":"nonsense"}`); code != http.StatusBadRequest || !strings.Contains(body, "32 hexadecimal digits") {
		t.Errorf("refusing what isn't a fingerprint: %d %s", code, body)
	}

	if code, body, _ := call("DELETE", "/api/security/fingerprints?fingerprint=cd08e31494f9531f560d64c695473da9", ""); code != http.StatusOK {
		t.Fatalf("let in again: %d %s", code, body)
	}
	if got := fake.fpDecides[2]; got.GetFingerprint() != "cd08e31494f9531f560d64c695473da9" || got.GetRefuse() || got.GetDurationSeconds() != 0 {
		t.Errorf("the node was asked to let in %v", got)
	}
	if code, _, _ := call("DELETE", "/api/security/fingerprints", ""); code != http.StatusBadRequest || len(fake.fpDecides) != 3 {
		t.Errorf("let in again without a fingerprint: %d, %d calls to the node", code, len(fake.fpDecides))
	}
}

// A node without the extension says so as the other optional modules
// do - whether its image lacks the extension or its release is from
// before it: a state the page reads, not a 501.
func TestSecurityNotInTheImage(t *testing.T) {
	for name, node := range map[string]*store.Node{
		"an image without the extension": securityNode(t, &fakeSecurity{notInImage: true}),
		"a release from before it":       securityNode(t, nil),
	} {
		call := securityCalls(t, node)
		if code, body, st := call("GET", "/api/security/status", ""); code != http.StatusOK || st["state"] != "not_enabled" || st["mode"] != "off" || !strings.Contains(body, `"lists":[]`) {
			t.Errorf("%s, status: %d %s", name, code, body)
		}
	}
	call := securityCalls(t, securityNode(t, &fakeSecurity{notInImage: true}))
	if code, body, _ := call("GET", "/api/security/policy", ""); code != http.StatusBadRequest || !strings.Contains(body, "isn't in this node's image") {
		t.Errorf("the policy of a node without the extension: %d %s", code, body)
	}
	if code, body, _ := call("POST", "/api/security/decisions", `{"targets":["198.51.100.7"],"action":"block"}`); code != http.StatusBadRequest || !strings.Contains(body, "isn't in this node's image") {
		t.Errorf("a block on a node without the extension: %d %s", code, body)
	}
}

// tlsSecurityNode is a node the Controller dials for real - its own CA,
// a service credential - so a confirmation opens a connection of its own.
func tlsSecurityNode(t *testing.T, fake *fakeSecurity) *store.Node {
	t.Helper()
	dir := t.TempDir()
	b, err := pki.LoadOrBootstrap(dir, "localhost", []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	sc := pki.NewServerCert(b.CA, dir, b.ServerCert)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{GetCertificate: sc.GetCertificate, MinVersion: tls.VersionTLS13})))
	janusv1beta1.RegisterSecurityServiceServer(srv, fake)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	cert, key, err := b.CA.Issue(pki.IssueOptions{CommonName: "svc", Roles: []string{pki.RoleAdmin}})
	if err != nil {
		t.Fatal(err)
	}
	node := &store.Node{ID: "security-tls-" + t.Name(), Name: "lb1", Address: lis.Addr().String(), CACertPEM: b.CA.CertPEM, ServiceCertPEM: cert, ServiceKeyPEM: key}
	t.Cleanup(func() { closeNodeConn(node.ID) })
	return node
}

// A policy is applied on trial over the node's shared connection, then
// confirmed over one opened after it - the node refuses an older one -
// for the account that applied it.
func TestSecurityPolicyConfirmedOverANewConnection(t *testing.T) {
	fake := &fakeSecurity{trial: 20 * time.Second}
	node := tlsSecurityNode(t, fake)
	mux := http.NewServeMux()
	registerSecurityRoutes(mux, node)
	put := func(body string) (int, string, securityApplyResult) {
		t.Helper()
		r := httptest.NewRequest("PUT", "/api/security/policy", strings.NewReader(body))
		r = r.WithContext(WithUser(r.Context(), User{Name: "rita", Perms: []Perm{{Role: pki.RoleAdmin}}}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		var res securityApplyResult
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		return rec.Code, rec.Body.String(), res
	}

	code, body, res := put(`{"policy":"{\"mode\": \"block\"}","confirm_timeout_seconds":20}`)
	if code != http.StatusOK || !res.Accepted || !res.Confirmed || res.Error != "" || res.RevertAtUnix == 0 || len(res.Warnings) != 1 {
		t.Fatalf("apply: %d %s", code, body)
	}
	if got := fake.applies[0]; string(got.GetPolicy()) != `{"mode": "block"}` || got.GetValidateOnly() || got.GetConfirmTimeoutSeconds() != 20 {
		t.Errorf("the node was asked to apply %v", got)
	}
	if len(fake.applyPeers) != 1 || len(fake.confirmPeers) != 1 || fake.applyPeers[0] == fake.confirmPeers[0] {
		t.Errorf("applied over %v, confirmed over %v: the confirmation must come over a connection of its own", fake.applyPeers, fake.confirmPeers)
	}
	if fake.confirmUsers[0] != "rita" {
		t.Errorf("confirmed for %q, want the account that applied it", fake.confirmUsers[0])
	}

	// A policy the node refuses is neither on trial nor confirmed.
	code, body, res = put(`{"policy":"{\"mode\": \"blok\"}"}`)
	if code != http.StatusOK || res.Accepted || res.Confirmed || len(res.Errors) != 1 || len(fake.confirmPeers) != 1 {
		t.Errorf("a refused policy: %d %s, %d confirmations", code, body, len(fake.confirmPeers))
	}

	// One that can't be confirmed: the relay gives up shortly before the
	// node reverts, and says so with the node's reason.
	fake.trial = 4 * time.Second
	fake.confirmError = status.Error(codes.FailedPrecondition, "confirm over a new connection: this one was opened before the policy was applied")
	code, body, res = put(`{"policy":""}`)
	if code != http.StatusOK || !res.Accepted || res.Confirmed || !strings.Contains(res.Error, "the policy reverts by itself") || !strings.Contains(res.Error, "opened before the policy was applied") {
		t.Errorf("a policy that can't be confirmed: %d %s", code, body)
	}

	// A policy left on trial is confirmed on demand, over a new connection too.
	fake.confirmError = nil
	before := len(fake.confirmPeers)
	r := httptest.NewRequest("POST", "/api/security/policy/confirm", strings.NewReader("{}"))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK || len(fake.confirmPeers) != before+1 || fake.confirmPeers[before] == fake.applyPeers[0] {
		t.Errorf("confirm now: %d %s", rec.Code, rec.Body.String())
	}
	fake.confirmError = status.Error(codes.FailedPrecondition, "no security policy is on trial")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/security/policy/confirm", strings.NewReader("{}")))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "no security policy is on trial") {
		t.Errorf("confirm with nothing on trial: %d %s", rec.Code, rec.Body.String())
	}
}
