package nodeproxy

import (
	"context"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	"github.com/swenske/Janus/internal/calver"
)

// Keepalive pings on the connections to the nodes (#894).
//
// A node that went down without closing the Controller's connection - a
// power cut, a hypervisor's reset, a reboot - left it open on the
// Controller's side, and what was sent on it meanwhile was retransmitted
// into the void at growing intervals: once the node answered again, the
// first call still failed 9-10 s later, when the next retransmission met
// the new node's reset (v2026.12.14-2's lab campaign, O8). With pings,
// grpc also sets TCP_USER_TIMEOUT to their timeout: data left
// unacknowledged that long, or a ping left unanswered, closes the
// connection, and the next call dials the node again.
//
// janusd takes a client's pings from v2026.10.07-3 on (at most one every
// 20 s, without a stream too). A node before it answers them with a
// GOAWAY (too_many_pings), and grpc doubles the interval only once: it
// would cut the connection again and again. Such a node gets a connection
// without pings once its version is known (Status), or once it said so.
var nodeKeepalive = keepalive.ClientParameters{
	// Above janusd's MinTime (20 s): a ping a moment early is a strike.
	Time: 30 * time.Second,
	// Long enough for an upload's acknowledgements on a slow link.
	Timeout:             15 * time.Second,
	PermitWithoutStream: true,
}

// firstPinged is the first release whose janusd takes the Controller's
// pings.
const firstPinged = "v2026.10.07-3"

// pingless holds the IDs of the nodes known not to take pings.
var pingless sync.Map

// takesPings reports whether janusd at version takes pings: a release
// before firstPinged, or a build after one, doesn't; a version that can't
// be placed (a development build) is taken as recent.
func takesPings(version string) bool {
	cmp, known := calver.Compare(firstPinged, version)
	return !known || cmp <= 0
}

// keepaliveOptions are the ping options of a connection to nodeID.
func keepaliveOptions(nodeID string) []grpc.DialOption {
	opts := []grpc.DialOption{grpc.WithChainUnaryInterceptor(pingRefusals(nodeID))}
	if _, no := pingless.Load(nodeID); !no {
		opts = append(opts, grpc.WithKeepaliveParams(nodeKeepalive))
	}
	return opts
}

// notePings records what a node's version says about pings: a node found
// not to take them - or to take them again, updated - gets a new
// connection. Called once a node's calls are over (Status), so that none
// is cut.
func notePings(nodeID, version string) {
	if takesPings(version) {
		if _, was := pingless.LoadAndDelete(nodeID); was {
			closeNodeConn(nodeID)
		}
		return
	}
	notePingless(nodeID)
}

func notePingless(nodeID string) {
	if _, was := pingless.LoadOrStore(nodeID, true); !was {
		closeNodeConn(nodeID)
	}
}

// pingRefusals notices a node that answered the pings with a GOAWAY
// before its version was known.
func pingRefusals(nodeID string) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		err := invoker(ctx, method, req, reply, cc, opts...)
		if err != nil && strings.Contains(status.Convert(err).Message(), "too_many_pings") {
			notePingless(nodeID)
		}
		return err
	}
}
