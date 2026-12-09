package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"net"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
	pb "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/pki"
)

// applyNode is a node whose haproxy.cfg changes: validated, applied
// over the SHA-256 given.
type applyNode struct {
	pb.UnimplementedHAProxyServiceServer
	mu       sync.Mutex
	cfg      string
	applied  int
	invalid  bool
	stateSet *pb.ServerSetStateRequest
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func (f *applyNode) GetConfig(context.Context, *emptypb.Empty) (*pb.GetConfigResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &pb.GetConfigResponse{Config: []byte(f.cfg), Sha256: sum(f.cfg)}, nil
}

func (f *applyNode) ValidateConfig(context.Context, *pb.ValidateConfigRequest) (*pb.ValidateConfigResponse, error) {
	if f.invalid {
		return &pb.ValidateConfigResponse{Errors: []string{"[ALERT] parsing [haproxy.cfg:7]: unknown keyword 'bogus'"}}, nil
	}
	return &pb.ValidateConfigResponse{Valid: true}, nil
}

func (f *applyNode) ApplyConfig(req *pb.ApplyConfigRequest, stream pb.HAProxyService_ApplyConfigServer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.GetExpectedSha256() != sum(f.cfg) {
		return status.Error(codes.FailedPrecondition, "the configuration changed since it was read")
	}
	f.cfg = string(req.GetConfig())
	f.applied++
	return stream.Send(&pb.ApplyConfigResponse{Stage: "done", Accepted: true, BaseChecked: true})
}

func (f *applyNode) ServerSetState(_ context.Context, req *pb.ServerSetStateRequest) (*emptypb.Empty, error) {
	f.stateSet = req
	return &emptypb.Empty{}, nil
}

// decider approves or rejects each proposal at once, as the board's
// author; before, it may change the node behind the proposal's back.
type decider struct {
	env
	board   *proposals.Board
	approve bool
	before  func()
	seen    []proposals.Proposal
	as      nodeproxy.User // who decides; an operator when unset
	final   proposals.Proposal
}

func (d *decider) Propose(ctx context.Context, p proposals.Proposal, apply proposals.Apply, _ string) (proposals.Proposal, error) {
	p = d.board.Open("olga", p, apply, func(proposals.Proposal) {})
	d.seen = append(d.seen, p)
	go func() {
		if d.before != nil {
			d.before()
		}
		u := d.as
		if u.Name == "" {
			u = nodeproxy.User{Name: "olga", Perms: []nodeproxy.Perm{{Role: pki.RoleOperator}}}
		}
		_, _ = d.board.Decide(context.Background(), "olga", p.ID, d.approve, u)
	}()
	d.final = d.board.Await(ctx, p.ID)
	return d.final, nil
}

func TestProposeHAProxyConfig(t *testing.T) {
	f := &applyNode{cfg: realConfig}
	fakeNode(t, "n-prop", f)
	node := &store.Node{ID: "n-prop", Name: "edge-1"}
	tool, _ := Get("propose_haproxy_config")
	in := func(old, new string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"node": "edge-1", "reason": "stats on another port", "edits": []map[string]string{{"old": old, "new": new}}})
		return b
	}
	d := &decider{env: env{node: node, user: nodeproxy.User{Name: "olga", Perms: []nodeproxy.Perm{{Role: pki.RoleOperator}}}}, board: &proposals.Board{}, approve: true}

	out, err := tool.Run(context.Background(), d, in("    bind :8404\n", "    bind :8405\n"))
	if err != nil || !strings.Contains(out, "Approved by the user and applied") {
		t.Fatalf("approved: %q %v", out, err)
	}
	if f.applied != 1 || !strings.Contains(f.cfg, "bind :8405") || !strings.Contains(f.cfg, "Sup3rS3cret") {
		t.Fatalf("applied %d: %s", f.applied, f.cfg)
	}
	card := d.seen[0]
	if !strings.Contains(card.Change, "-    bind :8404") || !strings.Contains(card.Change, "+    bind :8405") || strings.Contains(card.Change, "Sup3rS3cret") || card.Why != "stats on another port" {
		t.Fatalf("card: %+v", card)
	}

	// Someone applied another configuration meanwhile: not applied.
	d.before = func() {
		f.mu.Lock()
		f.cfg += "# someone's change\n"
		f.mu.Unlock()
	}
	out, err = tool.Run(context.Background(), d, in("    bind :8405\n", "    bind :8406\n"))
	if err != nil || !strings.Contains(out, "not applied") || strings.Contains(f.cfg, "8406") {
		t.Fatalf("changed meanwhile: %q %v", out, err)
	}
	d.before = nil

	// Rejected: nothing.
	d.approve = false
	out, _ = tool.Run(context.Background(), d, in("    bind :8405\n", "    bind :8407\n"))
	if !strings.Contains(out, "rejected") || strings.Contains(f.cfg, "8407") {
		t.Fatalf("rejected: %q", out)
	}

	// Refused before anyone sees it: a secret line, HAProxy's no.
	n := len(d.seen)
	if _, err := tool.Run(context.Background(), d, in("    stats auth admin:<redacted>\n", "    stats auth admin:x\n")); err == nil {
		t.Fatal("a secret line was proposed")
	}
	f.invalid = true
	if _, err := tool.Run(context.Background(), d, in("    bind :8405\n", "    bogus\n")); err == nil || !strings.Contains(err.Error(), "unknown keyword") {
		t.Fatalf("HAProxy's refusal: %v", err)
	}
	if len(d.seen) != n {
		t.Fatal("a refused edit reached the user")
	}
	// No proposer: no proposal.
	if _, err := tool.Run(context.Background(), d.env, in("    bind :8405\n", "    bind :8408\n")); err == nil {
		t.Fatal("proposed without a proposer")
	}
}

// A cluster that manages haproxy.cfg: refused before the user sees it.
type memberNode struct {
	pb.UnimplementedClusterServiceServer
}

func (memberNode) ClusterGet(context.Context, *emptypb.Empty) (*pb.ClusterInfo, error) {
	return &pb.ClusterInfo{Member: true, Name: "edge", Managed: []string{"haproxy", "files"}}, nil
}

func TestProposeRefusedOnAClusterMember(t *testing.T) {
	l := bufconn.Listen(1 << 20)
	s := grpc.NewServer()
	pb.RegisterHAProxyServiceServer(s, &applyNode{cfg: realConfig})
	pb.RegisterClusterServiceServer(s, memberNode{})
	go func() { _ = s.Serve(l) }()
	t.Cleanup(s.Stop)
	cc, err := grpc.NewClient("passthrough:///n-member",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return l.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cc.Close() })
	nodeproxy.SetConnForTests("n-member", cc)
	d := &decider{env: env{node: &store.Node{ID: "n-member", Name: "edge-1"}, user: nodeproxy.User{Name: "olga", Perms: []nodeproxy.Perm{{Role: pki.RoleOperator}}}}, board: &proposals.Board{}, approve: true}
	tool, _ := Get("propose_haproxy_config")
	_, err = tool.Run(context.Background(), d, json.RawMessage(`{"node":"edge-1","reason":"x","edits":[{"old":"    bind :8404\n","new":"    bind :8405\n"}]}`))
	if err == nil || !strings.Contains(err.Error(), "cluster edge") || len(d.seen) != 0 {
		t.Fatalf("a cluster's haproxy.cfg proposed: %v", err)
	}
}

func TestProposeServerState(t *testing.T) {
	f := &applyNode{cfg: realConfig}
	fakeNode(t, "n-state", f)
	d := &decider{env: env{node: &store.Node{ID: "n-state", Name: "edge-2"}, user: nodeproxy.User{Name: "olga", Perms: []nodeproxy.Perm{{Role: pki.RoleOperator}}}}, board: &proposals.Board{}, approve: true}
	tool, _ := Get("propose_server_state")
	out, err := tool.Run(context.Background(), d, json.RawMessage(`{"node":"edge-2","backend":"app","server":"app1","state":"drain","reason":"its checks fail"}`))
	if err != nil || !strings.Contains(out, "applied") || f.stateSet.GetState() != pb.ServerSetStateRequest_STATE_DRAIN || f.stateSet.GetServer() != "app1" {
		t.Fatalf("%q %v %v", out, err, f.stateSet)
	}
	if _, err := tool.Run(context.Background(), d, json.RawMessage(`{"node":"edge-2","backend":"app","server":"app1","state":"down","reason":"x"}`)); err == nil {
		t.Fatal("a state that isn't one")
	}
}
