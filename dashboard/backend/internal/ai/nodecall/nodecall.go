// Package nodecall is the only way the AI assistant reaches a node: a
// call for a named user, with the permissions the node page would give
// them (dashboardd's nodeUserFor), never the Controller's own
// (nodeproxy.Automation - what a context without a user falls back to).
package nodecall

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc"

	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
)

// ErrNoUser: a call that names nobody, or the Controller itself.
var ErrNoUser = errors.New("nodecall: a call to a node must name its user")

// DeniedError: the user may not call the method on this node - what the
// model is told, as is.
type DeniedError struct{ Method string }

func (e DeniedError) Error() string {
	return fmt.Sprintf("refused for you on this node (%s)", e.Method)
}

// conn is nodeproxy.Conn, a fake node's in tests.
var conn = nodeproxy.Conn

// Do calls fn with node's connection, its calls made for u. method is
// the one RPC fn makes ("/janus.v1alpha1.Service/Method"): checked
// against u's permissions first - the node checks it again.
func Do(ctx context.Context, node *store.Node, u nodeproxy.User, method string, fn func(context.Context, *grpc.ClientConn) error) error {
	if u.Name == "" || len(u.Perms) == 0 || u.Name == nodeproxy.Automation.Name {
		return ErrNoUser
	}
	if !u.Allows(method) {
		return DeniedError{method}
	}
	cc, err := conn(node)
	if err != nil {
		return err
	}
	return fn(nodeproxy.WithUser(ctx, u), cc)
}

// Fresh is Do for a call that must come over a connection of its own,
// opened now - a trial's confirmation, proof the node still takes new
// ones: fn dials it itself, its calls made for u.
func Fresh(ctx context.Context, u nodeproxy.User, method string, fn func(context.Context) error) error {
	if u.Name == "" || len(u.Perms) == 0 || u.Name == nodeproxy.Automation.Name {
		return ErrNoUser
	}
	if !u.Allows(method) {
		return DeniedError{method}
	}
	return fn(nodeproxy.WithUser(ctx, u))
}
