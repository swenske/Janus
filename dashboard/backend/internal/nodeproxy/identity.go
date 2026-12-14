package nodeproxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/swenske/Janus/dashboard/backend/internal/store"
	"github.com/swenske/Janus/internal/pki"
	"github.com/swenske/Janus/internal/rbac"
)

// FleetIdentity is the Controller's own client certificate for a node
// once its fleet is set up (dashboard/backend/internal/fleet) - set by
// dashboardd: the one that node's bundle lets in, after a renewal of the
// issuing CA. A node that trusts the fleet is reached with it; one that
// doesn't yet, with the service credential the Controller got when it
// added it.
var FleetIdentity func(node *store.Node) (*tls.Certificate, error)

// User is whom a call to a node is made for: a node lets a fleet
// certificate act only for the user it names (internal/api/authz.go),
// and logs that user.
type User struct {
	Name string
	// Perms are the ways the user may act on this node, the strongest
	// first. A call goes with the first whose role and domains allow it -
	// or, when none's role does, the first whose domains reach it: the
	// node is the judge of roles, and says why it refuses. One no
	// permission's domains reach, the Controller refuses before it leaves.
	Perms []Perm
}

// Perm is a node role (os:...) narrowed to some domains (internal/rbac;
// none: every domain).
type Perm struct {
	Role    string
	Domains []string
}

// permFor is the permission a call of method goes with (Perms).
func (u User) permFor(method string) (Perm, bool) {
	var reaching *Perm
	for i, p := range u.Perms {
		if !rbac.InDomains(method, p.Domains) {
			continue
		}
		if rbac.Allowed(method, []string{p.Role}) {
			return p, true
		}
		if reaching == nil {
			reaching = &u.Perms[i]
		}
	}
	if reaching != nil {
		return *reaching, true
	}
	return Perm{}, false
}

// Allows reports whether u may call method ("/janus.v1beta1.Service/
// Method"): a permission's role and domains.
func (u User) Allows(method string) bool {
	for _, p := range u.Perms {
		if rbac.InDomains(method, p.Domains) && rbac.Allowed(method, []string{p.Role}) {
			return true
		}
	}
	return false
}

// May is the RPCs u may call ("Service/Method"), sorted.
func (u User) May() []string {
	var out []string
	for m := range rbac.Required {
		if u.Allows(m) {
			out = append(out, strings.TrimPrefix(m, "/janus.v1beta1."))
		}
	}
	slices.Sort(out)
	return out
}

// Roles are u's node roles, the highest first.
func (u User) Roles() []string {
	var out []string
	for _, p := range u.Perms {
		if !slices.Contains(out, p.Role) {
			out = append(out, p.Role)
		}
	}
	return out
}

// Automation is the Controller's own work - what no page asked for.
var Automation = User{Name: "automation", Perms: []Perm{{Role: pki.RoleAdmin}}}

type userKey struct{}

// WithUser makes the calls to nodes under ctx for u.
func WithUser(ctx context.Context, u User) context.Context {
	return context.WithValue(ctx, userKey{}, u)
}

// UserOf is whom the calls under ctx are made for: Automation when
// nobody is named.
func UserOf(ctx context.Context) User { return userOf(ctx) }

func userOf(ctx context.Context) User {
	if u, ok := ctx.Value(userKey{}).(User); ok {
		return u
	}
	return Automation
}

// userName is a name a node accepts for a user (its userNamePattern).
var userName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._@:+-]{0,63}$`)

// actingFor is ctx for a call of method made for its user, with the
// permission that lets it through - refused here when none does.
func actingFor(ctx context.Context, method string) (context.Context, error) {
	u := userOf(ctx)
	p, ok := u.permFor(method)
	if !ok {
		return nil, status.Errorf(codes.PermissionDenied, "%s may not call %s on this node", u.Name, strings.TrimPrefix(method, "/janus.v1beta1."))
	}
	if !userName.MatchString(u.Name) {
		u.Name = "unnamed"
	}
	kv := []string{pki.AsUserKey, u.Name, pki.AsRolesKey, p.Role}
	if len(p.Domains) > 0 {
		kv = append(kv, pki.AsDomainsKey, strings.Join(p.Domains, ","))
	}
	return metadata.AppendToOutgoingContext(ctx, kv...), nil
}

// nodeTLS is how the Controller authenticates to node, and checks it's
// the node: its fleet certificate (fleet - once the node trusts the
// fleet, or to check it does) - or cert, given -, else the node's
// service credential; the node's server certificate checked against the
// node's own CA either way.
func nodeTLS(node *store.Node, fleet bool, cert *tls.Certificate) (*tls.Config, error) {
	var cfg *tls.Config
	if !fleet {
		cert, key := node.ServiceCredential()
		c, err := pki.ClientTLSConfig(node.CA(), cert, key)
		if err != nil {
			return nil, err
		}
		cfg = c
	} else {
		if FleetIdentity == nil && cert == nil {
			return nil, errors.New("the node trusts the fleet, but this Controller has no fleet certificate")
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(node.CA()) {
			return nil, fmt.Errorf("node %s: no valid certificates in its CA", node.ID)
		}
		cfg = &tls.Config{
			RootCAs:    pool,
			MinVersion: tls.VersionTLS13,
			GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
				if cert != nil {
					return cert, nil
				}
				return FleetIdentity(node)
			},
		}
	}
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		followCA(node, cs.VerifiedChains)
		return nil
	}
	return cfg, nil
}

// NodeCA records a node's new CA (PEM) - set by dashboardd (the store).
var NodeCA func(node *store.Node, caPEM []byte) error

// followCA records node's new CA when it replaced it: the chain then
// goes through the new CA, cross-signed by the one pinned
// (pki.ServerCert.Rotate) - pinned in its place, so the Controller keeps
// reaching the node, and follows it again at its next rotation.
func followCA(node *store.Node, chains [][]*x509.Certificate) {
	if NodeCA == nil || len(chains) == 0 || len(chains[0]) < 3 {
		return
	}
	next := chains[0][len(chains[0])-2]
	if !next.IsCA {
		return
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: next.Raw})
	if bytes.Equal(caPEM, node.CA()) {
		return
	}
	if err := NodeCA(node, caPEM); err != nil {
		log.Printf("node %s (%s): replaced its CA, but recording the new one failed: %v", node.Name, node.ID, err)
		return
	}
	log.Printf("node %s (%s): replaced its CA - the Controller now pins the new one", node.Name, node.ID)
}

// dialOptions are what every connection to node takes: nodeTLS, as the
// node trusts the fleet or not, and the user each call is made for
// (WithUser; Automation by default).
func dialOptions(node *store.Node) ([]grpc.DialOption, error) {
	return dialOptionsWith(node, node.TrustsFleet(), nil)
}

func dialOptionsWith(node *store.Node, fleet bool, cert *tls.Certificate) ([]grpc.DialOption, error) {
	tlsConfig, err := nodeTLS(node, fleet, cert)
	if err != nil {
		return nil, fmt.Errorf("build TLS config: %w", err)
	}
	return []grpc.DialOption{
		grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)),
		grpc.WithChainUnaryInterceptor(unaryToNode),
		grpc.WithChainStreamInterceptor(func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
			ctx, err := actingFor(ctx, method)
			if err != nil {
				return nil, err
			}
			return streamer(ctx, desc, cc, method, opts...)
		}),
	}, nil
}

// unaryToNode is every unary call to a node: made for its user
// (actingFor), and a read tried once more when the node's connection
// broke under it (readOnceMore).
func unaryToNode(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	ctx, err := actingFor(ctx, method)
	if err != nil {
		return err
	}
	return readOnceMore(ctx, method, req, reply, cc, invoker, opts...)
}

// readOnceMore calls a read again, once, when its first try failed with
// Unavailable: the shared connection to a node that went down without
// closing it - a power-off, a power cut, a hypervisor's reset: no FIN -
// looks fine until the first bytes sent on it come back as a reset from
// the node that started again, so the first call after the node is back
// failed ("read: connection reset by peer", a 502 on the node's page)
// while the next one, on the connection grpc opened again, worked
// (#867; #438 was the same after a reboot, onceMore for the calls nothing
// retries). The second try waits for that new connection (the channel
// connects again; a call without WaitForReady waits while it does, and
// fails at once if the node doesn't answer). Only reads, which a node
// may serve twice: a change whose answer was lost may have been made - a
// reset doesn't say whether the node got the call before it went down -
// and is never sent again; a refused certificate stands.
//
// The connection is down by then, and grpc dials again after its backoff
// (up to 5 s) while a call that doesn't wait fails at once: the second
// try asks for the connection now and waits for it reconnectWait at most
// - a node that is back answers in a handshake's time; one that isn't
// gets the first try's error (#894).
func readOnceMore(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	err := invoker(ctx, method, req, reply, cc, opts...)
	if status.Code(err) != codes.Unavailable || RefusedCertificate(err) || ctx.Err() != nil || rbac.EffectOf(method) != rbac.EffectRead {
		return err
	}
	if cc != nil {
		cc.ResetConnectBackoff()
	}
	wait, cancel := context.WithTimeout(ctx, reconnectWait)
	defer cancel()
	again := invoker(wait, method, req, reply, cc, append(opts, grpc.WaitForReady(true))...)
	if again != nil && ctx.Err() == nil && wait.Err() != nil {
		return err
	}
	return again
}

// reconnectWait bounds readOnceMore's wait for a new connection.
var reconnectWait = 2 * time.Second

// Reconnect drops node's shared connection: the next call dials again -
// after the node starts trusting the fleet, or its CA changed.
func Reconnect(nodeID string) { closeNodeConn(nodeID) }
