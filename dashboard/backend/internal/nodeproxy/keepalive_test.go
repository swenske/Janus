package nodeproxy

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func TestTakesPings(t *testing.T) {
	for v, want := range map[string]bool{
		"v2026.10.07-2":             false, // the last release without the policy
		"v2026.10.06":               false,
		"v2026.10.07-2-4-g0123abcd": false, // a build after it, before the next release
		"v2026.10.07-3":             true,
		"v2026.12.14-2":             true,
		"v2026.12.14-2-9-g567746eb": true,
		"dev":                       true, // can't be placed: taken as recent
		"":                          true,
	} {
		if got := takesPings(v); got != want {
			t.Errorf("takesPings(%q) = %v, want %v", v, got, want)
		}
	}
}

// TestNotePings: a node found to run a release without the policy gets a
// new connection without pings, and pings again once it runs one with it.
func TestNotePings(t *testing.T) {
	const id = "keepalive-test-node"
	t.Cleanup(func() { Forget(id) })
	fakeConn := func() {
		c, err := grpc.NewClient("127.0.0.1:1", grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		conns.Store(id, c)
	}
	connected := func() bool { _, ok := conns.Load(id); return ok }

	if n := len(keepaliveOptions(id)); n != 2 {
		t.Fatalf("a node not known yet: %d options, want the pings and their refusals", n)
	}
	fakeConn()
	notePings(id, "v2026.12.14-2")
	if !connected() {
		t.Fatal("a recent node's connection was dropped")
	}
	notePings(id, "v2026.10.06")
	if connected() {
		t.Fatal("an old node kept its connection with pings")
	}
	if n := len(keepaliveOptions(id)); n != 1 {
		t.Fatalf("an old node: %d options, want no pings", n)
	}
	fakeConn()
	notePings(id, "v2026.10.06")
	if !connected() {
		t.Fatal("an old node's connection without pings was dropped again")
	}
	notePings(id, "v2026.12.14-2")
	if connected() {
		t.Fatal("an updated node kept its connection without pings")
	}
	if n := len(keepaliveOptions(id)); n != 2 {
		t.Fatalf("an updated node: %d options, want the pings again", n)
	}
}

// TestPingRefusals: a call that failed on a GOAWAY for the pings marks
// the node before its version is known; other failures don't.
func TestPingRefusals(t *testing.T) {
	const id = "keepalive-refusal-node"
	t.Cleanup(func() { Forget(id) })
	call := func(err error) {
		_ = pingRefusals(id)(context.Background(), "/janus.v1beta1.SystemService/Version", nil, nil, nil,
			func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error { return err })
	}
	call(status.Error(codes.Unavailable, "connection reset by peer"))
	if _, no := pingless.Load(id); no {
		t.Fatal("a reset taken for a refusal of the pings")
	}
	call(status.Error(codes.Unavailable, `closing transport due to: connection error: desc = "error reading from server: EOF", received prior goaway: code: ENHANCE_YOUR_CALM, debug data: "too_many_pings"`))
	if _, no := pingless.Load(id); !no {
		t.Fatal("the node's GOAWAY for the pings wasn't noticed")
	}
}
