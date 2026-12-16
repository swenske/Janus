package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/knowledge"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/nodecall"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
	pb "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/pki"
	"github.com/swenske/Janus/internal/rbac"
)

// What no tool may call: secrets, raw files, packets. Traffic from the
// node (Probe) only through a proposal: approved first.
var never = []string{
	pb.SystemService_PacketCapture_FullMethodName,
	pb.SystemService_Read_FullMethodName,
	pb.SystemService_Copy_FullMethodName,
	pb.SystemService_List_FullMethodName,
	pb.SystemService_StateExport_FullMethodName,
	pb.SystemService_GenerateClientConfiguration_FullMethodName,
	pb.SystemService_CertificateRequest_FullMethodName,
	pb.SystemService_LogForwardingGet_FullMethodName,
	pb.HAProxyService_MapGet_FullMethodName,
	pb.HAProxyService_FileGet_FullMethodName,
	pb.HAProxyService_ACMEGetConfig_FullMethodName,
	pb.NetworkService_VRRPGetConfig_FullMethodName,
	pb.NetworkService_BGPGetConfig_FullMethodName,
	pb.NetworkService_ConsulGetConfig_FullMethodName,
	pb.ClusterService_ClusterExport_FullMethodName,
}

func TestRegistry(t *testing.T) {
	all := All()
	if len(all) < 30 {
		t.Errorf("%d tools", len(all))
	}
	for i, tool := range all {
		if i > 0 && all[i-1].Name >= tool.Name {
			t.Errorf("not sorted: %s, %s", all[i-1].Name, tool.Name)
		}
		var s struct {
			Type                 string
			AdditionalProperties *bool
			Required             []string
			Properties           map[string]json.RawMessage
		}
		if err := json.Unmarshal(tool.Schema, &s); err != nil || s.Type != "object" || s.AdditionalProperties == nil || *s.AdditionalProperties {
			t.Errorf("%s: schema %s", tool.Name, tool.Schema)
		}
		for _, r := range s.Required {
			if _, ok := s.Properties[r]; !ok {
				t.Errorf("%s: requires %s, no such property", tool.Name, r)
			}
		}
		if tool.Online && (len(tool.RPCs) > 0 || tool.Effect != Read) {
			t.Errorf("%s: an online tool reads the internet only", tool.Name)
		}
		switch tool.Effect {
		case Read:
			if strings.HasPrefix(tool.Name, "propose_") {
				t.Errorf("%s: a proposal declared a read", tool.Name)
			}
		case Action:
			if !strings.HasPrefix(tool.Name, "propose_") {
				t.Errorf("%s: an action not named propose_", tool.Name)
			}
			for _, m := range tool.RPCs {
				if !slices.Contains(ProposeRPCs, m) {
					t.Errorf("%s may call %s, not among ProposeRPCs", tool.Name, m)
				}
			}
		default:
			t.Errorf("%s: effect %q", tool.Name, tool.Effect)
		}
		for _, m := range tool.RPCs {
			if _, ok := rbac.Required[m]; !ok {
				t.Errorf("%s: %s isn't an RPC", tool.Name, m)
			}
			if tool.Effect == Read && rbac.EffectOf(m) != rbac.EffectRead {
				t.Errorf("%s: a read calling %s (%s)", tool.Name, m, rbac.EffectOf(m))
			}
			if tool.Effect == Read && m == pb.SystemService_Probe_FullMethodName {
				t.Errorf("%s: a read sending traffic from the node", tool.Name)
			}
			for _, n := range never {
				// A capture only as a proposal an admin approves, its
				// packets summarized (propose_capture).
				if m == n && (tool.Name != "propose_capture" || m != pb.SystemService_PacketCapture_FullMethodName) {
					t.Errorf("%s calls %s", tool.Name, m)
				}
			}
		}
	}
}

type env struct {
	node   *store.Node
	user   nodeproxy.User
	learnt *[]string
}

func (e env) Learn(secrets ...string) {
	if e.learnt != nil {
		*e.learnt = append(*e.learnt, secrets...)
	}
}

func (e env) Nodes() []NodeInfo       { return []NodeInfo{{ID: e.node.ID, Name: e.node.Name}} }
func (e env) Clusters() []ClusterInfo { return nil }
func (e env) Node(string) (*store.Node, nodeproxy.User, error) {
	return e.node, e.user, nil
}

func (e env) Change(string) (*store.Node, nodeproxy.User, error) {
	return e.node, e.user, nil
}

func (env) Docs() *knowledge.Index {
	x, err := knowledge.Load()
	if err != nil {
		panic(err)
	}
	return x
}

type fakeHAProxy struct {
	pb.UnimplementedHAProxyServiceServer
	calls int
}

const realConfig = `global
    stats socket /run/janus/haproxy-admin.sock mode 600 level admin
userlist admins
    user ops password $6$s3cr3tHash$abcdef
frontend stats
    bind :8404
    stats enable
    stats auth admin:Sup3rS3cret
    http-request set-header Authorization "Bearer tok-abc123456789"
`

func (f *fakeHAProxy) GetConfig(context.Context, *emptypb.Empty) (*pb.GetConfigResponse, error) {
	f.calls++
	return &pb.GetConfigResponse{Config: []byte(realConfig)}, nil
}

// fakeNode serves f as node id's connection.
func fakeNode(t *testing.T, id string, f pb.HAProxyServiceServer) {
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

func TestHAProxyConfigIsAlwaysMasked(t *testing.T) {
	f := &fakeHAProxy{}
	fakeNode(t, "n-config", f)
	admin := nodeproxy.User{Name: "alice", Perms: []nodeproxy.Perm{{Role: pki.RoleAdmin}}}
	tool, _ := Get("haproxy_config")
	var learnt []string
	out, err := tool.Run(context.Background(), env{&store.Node{ID: "n-config", Name: "edge-1"}, admin, &learnt}, json.RawMessage(`{"node":"edge-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"Sup3rS3cret", "s3cr3tHash", "tok-abc123456789"} {
		if strings.Contains(out, secret) {
			t.Errorf("an admin's config gave %q to the model:\n%s", secret, out)
		}
		if !strings.Contains(strings.Join(learnt, "\n"), secret) {
			t.Errorf("the conversation didn't learn %q: %q", secret, learnt)
		}
	}
	if !strings.Contains(out, "    8  ") || !strings.Contains(out, "9 lines") {
		t.Errorf("lines not numbered:\n%s", out)
	}
	out, _ = tool.Run(context.Background(), env{&store.Node{ID: "n-config"}, admin, nil}, json.RawMessage(`{"node":"x","from_line":5,"to_line":6}`))
	if !strings.Contains(out, "(lines 5-6)") || strings.Contains(out, "userlist") {
		t.Errorf("range:\n%s", out)
	}
}

func TestRefusedBeforeTheNode(t *testing.T) {
	f := &fakeHAProxy{}
	fakeNode(t, "n-refused", f)
	networkOnly := nodeproxy.User{Name: "bob", Perms: []nodeproxy.Perm{{Role: pki.RoleAdmin, Domains: []string{"network"}}}}
	tool, _ := Get("haproxy_config")
	_, err := tool.Run(context.Background(), env{&store.Node{ID: "n-refused"}, networkOnly, nil}, json.RawMessage(`{"node":"x"}`))
	var d nodecall.DeniedError
	if !errors.As(err, &d) || f.calls != 0 {
		t.Fatalf("err %v, node called %d times", err, f.calls)
	}
	if !strings.Contains(err.Error(), "refused for you on this node") {
		t.Errorf("message %q", err)
	}
	_, err = tool.Run(context.Background(), env{&store.Node{ID: "n-refused"}, nodeproxy.Automation, nil}, json.RawMessage(`{"node":"x"}`))
	if !errors.Is(err, nodecall.ErrNoUser) || f.calls != 0 {
		t.Fatalf("as the Controller: err %v, node called %d times", err, f.calls)
	}
}

func TestStrictInput(t *testing.T) {
	tool, _ := Get("haproxy_config")
	for _, in := range []string{`{"node":"x","extra":1}`, `{"node":1}`, `{"node":"x"} {}`} {
		if _, err := tool.Run(context.Background(), env{node: &store.Node{}}, json.RawMessage(in)); !errors.Is(err, ErrInput) {
			t.Errorf("%s: %v", in, err)
		}
	}
}

func TestDocsTools(t *testing.T) {
	e := env{node: &store.Node{}}
	search, _ := Get("docs_search")
	out, err := search.Run(context.Background(), e, json.RawMessage(`{"query":"timeout http-keep-alive","source":"haproxy","haproxy_branch":"3.2"}`))
	if err != nil || !strings.Contains(out, "https://docs.haproxy.org/3.2/configuration.html#4.2-timeout%20http-keep-alive") {
		t.Fatalf("%v: %.400s", err, out)
	}
	var rs []DocResult
	if err := json.Unmarshal([]byte(out), &rs); err != nil || len(rs) == 0 {
		t.Fatal(err)
	}
	read, _ := Get("docs_read")
	whole, err := read.Run(context.Background(), e, json.RawMessage(`{"id":"`+rs[0].ID+`"}`))
	if err != nil || len(whole) <= len(out)/len(rs) {
		t.Errorf("docs_read: %v, %d bytes", err, len(whole))
	}
	kw, _ := Get("haproxy_keyword")
	out, err = kw.Run(context.Background(), e, json.RawMessage(`{"name":"show info","branch":"3.0"}`))
	if err != nil || !strings.Contains(out, "management.html#9.3-show%20info") {
		t.Errorf("show info: %v %.300s", err, out)
	}
	out, _ = kw.Run(context.Background(), e, json.RawMessage(`{"name":"timeout keepalive"}`))
	if !strings.Contains(out, "near:") {
		t.Errorf("unknown keyword: %.300s", out)
	}
}

func TestCap(t *testing.T) {
	if got := Cap(strings.Repeat("é", 10), 4); !strings.HasPrefix(got, "éééé\n[cut: 6 more") {
		t.Errorf("%q", got)
	}
}
