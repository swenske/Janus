package apicompat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/emptypb"

	alpha "github.com/swenske/Janus/gen/janus/v1alpha1"
	beta "github.com/swenske/Janus/gen/janus/v1beta1"
)

func TestCanonical(t *testing.T) {
	for in, want := range map[string]string{
		"/janus.v1alpha1.SystemService/Version": "/janus.v1beta1.SystemService/Version",
		"/janus.v1beta1.SystemService/Version":  "/janus.v1beta1.SystemService/Version",
		"/grpc.health.v1.Health/Check":          "/grpc.health.v1.Health/Check",
		"/janus.v1alpha10.X/Y":                  "/janus.v1alpha10.X/Y",
	} {
		if got := Canonical(in); got != want {
			t.Errorf("Canonical(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Short("/janus.v1alpha1.HAProxyService/ApplyConfig"); got != "HAProxyService/ApplyConfig" {
		t.Errorf("Short = %q", got)
	}
}

// alphaProtos is api/proto/janus/v1alpha1 as the beta froze it: older
// janusctl, Controllers and orchestrators' own stubs were built from
// these bytes, and nodes serve them for the whole beta
// (docs/private-cloud/compatibility.md). Never change them: a change
// belongs in v1beta1.
var alphaProtos = map[string]string{
	"access.proto":    "95c5b2e4595b4ffb91bb26c831335653fe6fc1fd471c4aed0ae4744c9f362f51",
	"cluster.proto":   "96cc52fd791fa3775cae5e6a5106cd6fa59ac324dd128eabe06d54237b10bb3c",
	"common.proto":    "95e065576ad78ea3c580bee5e94da15229004aab919d391c6d9a934105218771",
	"haproxy.proto":   "94f377a1a7c32a45dd35241d1ca383ecc85372f801c22aab4fa5818b90933086",
	"lifecycle.proto": "d34fe5afd5c0b7a8b522b310be2ebc614d5e1b2926b1203a0c176ecd44637525",
	"network.proto":   "a58204cfb103ef7102eb698296f7669fc4b3cd4849891f84cf0890b032cd1caf",
	"pairing.proto":   "5c4771f92064b38cac962005ec8cff89e59e5d20c6abf5701ab470b8cd8e6e0e",
	"system.proto":    "dbcfc136ec72a6e30a7af06e324fc6a68a9ddbb855035195725a53bc0bfc173b",
}

func TestAlphaFrozen(t *testing.T) {
	dir := "../../api/proto/janus/v1alpha1"
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
		want, ok := alphaProtos[e.Name()]
		if !ok {
			t.Errorf("%s/%s: a new file in the frozen v1alpha1 package - it belongs in v1beta1", dir, e.Name())
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != want {
			t.Errorf("%s/%s changed: v1alpha1 is frozen - make the change in v1beta1", dir, e.Name())
		}
	}
	for name := range alphaProtos {
		if !slices.Contains(names, name) {
			t.Errorf("%s/%s is gone: nodes serve v1alpha1 for the whole beta", dir, name)
		}
	}
}

// TestAlphaIsASubsetOfBeta keeps the alias true as v1beta1 grows: every
// v1alpha1 call, message, field and enum value has its twin in v1beta1 -
// same name, same number, same kind - so a v1alpha1 client's bytes mean
// the same to a node that decodes them as v1beta1, in binary and in JSON.
func TestAlphaIsASubsetOfBeta(t *testing.T) {
	n := 0
	protoregistry.GlobalFiles.RangeFilesByPackage(Alpha, func(fd protoreflect.FileDescriptor) bool {
		n++
		path := strings.Replace(fd.Path(), "janus/v1alpha1/", "janus/v1beta1/", 1)
		bfd, err := protoregistry.GlobalFiles.FindFileByPath(path)
		if err != nil {
			t.Errorf("%s has no v1beta1 twin %s", fd.Path(), path)
			return true
		}
		compareMessages(t, fd.Messages(), bfd.Messages())
		compareEnums(t, fd.Enums(), bfd.Enums())
		for i := 0; i < fd.Services().Len(); i++ {
			s := fd.Services().Get(i)
			bs := bfd.Services().ByName(s.Name())
			if bs == nil {
				t.Errorf("service %s has no v1beta1 twin", s.FullName())
				continue
			}
			for j := 0; j < s.Methods().Len(); j++ {
				m := s.Methods().Get(j)
				bm := bs.Methods().ByName(m.Name())
				switch {
				case bm == nil:
					t.Errorf("%s has no v1beta1 twin", m.FullName())
				case m.IsStreamingClient() != bm.IsStreamingClient() || m.IsStreamingServer() != bm.IsStreamingServer():
					t.Errorf("%s streams otherwise in v1beta1", m.FullName())
				case twin(m.Input().FullName()) != bm.Input().FullName() || twin(m.Output().FullName()) != bm.Output().FullName():
					t.Errorf("%s takes or returns another message in v1beta1", m.FullName())
				}
			}
		}
		return true
	})
	if n != len(alphaProtos) {
		t.Errorf("%d v1alpha1 files registered, want %d", n, len(alphaProtos))
	}
}

// twin is a v1alpha1 type's v1beta1 name; others (google.protobuf.Empty)
// as they are.
func twin(name protoreflect.FullName) protoreflect.FullName {
	if rest, ok := strings.CutPrefix(string(name), Alpha+"."); ok {
		return protoreflect.FullName(Beta + "." + rest)
	}
	return name
}

func compareMessages(t *testing.T, a, b protoreflect.MessageDescriptors) {
	t.Helper()
	for i := 0; i < a.Len(); i++ {
		m := a.Get(i)
		bm := b.ByName(m.Name())
		if bm == nil {
			t.Errorf("message %s has no v1beta1 twin", m.FullName())
			continue
		}
		for j := 0; j < m.Fields().Len(); j++ {
			f := m.Fields().Get(j)
			bf := bm.Fields().ByNumber(f.Number())
			switch {
			case bf == nil:
				t.Errorf("%s (%d) has no v1beta1 twin: a field's number is never reused nor removed", f.FullName(), f.Number())
			case bf.Name() != f.Name() || bf.JSONName() != f.JSONName():
				t.Errorf("%s is named %s in v1beta1", f.FullName(), bf.Name())
			case bf.Kind() != f.Kind() || bf.Cardinality() != f.Cardinality() || bf.IsMap() != f.IsMap() || bf.HasPresence() != f.HasPresence():
				t.Errorf("%s changed kind in v1beta1", f.FullName())
			case f.Message() != nil && twin(f.Message().FullName()) != bf.Message().FullName(),
				f.Enum() != nil && twin(f.Enum().FullName()) != bf.Enum().FullName():
				t.Errorf("%s holds another type in v1beta1", f.FullName())
			case f.ContainingOneof() != nil && (bf.ContainingOneof() == nil || bf.ContainingOneof().Name() != f.ContainingOneof().Name()):
				t.Errorf("%s left its oneof in v1beta1", f.FullName())
			}
		}
		compareMessages(t, m.Messages(), bm.Messages())
		compareEnums(t, m.Enums(), bm.Enums())
	}
}

func compareEnums(t *testing.T, a, b protoreflect.EnumDescriptors) {
	t.Helper()
	for i := 0; i < a.Len(); i++ {
		e := a.Get(i)
		be := b.ByName(e.Name())
		if be == nil {
			t.Errorf("enum %s has no v1beta1 twin", e.FullName())
			continue
		}
		for j := 0; j < e.Values().Len(); j++ {
			v := e.Values().Get(j)
			if bv := be.Values().ByNumber(v.Number()); bv == nil || bv.Name() != v.Name() {
				t.Errorf("%s (%d) has no v1beta1 twin", v.FullName(), v.Number())
			}
		}
	}
}

// TestEveryDialFallsBack: every connection to a node's API goes through
// NewClient, and every service a node serves through Register - else an
// older node (or an older client) would see "unknown service".
func TestEveryDialFallsBack(t *testing.T) {
	dial := regexp.MustCompile(`\bgrpc\.(NewClient|Dial|DialContext)\(`)
	register := regexp.MustCompile(`\bjanusv1beta1\.Register\w+Server\(`)
	root := "../.."
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "gen", "node_modules", "build", "bin", "apicompat", "terraform-provider-janus":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			if c := strings.TrimSpace(line); strings.HasPrefix(c, "//") {
				continue
			}
			if dial.MatchString(line) {
				t.Errorf("%s:%d: dial a node with apicompat.NewClient (the v1alpha1 fallback)", path, i+1)
			}
			if register.MatchString(line) {
				t.Errorf("%s:%d: serve with apicompat.Register (the v1alpha1 alias)", path, i+1)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A node of each kind, in memory.

type betaSystem struct {
	beta.UnimplementedSystemServiceServer
}

func (s *betaSystem) Version(context.Context, *emptypb.Empty) (*beta.VersionResponse, error) {
	return &beta.VersionResponse{Version: "v-beta"}, nil
}

func (s *betaSystem) Events(req *beta.EventsRequest, stream grpc.ServerStreamingServer[beta.Event]) error {
	for i := req.SinceId + 1; i <= req.SinceId+3; i++ {
		if err := stream.Send(&beta.Event{Id: i, Type: "beta"}); err != nil {
			return err
		}
	}
	return nil
}

type betaLifecycle struct {
	beta.UnimplementedLifecycleServiceServer
}

func (betaLifecycle) UploadReleaseFile(stream grpc.ClientStreamingServer[beta.UploadReleaseFileRequest, beta.UploadReleaseFileResponse]) error {
	var n uint64
	name := ""
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return stream.SendAndClose(&beta.UploadReleaseFileResponse{StagingDir: "/staging/" + name, BytesWritten: n})
		}
		if err != nil {
			return err
		}
		if name == "" {
			name = req.Filename
		}
		n += uint64(len(req.Chunk))
	}
}

type alphaSystem struct {
	alpha.UnimplementedSystemServiceServer
}

func (alphaSystem) Version(context.Context, *emptypb.Empty) (*alpha.VersionResponse, error) {
	return &alpha.VersionResponse{Version: "v-alpha"}, nil
}

func (alphaSystem) Events(req *alpha.EventsRequest, stream grpc.ServerStreamingServer[alpha.Event]) error {
	for i := req.SinceId + 1; i <= req.SinceId+3; i++ {
		if err := stream.Send(&alpha.Event{Id: i, Type: "alpha"}); err != nil {
			return err
		}
	}
	return nil
}

type alphaLifecycle struct {
	alpha.UnimplementedLifecycleServiceServer
}

func (alphaLifecycle) UploadReleaseFile(stream grpc.ClientStreamingServer[alpha.UploadReleaseFileRequest, alpha.UploadReleaseFileResponse]) error {
	var n uint64
	name := ""
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return stream.SendAndClose(&alpha.UploadReleaseFileResponse{StagingDir: "/staging/" + name, BytesWritten: n})
		}
		if err != nil {
			return err
		}
		if name == "" {
			name = req.Filename
		}
		n += uint64(len(req.Chunk))
	}
}

// node is a server on an in-memory listener; seen is every method its
// interceptors saw, as Canonical names them.
type node struct {
	lis  *bufconn.Listener
	srv  *grpc.Server
	mu   sync.Mutex
	seen []string
}

func (n *node) saw(m string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.seen = append(n.seen, m)
}

func (n *node) methods() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.seen)
}

// newNode starts a node: a beta one serves through Register (both
// names), an alpha one - a release from before the beta - v1alpha1 only.
func newNode(t *testing.T, isBeta bool) *node {
	t.Helper()
	n := &node{lis: bufconn.Listen(1 << 20)}
	n.srv = grpc.NewServer(
		grpc.ChainUnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
			n.saw(Canonical(info.FullMethod))
			return h(ctx, req)
		}),
		grpc.ChainStreamInterceptor(func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, h grpc.StreamHandler) error {
			n.saw(Canonical(info.FullMethod))
			return h(srv, ss)
		}),
	)
	if isBeta {
		Register(n.srv, &beta.SystemService_ServiceDesc, &betaSystem{})
		Register(n.srv, &beta.LifecycleService_ServiceDesc, betaLifecycle{})
	} else {
		alpha.RegisterSystemServiceServer(n.srv, alphaSystem{})
		alpha.RegisterLifecycleServiceServer(n.srv, alphaLifecycle{})
	}
	go func() { _ = n.srv.Serve(n.lis) }()
	t.Cleanup(n.srv.Stop)
	return n
}

// dial connects to n through c's interceptors (nil: none), after an outer
// interceptor that records the names the caller's own interceptors see.
func (n *node) dial(t *testing.T, c *conn, outer *[]string) *grpc.ClientConn {
	t.Helper()
	var mu sync.Mutex
	opts := []grpc.DialOption{
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return n.lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	}
	if outer != nil {
		opts = append(opts,
			grpc.WithChainUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, o ...grpc.CallOption) error {
				mu.Lock()
				*outer = append(*outer, method)
				mu.Unlock()
				return invoker(ctx, method, req, reply, cc, o...)
			}),
			grpc.WithChainStreamInterceptor(func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, o ...grpc.CallOption) (grpc.ClientStream, error) {
				mu.Lock()
				*outer = append(*outer, method)
				mu.Unlock()
				return streamer(ctx, desc, cc, method, o...)
			}),
		)
	}
	if c != nil {
		opts = append(opts, grpc.WithChainUnaryInterceptor(c.unary), grpc.WithChainStreamInterceptor(c.stream))
	}
	cc, err := grpc.NewClient("passthrough:///node", opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cc.Close() })
	return cc
}

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return c
}

// calls makes a unary call, a server stream and a client stream with the
// v1beta1 stubs; want is what the node says its version is.
func calls(t *testing.T, cc *grpc.ClientConn, want string) {
	t.Helper()
	ctx := ctx(t)
	v, err := beta.NewSystemServiceClient(cc).Version(ctx, &emptypb.Empty{})
	if err != nil || v.Version != want {
		t.Fatalf("Version = %v, %v; want %s", v, err, want)
	}
	events(t, cc, strings.TrimPrefix(want, "v-"))
	up, err := beta.NewLifecycleServiceClient(cc).UploadReleaseFile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, chunk := range []string{"abc", "defg"} {
		if err := up.Send(&beta.UploadReleaseFileRequest{Filename: "rootfs.verity", Chunk: []byte(chunk)}); err != nil {
			t.Fatal(err)
		}
	}
	r, err := up.CloseAndRecv()
	if err != nil || r.StagingDir != "/staging/rootfs.verity" || r.BytesWritten != 7 {
		t.Fatalf("UploadReleaseFile = %v, %v", r, err)
	}
}

func events(t *testing.T, cc *grpc.ClientConn, kind string) {
	t.Helper()
	s, err := beta.NewSystemServiceClient(cc).Events(ctx(t), &beta.EventsRequest{SinceId: 10})
	if err != nil {
		t.Fatal(err)
	}
	var ids []uint64
	for {
		e, err := s.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		if e.Type != kind {
			t.Fatalf("event from a %q node, want %q", e.Type, kind)
		}
		ids = append(ids, e.Id)
	}
	if !slices.Equal(ids, []uint64{11, 12, 13}) {
		t.Fatalf("events %v", ids)
	}
}

// An older client - the frozen v1alpha1 stubs, as janusctl, a Controller
// or an orchestrator built before the beta - against a beta node.
func TestAlphaClientOnBetaNode(t *testing.T) {
	n := newNode(t, true)
	cc := n.dial(t, nil, nil)
	ctx := ctx(t)
	v, err := alpha.NewSystemServiceClient(cc).Version(ctx, &emptypb.Empty{})
	if err != nil || v.Version != "v-beta" {
		t.Fatalf("Version = %v, %v", v, err)
	}
	s, err := alpha.NewSystemServiceClient(cc).Events(ctx, &alpha.EventsRequest{SinceId: 1})
	if err != nil {
		t.Fatal(err)
	}
	var got int
	for {
		_, err := s.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got++
	}
	up, err := alpha.NewLifecycleServiceClient(cc).UploadReleaseFile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := up.Send(&alpha.UploadReleaseFileRequest{Filename: "uki-a.efi", Chunk: []byte("xy")}); err != nil {
		t.Fatal(err)
	}
	r, err := up.CloseAndRecv()
	if got != 3 || err != nil || r.BytesWritten != 2 {
		t.Fatalf("events %d, upload %v %v", got, r, err)
	}
	// The node's interceptors saw every call under its v1beta1 name.
	want := []string{beta.SystemService_Version_FullMethodName, beta.SystemService_Events_FullMethodName, beta.LifecycleService_UploadReleaseFile_FullMethodName}
	if got := n.methods(); !slices.Equal(got, want) {
		t.Errorf("node saw %v, want %v", got, want)
	}
}

// The fallback, against a node from before the beta: the first unary
// call learns it, then every call goes under v1alpha1 at once.
func TestBetaClientOnAlphaNode(t *testing.T) {
	n := newNode(t, false)
	c := &conn{}
	var outer []string
	cc := n.dial(t, c, &outer)
	calls(t, cc, "v-alpha")
	if c.state.Load() != speaksAlpha {
		t.Errorf("state %d, want alpha", c.state.Load())
	}
	calls(t, cc, "v-alpha")
	// The caller's own interceptors only ever see v1beta1 names; the node
	// served every call (2 rounds of 3), the probe and the failed first
	// try never reaching its interceptors.
	for _, m := range outer {
		if !strings.HasPrefix(m, "/"+Beta+".") || strings.Contains(m, probeMethod) {
			t.Errorf("an outer interceptor saw %s", m)
		}
	}
	if got := len(n.methods()); got != 6 {
		t.Errorf("node served %d calls, want 6: %v", got, n.methods())
	}
}

// A stream first, on a fresh connection: the probe decides.
func TestStreamFirstOnAlphaNode(t *testing.T) {
	n := newNode(t, false)
	c := &conn{}
	cc := n.dial(t, c, nil)
	events(t, cc, "alpha")
	if c.state.Load() != speaksAlpha {
		t.Errorf("state %d, want alpha", c.state.Load())
	}
}

func TestStreamFirstOnBetaNode(t *testing.T) {
	n := newNode(t, true)
	c := &conn{}
	cc := n.dial(t, c, nil)
	events(t, cc, "beta")
	if c.state.Load() != speaksBeta {
		t.Errorf("state %d, want beta", c.state.Load())
	}
	calls(t, cc, "v-beta")
	for _, m := range n.methods() {
		if strings.Contains(m, probeMethod) {
			t.Errorf("the probe reached the node's interceptors: %s", m)
		}
	}
}

func TestBetaClientOnBetaNode(t *testing.T) {
	n := newNode(t, true)
	c := &conn{}
	cc := n.dial(t, c, nil)
	calls(t, cc, "v-beta")
	if c.state.Load() != speaksBeta {
		t.Errorf("state %d, want beta", c.state.Load())
	}
}

// A node rolled back to a release from before the beta while the
// connection believed it spoke v1beta1: the stream fails as the node says,
// the next call goes under v1alpha1.
func TestRolledBackNode(t *testing.T) {
	n := newNode(t, false)
	c := &conn{}
	c.state.Store(speaksBeta)
	cc := n.dial(t, c, nil)
	s, err := beta.NewSystemServiceClient(cc).Events(ctx(t), &beta.EventsRequest{})
	if err == nil {
		_, err = s.Recv()
	}
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("stream on a rolled-back node: %v", err)
	}
	if c.state.Load() != speaksAlpha {
		t.Fatalf("state %d, want alpha", c.state.Load())
	}
	events(t, cc, "alpha")
	// A unary call learns it the same way.
	c.state.Store(speaksBeta)
	calls(t, cc, "v-alpha")
}

// A node that doesn't answer: nothing learnt, the call fails as it would.
func TestNodeAway(t *testing.T) {
	n := newNode(t, true)
	c := &conn{}
	cc := n.dial(t, c, nil)
	n.srv.Stop()
	short, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := beta.NewSystemServiceClient(cc).Events(short, &beta.EventsRequest{}); err == nil {
		t.Log("stream opened on a stopped node") // grpc may open lazily; Recv fails then
	}
	if c.state.Load() != unknown {
		t.Errorf("state %d after no answer, want unknown", c.state.Load())
	}
}

// TestAlphaServices keeps alphaServices equal to the frozen package's
// services: the alpha's files can't change, so neither can the list.
func TestAlphaServices(t *testing.T) {
	got := map[string]bool{}
	protoregistry.GlobalFiles.RangeFilesByPackage(Alpha, func(fd protoreflect.FileDescriptor) bool {
		for i := 0; i < fd.Services().Len(); i++ {
			got[string(fd.Services().Get(i).Name())] = true
		}
		return true
	})
	for name := range got {
		if !alphaServices[name] {
			t.Errorf("alphaServices misses %s, a service of %s", name, Alpha)
		}
	}
	for name := range alphaServices {
		if !got[name] {
			t.Errorf("alphaServices lists %s, which %s never had", name, Alpha)
		}
	}
}

// A service added since the beta, called on a beta node released before
// it: the node's "unknown service" says nothing of its package. The call
// fails as the node says and the connection keeps speaking v1beta1 - it
// used to take the node for one from before the beta, and call it under
// v1alpha1 names from then on.
func TestNewServiceOnAnOlderBetaNode(t *testing.T) {
	n := newNode(t, true) // serves SystemService and LifecycleService only
	for _, first := range []bool{true, false} {
		c := &conn{}
		cc := n.dial(t, c, nil)
		if !first {
			calls(t, cc, "v-beta")
		}
		_, err := beta.NewSecurityServiceClient(cc).SecurityStatus(ctx(t), &emptypb.Empty{})
		if status.Code(err) != codes.Unimplemented || !strings.Contains(err.Error(), "unknown service "+Beta+".SecurityService") {
			t.Fatalf("SecurityStatus on a node without the service: %v", err)
		}
		if c.state.Load() == speaksAlpha {
			t.Fatalf("first=%v: a missing new service made the connection speak v1alpha1", first)
		}
		calls(t, cc, "v-beta")
		if c.state.Load() != speaksBeta {
			t.Errorf("first=%v: state %d, want beta", first, c.state.Load())
		}
	}
}

// The same service on a node from before the beta: asked under v1beta1
// alone, whatever the connection learnt - v1alpha1 never had it.
func TestNewServiceOnAlphaNode(t *testing.T) {
	n := newNode(t, false)
	c := &conn{}
	cc := n.dial(t, c, nil)
	calls(t, cc, "v-alpha")
	_, err := beta.NewSecurityServiceClient(cc).SecurityStatus(ctx(t), &emptypb.Empty{})
	if status.Code(err) != codes.Unimplemented || !strings.Contains(err.Error(), "unknown service "+Beta+".SecurityService") {
		t.Fatalf("SecurityStatus on an alpha node: %v", err)
	}
	calls(t, cc, "v-alpha")
}

// Register gives the v1alpha1 name only to a service the alpha had.
func TestRegisterAliasesAlphaServicesOnly(t *testing.T) {
	srv := grpc.NewServer()
	Register(srv, &beta.SystemService_ServiceDesc, &betaSystem{})
	Register(srv, &beta.SecurityService_ServiceDesc, beta.UnimplementedSecurityServiceServer{})
	info := srv.GetServiceInfo()
	for name, want := range map[string]bool{
		Beta + ".SystemService":    true,
		Alpha + ".SystemService":   true,
		Beta + ".SecurityService":  true,
		Alpha + ".SecurityService": false,
	} {
		if _, ok := info[name]; ok != want {
			t.Errorf("%s served = %v, want %v", name, ok, want)
		}
	}
}

func TestRegisterRefusesAnAlphaDesc(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Register took a v1alpha1 service")
		}
	}()
	Register(grpc.NewServer(), &alpha.SystemService_ServiceDesc, alphaSystem{})
}

func TestNewClientDials(t *testing.T) {
	n := newNode(t, false)
	cc, err := NewClient("passthrough:///node",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return n.lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cc.Close() }()
	calls(t, cc, "v-alpha")
}
