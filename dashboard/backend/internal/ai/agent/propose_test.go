package agent

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/provider"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
	pb "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/pki"
)

type stateNode struct {
	pb.UnimplementedHAProxyServiceServer
	mu  sync.Mutex
	got []*pb.ServerSetStateRequest
}

func (f *stateNode) ServerSetState(_ context.Context, r *pb.ServerSetStateRequest) (*emptypb.Empty, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, r)
	return &emptypb.Empty{}, nil
}

// changeEnv: env whose node may be changed, served by a fake.
type changeEnv struct{ env }

var operator = nodeproxy.User{Name: "alice", Perms: []nodeproxy.Perm{{Role: pki.RoleOperator}}}

func (changeEnv) Change(string) (*store.Node, nodeproxy.User, error) {
	return &store.Node{ID: "n1", Name: nodeName}, operator, nil
}

func serve(t *testing.T, id string, f pb.HAProxyServiceServer) {
	t.Helper()
	l := bufconn.Listen(1 << 20)
	s := grpc.NewServer()
	pb.RegisterHAProxyServiceServer(s, f)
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

func withProposals(t *testing.T, a *Agent, on bool) {
	t.Helper()
	s := a.Settings.Get()
	s.Policy.Proposals = on
	if _, err := a.Settings.Set(s); err != nil {
		t.Fatal(err)
	}
}

func hasTool(conv []string, name string) bool {
	for _, n := range conv {
		if n == name {
			return true
		}
	}
	return false
}

// Only with the policy, only for who may change something.
func TestProposalToolsOffered(t *testing.T) {
	a, _, conv := setup(t, false)
	if hasTool(conv.Tools, "propose_server_state") {
		t.Fatal("proposals offered with the policy off")
	}
	withProposals(t, a, true)
	if c, _ := a.Create("alice", "", "", false); hasTool(c.Tools, "propose_server_state") {
		t.Fatal("proposals offered to who may change nothing")
	}
	c, _ := a.Create("alice", "", "", true)
	if !hasTool(c.Tools, "propose_server_state") || !hasTool(c.Tools, "propose_haproxy_config") {
		t.Fatalf("tools: %v", c.Tools)
	}
}

// The assistant proposes; the user approves; the node gets it as the
// user; the assistant gets the outcome - and never the real address it
// was aliased from.
func TestProposalApproved(t *testing.T) {
	f := &stateNode{}
	serve(t, "n1", f)
	for _, pseudo := range []bool{false, true} {
		a, script, _ := setup(t, pseudo)
		withProposals(t, a, true)
		conv, err := a.Create("alice", "", "", true)
		if err != nil {
			t.Fatal(err)
		}
		node := nodeName
		if pseudo {
			node = "host1"
		}
		script.Steps = []provider.Step{
			{Text: "Draining it.", Calls: []provider.Call{provider.CallOf("p1", "propose_server_state", map[string]any{
				"node": node, "backend": "app", "server": "app1", "state": "drain", "reason": "its checks fail"})}},
			{Text: "Done."},
		}
		tr := turn("app1 on " + nodeName + " fails, drain it")
		tr.Env = changeEnv{}
		r, err := a.Ask(conv.ID, tr)
		if err != nil {
			t.Fatal(err)
		}
		// The card shows up; the user approves it.
		var card *proposals.Proposal
		for card == nil {
			evs, wake, done := r.Since(0)
			for _, e := range evs {
				if e.Type == "entry" && e.Entry.Kind == "proposal" {
					card = e.Entry.Proposal
				}
			}
			if card == nil {
				if done {
					t.Fatalf("no proposal: %+v", evs)
				}
				<-wake
			}
		}
		if card.State != proposals.Pending || card.NodeName != nodeName || !strings.Contains(card.Title, "app/app1 to drain") {
			t.Fatalf("card: %+v", card)
		}
		out, err := a.Board.Decide(context.Background(), "alice", card.ID, true, operator)
		if err != nil || out.State != proposals.Applied {
			t.Fatalf("decided: %+v %v", out, err)
		}
		evs := wait(t, r)
		if last := evs[len(evs)-1]; last.Type != "done" {
			t.Fatalf("ended with %+v", last)
		}
		f.mu.Lock()
		got := f.got[len(f.got)-1]
		f.mu.Unlock()
		if got.GetServer() != "app1" || got.GetState() != pb.ServerSetStateRequest_STATE_DRAIN {
			t.Fatalf("the node got %v", got)
		}
		sent, _ := json.Marshal(script.Got)
		if !strings.Contains(string(sent), "Approved by the user and applied") {
			t.Fatalf("the outcome didn't reach the assistant: %s", sent)
		}
		if pseudo && strings.Contains(string(sent), nodeName) {
			t.Fatalf("the real name reached the provider: %s", sent)
		}
		stored, _ := a.Store.Get("alice", conv.ID)
		var final *proposals.Proposal
		for _, e := range stored.Entries {
			if e.Kind == "proposal" {
				final = e.Proposal
			}
		}
		if final == nil || final.State != proposals.Applied {
			t.Fatalf("stored card: %+v", final)
		}
		// Once: approving again is refused.
		if _, err := a.Board.Decide(context.Background(), "alice", card.ID, true, operator); err == nil {
			t.Fatal("approved twice")
		}
	}
}

// The policy turned off meanwhile, or an alias no real value has:
// refused before anyone sees it.
func TestProposalRefused(t *testing.T) {
	a, script, _ := setup(t, true)
	withProposals(t, a, true)
	conv, _ := a.Create("alice", "", "", true)
	script.Steps = []provider.Step{
		{Calls: []provider.Call{provider.CallOf("p1", "propose_server_state", map[string]any{
			"node": "host1", "backend": "app", "server": "host9", "state": "drain", "reason": "x"})}},
		{Text: "I couldn't."},
	}
	tr := turn("drain it")
	tr.Env = changeEnv{}
	r, _ := a.Ask(conv.ID, tr)
	wait(t, r)
	sent, _ := json.Marshal(script.Got)
	if !strings.Contains(string(sent), "no real value has these aliases") {
		t.Fatalf("an alias went to the node: %s", sent)
	}
	withProposals(t, a, false)
	script.Steps = []provider.Step{
		{Calls: []provider.Call{provider.CallOf("p2", "propose_server_state", map[string]any{
			"node": "host1", "backend": "app", "server": "app1", "state": "drain", "reason": "x"})}},
		{Text: "Off."},
	}
	r, _ = a.Ask(conv.ID, tr)
	wait(t, r)
	sent, _ = json.Marshal(script.Got)
	if !strings.Contains(string(sent), "turned off") {
		t.Fatalf("proposed with the policy off: %s", sent)
	}
}
