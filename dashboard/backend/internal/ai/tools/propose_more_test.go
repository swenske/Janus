package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/redact"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
	pb "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/pki"
)

func fakeSystemNode(t *testing.T, id string, f pb.SystemServiceServer) {
	t.Helper()
	l := bufconn.Listen(1 << 20)
	s := grpc.NewServer()
	pb.RegisterSystemServiceServer(s, f)
	go func() { _ = s.Serve(l) }()
	t.Cleanup(s.Stop)
	cc, err := grpc.NewClient("passthrough:///"+id,
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return l.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cc.Close() })
	nodeproxy.SetConnForTests(id, cc)
}

type sysctlNode struct {
	pb.UnimplementedSystemServiceServer
	mu                   sync.Mutex
	value                string
	trial                *pb.SysctlTrial
	applied              []*pb.SysctlApplyRequest
	confirmed, cancelled int
}

func (f *sysctlNode) SysctlList(context.Context, *emptypb.Empty) (*pb.SysctlListResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &pb.SysctlListResponse{Managed: true, Trial: f.trial, Parameters: []*pb.SysctlParameter{
		{Name: "net.core.somaxconn", Value: f.value, DefaultValue: "4096"},
		{Name: "net.ipv4.tcp_mem", Value: "1 2 3", Recommendation: &pb.SysctlRecommendation{Value: "4 5 6", RuleId: "tcp_mem.follow_memory"}},
	}}, nil
}

func (f *sysctlNode) SysctlApply(_ context.Context, r *pb.SysctlApplyRequest) (*pb.SysctlApplyResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := r.GetChanges()[0]
	if c.GetValue() == "99999999" {
		return &pb.SysctlApplyResponse{Errors: []*pb.SysctlFieldError{{Name: c.GetName(), Message: "above 65535"}}}, nil
	}
	if r.GetValidateOnly() {
		return &pb.SysctlApplyResponse{Accepted: true, Changes: []*pb.SysctlChange{{Name: c.GetName(), OldValue: f.value, NewValue: c.GetValue()}}}, nil
	}
	f.applied = append(f.applied, r)
	now := time.Now()
	f.trial = &pb.SysctlTrial{StartedUnix: now.Unix(), RevertAtUnix: now.Add(10 * time.Minute).Unix(), HaproxyReloaded: true}
	f.value = c.GetValue()
	return &pb.SysctlApplyResponse{Accepted: true, Trial: f.trial}, nil
}

func (f *sysctlNode) SysctlCancel(context.Context, *emptypb.Empty) (*pb.SysctlTrialResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled++
	f.trial, f.value = nil, "4096"
	return &pb.SysctlTrialResponse{}, nil
}

type followed struct{ *decider }

func (followed) SysctlFollowed(string) bool { return true }

func TestProposeSysctl(t *testing.T) {
	f := &sysctlNode{value: "4096"}
	fakeSystemNode(t, "n-sysctl", f)
	defer func(c func(context.Context, *store.Node) error) { confirmSysctl = c }(confirmSysctl)
	var confirmedAs []string
	confirmSysctl = func(ctx context.Context, _ *store.Node) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		confirmedAs = append(confirmedAs, nodeproxy.UserOf(ctx).Name)
		f.confirmed++
		f.trial = nil
		return nil
	}
	node := &store.Node{ID: "n-sysctl", Name: "edge-1"}
	admin := nodeproxy.User{Name: "alice", Perms: []nodeproxy.Perm{{Role: pki.RoleAdmin}}}
	operator := nodeproxy.User{Name: "olga", Perms: []nodeproxy.Perm{{Role: pki.RoleOperator}}}
	tool, _ := Get("propose_sysctl")
	in := func(name, value string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"node": "edge-1", "reason": "accept queue overflows", "changes": []map[string]string{{"name": name, "value": value}}})
		return b
	}

	d := &decider{env: env{node: node, user: operator}, board: &proposals.Board{}, approve: true, as: admin}
	if _, err := tool.Run(context.Background(), d, in("net.core.somaxconn", "8192")); err == nil || !strings.Contains(err.Error(), "may not change") {
		t.Fatalf("an operator's: %v", err)
	}

	d.user = admin
	out, err := tool.Run(context.Background(), d, in("net.core.somaxconn", "8192"))
	if err != nil || !strings.Contains(out, "on trial on edge-1") || !strings.Contains(out, "stays only if the user confirms it") {
		t.Fatalf("approved: %q %v", out, err)
	}
	if len(f.applied) != 1 || f.applied[0].GetConfirmTimeoutSeconds() != 600 || !f.applied[0].GetReloadHaproxy() || f.value != "8192" {
		t.Fatalf("applied: %v", f.applied)
	}
	card := d.seen[0]
	if card.Kind != "sysctl" || !strings.Contains(card.Change, "- net.core.somaxconn = 4096\n+ net.core.somaxconn = 8192") {
		t.Fatalf("card: %+v", card)
	}
	got, err := d.board.Settle(context.Background(), "olga", card.ID, true, admin)
	if err != nil || got.Trial.Settled != "confirmed" || f.confirmed != 1 || len(confirmedAs) != 1 || confirmedAs[0] != "alice" {
		t.Fatalf("confirmed: %+v %v (%d, as %v)", got, err, f.confirmed, confirmedAs)
	}

	// Another trial joined it: neither confirmed nor undone from here.
	if _, err := tool.Run(context.Background(), d, in("net.core.somaxconn", "16384")); err != nil {
		t.Fatal(err)
	}
	second := d.seen[1]
	f.mu.Lock()
	f.trial.StartedUnix++
	f.mu.Unlock()
	if _, err := d.board.Settle(context.Background(), "olga", second.ID, false, admin); err == nil || !strings.Contains(err.Error(), "changed since") || f.cancelled != 0 {
		t.Fatalf("someone else's trial undone: %v", err)
	}
	f.mu.Lock()
	f.trial.StartedUnix--
	f.mu.Unlock()

	// A trial runs: nothing proposed meanwhile.
	if _, err := tool.Run(context.Background(), d, in("net.core.somaxconn", "2048")); err == nil || !strings.Contains(err.Error(), "already runs") {
		t.Fatalf("over a trial: %v", err)
	}
	if got, err := d.board.Settle(context.Background(), "olga", second.ID, false, admin); err != nil || got.Trial.Settled != "undone" || f.cancelled != 1 || f.value != "4096" {
		t.Fatalf("undone: %+v %v", got, err)
	}

	// What the node refuses, what it hasn't, what auto-scaling follows.
	if _, err := tool.Run(context.Background(), d, in("net.core.somaxconn", "99999999")); err == nil || !strings.Contains(err.Error(), "above 65535") {
		t.Fatalf("out of bounds: %v", err)
	}
	if _, err := tool.Run(context.Background(), d, in("kernel.panic", "1")); err == nil {
		t.Fatal("a parameter the node hasn't")
	}
	if _, err := tool.Run(context.Background(), followed{d}, in("net.ipv4.tcp_mem", "7 8 9")); err == nil || !strings.Contains(err.Error(), "auto-scaling") {
		t.Fatalf("followed by auto-scaling: %v", err)
	}
	if len(f.applied) != 2 {
		t.Fatalf("applied %d times", len(f.applied))
	}
}

type probeNode struct {
	pb.UnimplementedSystemServiceServer
	got *pb.ProbeRequest
}

func (f *probeNode) Probe(r *pb.ProbeRequest, s pb.SystemService_ProbeServer) error {
	f.got = r
	if strings.Contains(r.GetTarget(), "shop.invalid") && r.GetConnectTo() == "" {
		_ = s.Send(&pb.ProbeEvent{Stage: "dns", Ok: false, Message: "lookup shop.invalid: no such host"})
		return s.Send(&pb.ProbeEvent{Stage: "done", Message: "lookup shop.invalid: no such host"})
	}
	_ = s.Send(&pb.ProbeEvent{Stage: "dns", Ok: true, ElapsedMs: 1.5, Detail: &pb.ProbeEvent_Dns{Dns: &pb.ProbeDNS{Name: "api.example.com", Type: "A", Server: "10.0.0.53:53", Records: []string{"192.0.2.10"}}}})
	_ = s.Send(&pb.ProbeEvent{Stage: "tls", Ok: true, ElapsedMs: 3, Detail: &pb.ProbeEvent_Tls{Tls: &pb.ProbeTLS{
		ServerName: "api.example.com", Version: "TLS 1.3", Cipher: "TLS_AES_128_GCM_SHA256", Alpn: "http/1.1", Verified: true,
		Chain: []*pb.ProbeCert{{Subject: "CN=api.example.com", Issuer: "CN=R11", DnsNames: []string{"api.example.com"}, Ips: []string{"192.0.2.10"}, Sha256: "ab12cd"}},
	}}})
	_ = s.Send(&pb.ProbeEvent{Stage: "http", Ok: true, ElapsedMs: 20, Detail: &pb.ProbeEvent_Http{Http: &pb.ProbeHTTP{
		Status: 503, StatusText: "Service Unavailable", Proto: "HTTP/1.1",
		Headers:       []*pb.ProbeHeader{{Name: "Set-Cookie", Value: "sid=abc"}, {Name: "Server", Value: "haproxy"}, {Name: "Retry-After", Value: "30"}, {Name: "X-Session-Token", Value: "tok"}},
		BodyPreview:   "<html>no server\navailable</html>",
		BodyBytes:     1 << 20,
		BodyTruncated: true,
	}}})
	return s.Send(&pb.ProbeEvent{Stage: "done", Message: "HTTP 503"})
}

func TestProposeProbe(t *testing.T) {
	f := &probeNode{}
	fakeSystemNode(t, "n-probe", f)
	node := &store.Node{ID: "n-probe", Name: "edge-2"}
	tool, _ := Get("propose_probe")
	in := json.RawMessage(`{"node":"edge-2","kind":"http","target":"https://api.example.com/health","reason":"is the backend up from here?"}`)

	reader := nodeproxy.User{Name: "rita", Perms: []nodeproxy.Perm{{Role: pki.RoleReader}}}
	d := &decider{env: env{node: node, user: reader}, board: &proposals.Board{}, approve: true}
	if _, err := tool.Run(context.Background(), d, in); err == nil || f.got != nil {
		t.Fatalf("a reader's: %v", err)
	}
	d.user = nodeproxy.User{Name: "olga", Perms: []nodeproxy.Perm{{Role: pki.RoleOperator}}}
	if _, err := tool.Run(context.Background(), d, json.RawMessage(`{"node":"edge-2","kind":"http","target":"https://u:p@api.example.com/","reason":"x"}`)); err == nil {
		t.Fatal("credentials in the target")
	}

	d.approve = false
	out, err := tool.Run(context.Background(), d, in)
	if err != nil || !strings.Contains(out, "rejected") || f.got != nil {
		t.Fatalf("rejected: %q %v %v", out, err, f.got)
	}
	d.approve = true
	out, err = tool.Run(context.Background(), d, in)
	if err != nil || f.got.GetTarget() != "https://api.example.com/health" || f.got.GetKind() != "http" {
		t.Fatalf("approved: %q %v %v", out, err, f.got)
	}
	for _, want := range []string{"http test to https://api.example.com/health from edge-2", "dns ok 1.5 ms: A api.example.com @10.0.0.53:53: 192.0.2.10",
		"503 Service Unavailable HTTP/1.1", "Server: haproxy", "Retry-After: 30", "the body is longer", "IPs 192.0.2.10, SHA-256 ab12cd",
		"done failed 0.0 ms: HTTP 503"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "sid=abc") || strings.Contains(out, "tok") {
		t.Errorf("a cookie or a token in:\n%s", out)
	}
	card := d.seen[len(d.seen)-1]
	if card.Kind != "probe" || !strings.Contains(card.Notes[0], "an HTTP request") || !strings.Contains(card.Change, "target: https://api.example.com/health") {
		t.Fatalf("card: %+v", card)
	}

	// The options: ALPN, headers, the ping's interval - on the card, sent
	// as given; a credential never.
	_, err = tool.Run(context.Background(), d, json.RawMessage(`{"node":"edge-2","kind":"http","target":"https://192.0.2.10/","alpn":["h2"],`+
		`"headers":[{"name":"Host","value":"shop.example"},{"name":"User-Agent","value":"janus-check"}],"reason":"which site answers?"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.got; len(got.GetAlpn()) != 1 || got.GetAlpn()[0] != "h2" || len(got.GetHeaders()) != 2 || got.GetHeaders()[0].GetValue() != "shop.example" {
		t.Fatalf("sent: %v", got)
	}
	card = d.seen[len(d.seen)-1]
	for _, want := range []string{"ALPN: h2\n", "header: Host: shop.example\n", "header: User-Agent: janus-check\n"} {
		if !strings.Contains(card.Change, want) {
			t.Errorf("no %q on the card:\n%s", want, card.Change)
		}
	}
	if _, err := tool.Run(context.Background(), d, json.RawMessage(`{"node":"edge-2","kind":"ping","target":"192.0.2.10","count":5,"interval_ms":250,"reason":"loss?"}`)); err != nil || f.got.GetIntervalMs() != 250 {
		t.Fatalf("ping interval: %v %v", err, f.got)
	}
	if !strings.Contains(d.seen[len(d.seen)-1].Change, "interval (ms): 250\n") {
		t.Errorf("card: %s", d.seen[len(d.seen)-1].Change)
	}
	before := len(d.seen)
	for _, h := range []string{
		`{"name":"Authorization","value":"Bearer x"}`, `{"name":"Cookie","value":"a=b"}`, `{"name":"X-Api-Key","value":"k"}`,
		`{"name":"X-Auth-Token","value":"t"}`, `{"name":"Host","value":"a\r\nX: y"}`, `{"name":"X-Thing","value":"<redacted>"}`,
		`{"name":"X-Thing","value":"` + redact.Mark + `"}`, `{"name":"Bad Name","value":"v"}`,
	} {
		_, err := tool.Run(context.Background(), d, json.RawMessage(`{"node":"edge-2","kind":"http","target":"https://192.0.2.10/","headers":[`+h+`],"reason":"r"}`))
		if !errors.Is(err, ErrInput) {
			t.Errorf("%s: %v", h, err)
		}
	}
	if len(d.seen) != before {
		t.Fatal("a card for a refused header")
	}

	// A site's name the node can't resolve: the result says connect_to
	// is the way to test one of its servers; not once it's given.
	out, err = tool.Run(context.Background(), d, json.RawMessage(`{"node":"edge-2","kind":"http","target":"http://shop.invalid/","reason":"does it answer for the site?"}`))
	if err != nil || !strings.Contains(out, "propose the test again with connect_to") {
		t.Fatalf("no hint: %v\n%s", err, out)
	}
	out, err = tool.Run(context.Background(), d, json.RawMessage(`{"node":"edge-2","kind":"http","target":"http://shop.invalid/","connect_to":"192.0.2.10:8080","reason":"r"}`))
	if err != nil || strings.Contains(out, "connect_to =") || f.got.GetConnectTo() != "192.0.2.10:8080" {
		t.Fatalf("with connect_to: %v\n%s", err, out)
	}
}
