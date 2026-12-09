package nodecall

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc"

	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
	"github.com/swenske/Janus/internal/pki"
)

const getConfig = "/janus.v1alpha1.HAProxyService/GetConfig"

func TestRefusesACallWithoutAUser(t *testing.T) {
	conn = func(*store.Node) (*grpc.ClientConn, error) {
		t.Fatal("dialed")
		return nil, nil
	}
	t.Cleanup(func() { conn = nodeproxy.Conn })
	ran := func(context.Context, *grpc.ClientConn) error { t.Fatal("ran"); return nil }
	for _, u := range []nodeproxy.User{
		{},
		{Name: "alice"},
		{Perms: []nodeproxy.Perm{{Role: pki.RoleAdmin}}},
		nodeproxy.Automation,
	} {
		if err := Do(context.Background(), &store.Node{}, u, getConfig, ran); !errors.Is(err, ErrNoUser) {
			t.Errorf("%+v: %v", u, err)
		}
	}
}

func TestRefusesWhatTheUserMayNot(t *testing.T) {
	conn = func(*store.Node) (*grpc.ClientConn, error) {
		t.Fatal("dialed")
		return nil, nil
	}
	t.Cleanup(func() { conn = nodeproxy.Conn })
	reader := nodeproxy.User{Name: "bob", Perms: []nodeproxy.Perm{{Role: pki.RoleReader}}}
	err := Do(context.Background(), &store.Node{}, reader, "/janus.v1alpha1.HAProxyService/ApplyConfig", nil)
	var d DeniedError
	if !errors.As(err, &d) {
		t.Fatalf("reader applying a config: %v", err)
	}
	netOnly := nodeproxy.User{Name: "carol", Perms: []nodeproxy.Perm{{Role: pki.RoleAdmin, Domains: []string{"network"}}}}
	if err := Do(context.Background(), &store.Node{}, netOnly, getConfig, nil); !errors.As(err, &d) {
		t.Fatalf("network-only grant reading haproxy.cfg: %v", err)
	}
}

func TestCallsForTheUser(t *testing.T) {
	conn = func(*store.Node) (*grpc.ClientConn, error) { return nil, nil }
	t.Cleanup(func() { conn = nodeproxy.Conn })
	reader := nodeproxy.User{Name: "bob", Perms: []nodeproxy.Perm{{Role: pki.RoleReader}}}
	called := false
	err := Do(context.Background(), &store.Node{}, reader, getConfig, func(ctx context.Context, _ *grpc.ClientConn) error {
		called = true
		if got := nodeproxy.UserOf(ctx); got.Name != "bob" {
			t.Errorf("call made for %q", got.Name)
		}
		return nil
	})
	if err != nil || !called {
		t.Fatalf("err %v, called %v", err, called)
	}
}
