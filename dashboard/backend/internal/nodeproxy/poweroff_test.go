package nodeproxy

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
)

// fakeSystem counts a node's Version calls (a read) and Reboot calls (a
// change).
type fakeSystem struct {
	janusv1beta1.UnimplementedSystemServiceServer
	mu              sync.Mutex
	versions, boots int
	offs            int
}

func (f *fakeSystem) Version(context.Context, *emptypb.Empty) (*janusv1beta1.VersionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.versions++
	return &janusv1beta1.VersionResponse{Version: "v2026.12.11-2"}, nil
}

func (f *fakeSystem) Reboot(context.Context, *janusv1beta1.RebootRequest) (*janusv1beta1.RebootResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.boots++
	return &janusv1beta1.RebootResponse{}, nil
}

func (f *fakeSystem) Shutdown(context.Context, *emptypb.Empty) (*janusv1beta1.ShutdownResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offs++
	return &janusv1beta1.ShutdownResponse{}, nil
}

func (f *fakeSystem) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.versions, f.boots
}

// poweredNode is a node behind a rebootingProxy - its power cycle leaves
// the client's connection dead until its next bytes come back as a reset
// - and a client calling it with opts.
func poweredNode(t *testing.T, opts ...grpc.DialOption) (*fakeSystem, *rebootingProxy, janusv1beta1.SystemServiceClient) {
	t.Helper()
	fake, proxy, conn := poweredConn(t, opts...)
	return fake, proxy, janusv1beta1.NewSystemServiceClient(conn)
}

func poweredConn(t *testing.T, opts ...grpc.DialOption) (*fakeSystem, *rebootingProxy, *grpc.ClientConn) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	fake := &fakeSystem{}
	janusv1beta1.RegisterSystemServiceServer(srv, fake)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	proxy := newRebootingProxy(t, lis.Addr().String())
	conn, err := grpc.NewClient(proxy.ln.Addr().String(), append([]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return fake, proxy, conn
}

// TestShutdownAfterAPowerCycle: a node that just started again takes its
// clean shutdown, though the shared connection to it broke: its callers cut
// its power otherwise. One that is down for good is given up on.
func TestShutdownAfterAPowerCycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	fake, proxy, conn := poweredConn(t, grpc.WithChainUnaryInterceptor(unaryToNode))
	if err := shutdown(ctx, conn); err != nil {
		t.Fatalf("before the power cycle: %v", err)
	}
	for i := range 5 {
		proxy.reboot()
		if err := shutdown(ctx, conn); err != nil {
			t.Fatalf("power cycle %d: %v", i+1, err)
		}
	}
	if fake.offs != 6 {
		t.Errorf("the node was asked %d times, want 6", fake.offs)
	}

	defer func(d time.Duration) { shutdownWait = d }(shutdownWait)
	shutdownWait = 300 * time.Millisecond
	down, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = down.Close()
	gone, err := grpc.NewClient(down.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer gone.Close()
	start := time.Now()
	if err := shutdown(ctx, gone); status.Code(err) != codes.Unavailable || time.Since(start) > 3*time.Second {
		t.Errorf("a node that is gone: %v after %v, want Unavailable at once", err, time.Since(start))
	}
}

// TestReadAfterAPowerCycle: the first read on the shared connection to a
// node that was powered off and on again answers - the reset its first
// try meets is not the page's (#867). Without unaryToNode, the same call
// fails with the reset (the 502 the lab saw); a few runs of that show
// the test sees the bug.
func TestReadAfterAPowerCycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	_, plainProxy, plain := poweredNode(t)
	if _, err := plain.Version(ctx, &emptypb.Empty{}); err != nil {
		t.Fatalf("before the power cycle: %v", err)
	}
	resets := 0
	for range 5 {
		plainProxy.reboot()
		_, err := plain.Version(ctx, &emptypb.Empty{})
		switch {
		case status.Code(err) == codes.Unavailable:
			resets++
		case err != nil:
			t.Fatalf("a plain read after a power cycle: %v, want Unavailable", err)
		}
		// grpc opens a new connection for the next call.
		for _, err := plain.Version(ctx, &emptypb.Empty{}); err != nil; _, err = plain.Version(ctx, &emptypb.Empty{}) {
			if ctx.Err() != nil {
				t.Fatalf("the plain client never came back: %v", err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if resets == 0 {
		t.Fatal("no plain read met the reset: the test doesn't reproduce #867")
	}

	fake, proxy, client := poweredNode(t, grpc.WithChainUnaryInterceptor(unaryToNode))
	if _, err := client.Version(ctx, &emptypb.Empty{}); err != nil {
		t.Fatalf("before the power cycle: %v", err)
	}
	for i := range 5 {
		proxy.reboot()
		v, err := client.Version(ctx, &emptypb.Empty{})
		if err != nil {
			t.Fatalf("power cycle %d: the first read failed: %v", i+1, err)
		}
		if v.GetVersion() != "v2026.12.11-2" {
			t.Fatalf("answer: %v", v)
		}
	}
	if versions, _ := fake.counts(); versions != 6 {
		t.Errorf("the node served %d reads, want 6: a read tried again is served once", versions)
	}

	// A change isn't sent again: its first try met the reset, and a reset
	// doesn't say whether the node got it.
	proxy.reboot()
	_, err := client.Reboot(ctx, &janusv1beta1.RebootRequest{})
	_, boots := fake.counts()
	switch {
	case err == nil && boots != 1:
		t.Errorf("Reboot answered, the node rebooted %d times", boots)
	case err != nil && status.Code(err) != codes.Unavailable:
		t.Errorf("Reboot after a power cycle: %v, want Unavailable", err)
	case err != nil && boots != 0:
		t.Errorf("Reboot failed with %v but the node rebooted %d times: it was sent again", err, boots)
	}
}

// TestReadOnceMoreLeavesTheRest: a refused certificate, another code, a
// cancelled caller are answered as they are, in one try.
func TestReadOnceMoreLeavesTheRest(t *testing.T) {
	const read = "/janus.v1beta1.SystemService/Version"
	const change = "/janus.v1beta1.SystemService/Reboot"
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		name   string
		ctx    context.Context
		method string
		err    error
		tries  int
	}{
		{"a read's reset", context.Background(), read, status.Error(codes.Unavailable, "error reading from server: read tcp: connection reset by peer"), 2},
		{"a change's reset", context.Background(), change, status.Error(codes.Unavailable, "connection reset by peer"), 1},
		{"a refused certificate", context.Background(), read, status.Error(codes.Unavailable, "remote error: tls: unknown certificate authority"), 1},
		{"another code", context.Background(), read, status.Error(codes.NotFound, "no such file"), 1},
		{"a caller gone", cancelled, read, status.Error(codes.Unavailable, "connection reset by peer"), 1},
		{"a success", context.Background(), read, nil, 1},
	} {
		tries := 0
		invoker := func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
			tries++
			return c.err
		}
		_ = readOnceMore(c.ctx, c.method, nil, nil, nil, invoker)
		if tries != c.tries {
			t.Errorf("%s: %d tries, want %d", c.name, tries, c.tries)
		}
	}
}

// TestReadOnceMoreWaitsForTheNode: the second try waits for the new
// connection (WaitForReady), reconnectWait at most; a node not back by
// then gets the first try's error, not the wait's (#894).
func TestReadOnceMoreWaitsForTheNode(t *testing.T) {
	const read = "/janus.v1beta1.SystemService/Version"
	reset := status.Error(codes.Unavailable, "connection reset by peer")
	defer func(d time.Duration) { reconnectWait = d }(reconnectWait)
	reconnectWait = 50 * time.Millisecond
	for _, back := range []bool{true, false} {
		tries, waited := 0, false
		invoker := func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, opts ...grpc.CallOption) error {
			tries++
			if tries == 1 {
				return reset
			}
			for _, o := range opts {
				if _, ok := o.(grpc.FailFastCallOption); ok {
					waited = true
				}
			}
			if back {
				return nil
			}
			<-ctx.Done()
			return status.FromContextError(ctx.Err()).Err()
		}
		start := time.Now()
		err := readOnceMore(context.Background(), read, nil, nil, nil, invoker)
		switch {
		case !waited:
			t.Errorf("back=%v: the second try didn't wait for the connection", back)
		case back && err != nil:
			t.Errorf("a node back: %v", err)
		case !back && err != reset:
			t.Errorf("a node not back: %v, want the first try's error", err)
		case !back && time.Since(start) > time.Second:
			t.Errorf("a node not back: waited %v", time.Since(start))
		}
	}
}
