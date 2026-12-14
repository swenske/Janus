package nodeproxy

import (
	"context"
	"crypto/tls"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/swenske/Janus/dashboard/backend/internal/store"
	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/apicompat"
)

// TrustGet is the fleet node trusts (AccessService).
func TrustGet(ctx context.Context, node *store.Node) (*janusv1beta1.TrustState, error) {
	conn, err := dialNode(node)
	if err != nil {
		return nil, err
	}
	return onceMore(ctx, func(opts ...grpc.CallOption) (*janusv1beta1.TrustState, error) {
		return janusv1beta1.NewAccessServiceClient(conn).TrustGet(ctx, &emptypb.Empty{}, opts...)
	})
}

// TrustSet has node trust the fleet: its root (PEM) and the bundle it
// signed.
func TrustSet(ctx context.Context, node *store.Node, rootPEM, bundle []byte) (*janusv1beta1.TrustState, error) {
	conn, err := dialNode(node)
	if err != nil {
		return nil, err
	}
	return onceMore(ctx, func(opts ...grpc.CallOption) (*janusv1beta1.TrustState, error) {
		return janusv1beta1.NewAccessServiceClient(conn).TrustSet(ctx, &janusv1beta1.TrustSetRequest{RootCert: rootPEM, Bundle: bundle}, opts...)
	})
}

// onceMore runs call, and again while the node's connection is down: the
// shared connection to a node that rebooted since it was last used looks
// fine until the first bytes sent on it come back as a reset (no
// keepalive pings it meanwhile - a node from before the enforcement
// policy answers them with a GOAWAY), so that first call fails with
// Unavailable and grpc reconnects underneath. For the calls nothing
// retries by itself (a trust loop's next turn is ten minutes away); a
// live view just polls again.
//
// It calls again every retryEvery, never with WaitForReady: grpc keeps a
// channel whose tries fail in transient failure without a word (sticky,
// gRFC A62) while a call without WaitForReady fails at once with the
// latest try's error - so a node that refuses the certificate on a later
// try is told as soon as it does (#483), where WaitForReady swallowed
// every refusal until the caller's deadline. A refusal stands; at the
// deadline the latest error is answered, not the deadline's.
func onceMore[T any](ctx context.Context, call func(opts ...grpc.CallOption) (T, error)) (T, error) {
	out, err := call()
	for status.Code(err) == codes.Unavailable && !RefusedCertificate(err) {
		select {
		case <-ctx.Done():
			return out, err
		case <-time.After(retryEvery):
		}
		next, nextErr := call()
		if ctx.Err() != nil && nextErr != nil {
			return out, err
		}
		out, err = next, nextErr
	}
	return out, err
}

// retryEvery spaces onceMore's calls while a connection is down.
var retryEvery = 250 * time.Millisecond

// RefusedCertificate reports whether err is a node refusing the
// Controller's client certificate - its TLS alert, as gRPC reports it.
func RefusedCertificate(err error) bool {
	msg := status.Convert(err).Message()
	// "error reading server preface": the node closed the connection right
	// after the TLS handshake, before its HTTP/2 preface - a node that
	// lets the certificate in sends that preface at once. TLS 1.3 checks
	// the client's certificate after the client's side of the handshake
	// is over, and the node's alert can be lost: the client's preface is
	// already in the node's buffer when it closes, so the close is a
	// reset, and the alert in flight goes with it (#483).
	for _, alert := range []string{"bad certificate", "unknown certificate authority", "certificate required", "expired certificate", "certificate expired", "certificate unknown", "error reading server preface"} {
		if strings.Contains(msg, alert) {
			return true
		}
	}
	return false
}

// ProbeFleet checks that the Controller's fleet certificate lets it in to
// node - over a connection of its own, before the Controller relies on
// it.
func ProbeFleet(ctx context.Context, node *store.Node) error {
	opts, err := dialOptionsWith(node, true, nil)
	if err != nil {
		return err
	}
	conn, err := apicompat.NewClient(node.Addr(), opts...)
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = janusv1beta1.NewSystemServiceClient(conn).Version(ctx, &emptypb.Empty{}, grpc.WaitForReady(true))
	return err
}

// TrustSyncWith brings node to bundle (version, signed by the root
// rootPEM) over a connection of its own whose client certificate is
// cert - not the shared connection's: a certificate the node's bundle
// still lets in, when the Controller's usual one for it doesn't (a
// renewal of the issuing CA it missed, or one that expired). It answers
// the version the node has afterwards.
func TrustSyncWith(ctx context.Context, node *store.Node, cert *tls.Certificate, rootPEM, bundle []byte, version uint64) (uint64, error) {
	opts, err := dialOptionsWith(node, true, cert)
	if err != nil {
		return 0, err
	}
	conn, err := apicompat.NewClient(node.Addr(), opts...)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	c := janusv1beta1.NewAccessServiceClient(conn)
	st, err := onceMore(ctx, func(opts ...grpc.CallOption) (*janusv1beta1.TrustState, error) {
		return c.TrustGet(ctx, &emptypb.Empty{}, opts...)
	})
	if err != nil {
		return 0, err
	}
	if st.GetBundleVersion() >= version {
		return st.GetBundleVersion(), nil
	}
	if st, err = c.TrustSet(ctx, &janusv1beta1.TrustSetRequest{RootCert: rootPEM, Bundle: bundle}); err != nil {
		return 0, err
	}
	return st.GetBundleVersion(), nil
}
