// Package apicompat keeps the node API's two names working together:
// janus.v1beta1, the package nodes and clients speak since the beta, and
// janus.v1alpha1, the alpha's name for the very same messages and calls -
// the same field numbers, so the same bytes on the wire; only the
// method's path differs ("/janus.v1alpha1.SystemService/Version").
//
//   - A node serves every service under both names (Register), so a client
//     built before the beta - janusctl, a Controller, an orchestrator's own
//     stubs - keeps working.
//   - A client speaks v1beta1 and falls back to v1alpha1 on a node from
//     before the beta (NewClient, DialOptions).
//   - Whatever decides by a call's name - roles, the audit, the metrics -
//     reads it through Canonical: one table, under v1beta1 names.
//
// docs/private-cloud/compatibility.md is the promise; api/proto/janus/
// v1alpha1 is frozen (TestAlphaFrozen) and must stay a subset of v1beta1
// (TestAlphaIsASubsetOfBeta), which is what keeps the alias true.
package apicompat

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	// Beta is the package nodes and clients speak.
	Beta = "janus.v1beta1"
	// Alpha is the alpha's name for it, served by nodes alongside.
	Alpha = "janus.v1alpha1"
)

// Canonical returns fullMethod under its v1beta1 name
// ("/janus.v1alpha1.SystemService/Version" ->
// "/janus.v1beta1.SystemService/Version"); any other name as it is.
func Canonical(fullMethod string) string {
	if rest, ok := strings.CutPrefix(fullMethod, "/"+Alpha+"."); ok {
		return "/" + Beta + "." + rest
	}
	return fullMethod
}

// Short is a call's name without its package, whichever it came under:
// "SystemService/Version" - what logs, the audit and the metrics show.
func Short(fullMethod string) string {
	return strings.TrimPrefix(Canonical(fullMethod), "/"+Beta+".")
}

// alphaServices are the services the alpha had, frozen with its files
// (TestAlphaServices). Only they have a v1alpha1 name: a service added
// since - SecurityService - is served and called under v1beta1 alone, and
// a node answering it "unknown service" is a beta node from before that
// service, not one from before the beta.
var alphaServices = map[string]bool{
	"AccessService":    true,
	"ClusterService":   true,
	"HAProxyService":   true,
	"LifecycleService": true,
	"NetworkService":   true,
	"PairingService":   true,
	"SystemService":    true,
}

// alphaOf is a v1beta1 method's v1alpha1 name; ok is false for any other,
// and for a method of a service the alpha never had.
func alphaOf(fullMethod string) (string, bool) {
	rest, ok := strings.CutPrefix(fullMethod, "/"+Beta+".")
	if !ok {
		return fullMethod, false
	}
	if service, _, _ := strings.Cut(rest, "/"); !alphaServices[service] {
		return fullMethod, false
	}
	return "/" + Alpha + "." + rest, true
}

// Register serves impl under desc - a v1beta1 service, as the generated
// code describes it (janusv1beta1.SystemService_ServiceDesc) - and, when
// the alpha had that service, under its v1alpha1 name with the same
// handlers. A unary handler reports its v1beta1 name to the interceptors
// whichever path it was called by; a streaming one the path it was called
// by, hence Canonical.
func Register(s grpc.ServiceRegistrar, desc *grpc.ServiceDesc, impl any) {
	rest, ok := strings.CutPrefix(desc.ServiceName, Beta+".")
	if !ok {
		panic("apicompat: " + desc.ServiceName + " is not a " + Beta + " service")
	}
	s.RegisterService(desc, impl)
	if !alphaServices[rest] {
		return
	}
	alias := *desc
	alias.ServiceName = Alpha + "." + rest
	s.RegisterService(&alias, impl)
}

// NewClient is grpc.NewClient with DialOptions: a connection that speaks
// v1beta1 and falls back to v1alpha1 on a node from before the beta.
// Every client of a node's API dials with it (TestEveryDialFallsBack).
func NewClient(target string, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	return grpc.NewClient(target, append(opts, DialOptions()...)...)
}

// DialOptions are the interceptors of one connection's fallback. They go
// last - innermost - so the caller's own interceptors always see v1beta1
// names.
func DialOptions() []grpc.DialOption {
	c := &conn{}
	return []grpc.DialOption{
		grpc.WithChainUnaryInterceptor(c.unary),
		grpc.WithChainStreamInterceptor(c.stream),
	}
}

// What a connection knows about its node.
const (
	unknown int32 = iota
	speaksBeta
	speaksAlpha
)

type conn struct{ state atomic.Int32 }

// unknownBeta is a node's answer to a v1beta1 call when it doesn't know
// the package: grpc-go's "unknown service janus.v1beta1.SystemService",
// given before any handler or interceptor runs - nothing happened on the
// node, so the call can be made again under its v1alpha1 name.
func unknownBeta(err error) bool {
	st, ok := status.FromError(err)
	return ok && st.Code() == codes.Unimplemented && strings.HasPrefix(st.Message(), "unknown service "+Beta+".")
}

func (c *conn) unary(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	alpha, ok := alphaOf(method)
	if !ok {
		return invoker(ctx, method, req, reply, cc, opts...)
	}
	if c.state.Load() == speaksAlpha {
		return invoker(ctx, alpha, req, reply, cc, opts...)
	}
	err := invoker(ctx, method, req, reply, cc, opts...)
	switch {
	case err == nil:
		c.state.CompareAndSwap(unknown, speaksBeta)
	case unknownBeta(err):
		c.state.Store(speaksAlpha)
		return invoker(ctx, alpha, req, reply, cc, opts...)
	}
	return err
}

// probeMethod is a call no node serves: a node that knows the service
// answers "unknown method", one that doesn't "unknown service" - both
// before any interceptor, so nothing is audited or counted.
const probeMethod = "JanusAPICompatProbe"

func (c *conn) stream(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	alpha, ok := alphaOf(method)
	if !ok {
		return streamer(ctx, desc, cc, method, opts...)
	}
	// A stream's "unknown service" comes with its first message back,
	// after the request was sent - too late to send it again. Before the
	// first stream, the connection asks once, with a call nothing serves.
	if c.state.Load() == unknown {
		c.probe(ctx, cc, method, streamer)
	}
	if c.state.Load() == speaksAlpha {
		return streamer(ctx, desc, cc, alpha, opts...)
	}
	s, err := streamer(ctx, desc, cc, method, opts...)
	if err != nil {
		return nil, err
	}
	return &watched{ClientStream: s, c: c}, nil
}

// probe sets c.state from the node's answer to probeMethod on method's
// service; left unknown when the node didn't answer. It goes through
// streamer - the connection itself - so no other interceptor sees it.
func (c *conn) probe(ctx context.Context, cc *grpc.ClientConn, method string, streamer grpc.Streamer) {
	service := method[:strings.LastIndex(method, "/")+1]
	s, err := streamer(ctx, &grpc.StreamDesc{}, cc, service+probeMethod)
	if err == nil {
		if err = s.SendMsg(&emptypb.Empty{}); err == nil || errors.Is(err, io.EOF) {
			err = s.CloseSend()
		}
		if err == nil || errors.Is(err, io.EOF) {
			err = s.RecvMsg(&emptypb.Empty{})
		}
	}
	switch st, ok := status.FromError(err); {
	case unknownBeta(err):
		c.state.Store(speaksAlpha)
	case ok && st.Code() == codes.Unimplemented:
		c.state.CompareAndSwap(unknown, speaksBeta)
	}
}

// watched is a v1beta1 stream: a node that answers it "unknown service" -
// rolled back to an alpha release while the connection stayed open -
// gets the next call under v1alpha1. This one fails as the node said.
type watched struct {
	grpc.ClientStream
	c *conn
}

func (w *watched) RecvMsg(m any) error {
	err := w.ClientStream.RecvMsg(m)
	if err != nil && unknownBeta(err) {
		w.c.state.Store(speaksAlpha)
	}
	return err
}
