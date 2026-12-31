package clusters

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
)

// Nodes is what the engine asks of a member's node (docs/cluster.md
// sections 2-4): through the Controller's connections, or janusctl's own
// (GRPC); the tests fake it. The context says for which cluster the
// orchestrator acts - what lets the writes through the members' locks.
type Nodes interface {
	Version(ctx context.Context, m Member) (*janusv1beta1.VersionResponse, error)
	Healthy(ctx context.Context, m Member) error
	// Probe: m reaches target (host:port) over TCP; a *ProbeError when it
	// can't connect.
	Probe(ctx context.Context, m Member, target string) error
	CertificateRequest(ctx context.Context, m Member) ([]byte, error)
	// ACMEStatus: m's letsencrypt extension - its certificates, the
	// thumbprint it answers HTTP-01 with.
	ACMEStatus(ctx context.Context, m Member) (*janusv1beta1.ACMEStatusResponse, error)
	// ACMEConfig: m's letsencrypt configuration, its secrets empty;
	// ACMEApply replaces it - an empty secret keeps m's; accountKey, PEM,
	// an account key to use from now on, "" to keep m's -, its refusal
	// worded as the node gives it.
	ACMEConfig(ctx context.Context, m Member) (*janusv1beta1.ACMEConfig, error)
	ACMEApply(ctx context.Context, m Member, cfg *janusv1beta1.ACMEConfig, accountKey string, validateOnly bool) error
	// ACMECheckPath: m fetches the CA's directory the way path says (nil:
	// its own); ACMERenew: m obtains names (none: every certificate) now.
	ACMECheckPath(ctx context.Context, m Member, path *janusv1beta1.ACMEPath) (*janusv1beta1.ACMECheckPathResponse, error)
	ACMERenew(ctx context.Context, m Member, names []string) ([]string, error)
	// A node-to-node state transfer's steps (Seed): a signing request
	// for m's transfer key; m's grant of one export to it - never the
	// identity; m pulling from addr with it.
	StateTransferRequest(ctx context.Context, m Member) ([]byte, error)
	StateExportGrant(ctx context.Context, m Member, csr []byte) (cert, ca []byte, err error)
	StateImportFrom(ctx context.Context, m Member, addr string, ca, cert []byte) (*janusv1beta1.StateImportResponse, error)
	ClusterGet(ctx context.Context, m Member) (*janusv1beta1.ClusterInfo, error)
	ClusterSet(ctx context.Context, m Member, req *janusv1beta1.ClusterSetRequest) (*janusv1beta1.ClusterInfo, error)
	ClusterLeave(ctx context.Context, m Member) error
	ClusterStatus(ctx context.Context, m Member) (*janusv1beta1.ClusterStatusResponse, error)
	ClusterDrain(ctx context.Context, m Member, timeout time.Duration) (string, error)
	ClusterUndrain(ctx context.Context, m Member) error
	// ClusterPull: what came, one line each.
	ClusterPull(ctx context.Context, m Member, from string, items []janusv1beta1.ClusterItem) ([]string, error)
	RotateTickets(ctx context.Context, m Member, renew bool) error
	HAProxyConfig(ctx context.Context, m Member) ([]byte, error)
	// HAProxyValidate also returns what m warns of in a valid cfg.
	HAProxyValidate(ctx context.Context, m Member, cfg []byte) (warnings []string, err error)
	HAProxyApply(ctx context.Context, m Member, cfg []byte) error
	Files(ctx context.Context, m Member) ([]*janusv1beta1.HAProxyFile, error)
	FileGet(ctx context.Context, m Member, name string) ([]byte, error)
	FilePut(ctx context.Context, m Member, name string, data []byte) error
	FileDelete(ctx context.Context, m Member, name string) error
	CertificateUpload(ctx context.Context, m Member, req *janusv1beta1.CertificateUploadRequest) error
	// ModuleConfig and ModuleApply: vrrp, bgp, firewall, security, waf -
	// the firewall's and the security policy's on trial, confirmed. A
	// member's security policy is read with its credentials masked.
	ModuleConfig(ctx context.Context, m Member, domain string) ([]byte, error)
	ModuleApply(ctx context.Context, m Member, domain string, cfg []byte, validateOnly bool) error
	// NetworkConfig and NetworkStatus: m's network configuration, and
	// what its interfaces hold (Readdress).
	NetworkConfig(ctx context.Context, m Member) (*janusv1beta1.NetworkConfig, error)
	NetworkStatus(ctx context.Context, m Member) (*janusv1beta1.NetworkStatusResponse, error)
	// Addresses: every address on m's interfaces, link-local ones too -
	// a router's route through m names one of them (RouterRoles).
	Addresses(ctx context.Context, m Member) ([]netip.Addr, error)
	// Prefixes: the same with their prefix lengths - an anycast address
	// is a host's (/32, /128): SharedAddresses.
	Prefixes(ctx context.Context, m Member) ([]netip.Prefix, error)
	// BootTime: when m's kernel booted - a reboot moves it (Upgrade).
	BootTime(ctx context.Context, m Member) (time.Time, error)
	// VRRPMasters: the VRRP instances m is MASTER of; none without
	// keepalived (Upgrade's order).
	VRRPMasters(ctx context.Context, m Member) ([]string, error)
	// Announcing: why m announces nothing to its BGP peers although it is
	// in service - its haproxy_* protocols down, no session established
	// exporting a route -; "" when it does, or has no BGP to announce
	// with. A member just back from a reboot announces again only once
	// its sessions are re-established.
	Announcing(ctx context.Context, m Member) (string, error)
	// ClusterHandoff has m copy another member's connections to it, or
	// stop - read again at once when it does already -, and holds or
	// refuses connections (janusv1beta1.ClusterHandoffRequest).
	ClusterHandoff(ctx context.Context, m Member, req *janusv1beta1.ClusterHandoffRequest) (*janusv1beta1.ClusterHandoffResponse, error)
}

// GRPC is Nodes over each member's gRPC connection.
type GRPC struct {
	// Conn is member m's connection.
	Conn func(ctx context.Context, m Member) (grpc.ClientConnInterface, error)
	// ConfirmFirewall confirms the ruleset on trial on m until revertAt -
	// over a connection opened after the apply, as the node wants.
	ConfirmFirewall func(ctx context.Context, m Member, revertAt time.Time) error
	// ConfirmSecurity does the same for a security policy on trial.
	ConfirmSecurity func(ctx context.Context, m Member, revertAt time.Time) error
}

// nodeError is a node's answer as the operator reads it.
func nodeError(err error) error {
	if err == nil {
		return nil
	}
	if s, ok := status.FromError(err); ok {
		return errors.New(s.Message())
	}
	return err
}

// onceMore runs call, and once more if the connection turned out dead:
// a member's shared connection from before its reboot looks fine until
// the first bytes sent on it come back as a reset (no keepalive pings
// it - see the Controller's nodeproxy.onceMore), so the first call after
// the member is back fails with Unavailable while grpc reconnects
// underneath; the second waits for the new connection, or the caller's
// deadline. An undrain sent as soon as a member answered again was lost
// that way (#438). Only for the calls a second run can't harm: reads,
// drain, undrain, ClusterSet - never an apply, an upload or anything a
// node makes anew, nor a call whose failure is the answer (BootTime).
func onceMore[T any](call func(opts ...grpc.CallOption) (T, error)) (T, error) {
	out, err := call()
	if status.Code(err) != codes.Unavailable {
		return out, err
	}
	return call(grpc.WaitForReady(true))
}

func (g GRPC) system(ctx context.Context, m Member) (janusv1beta1.SystemServiceClient, error) {
	conn, err := g.Conn(ctx, m)
	if err != nil {
		return nil, err
	}
	return janusv1beta1.NewSystemServiceClient(conn), nil
}

func (g GRPC) haproxy(ctx context.Context, m Member) (janusv1beta1.HAProxyServiceClient, error) {
	conn, err := g.Conn(ctx, m)
	if err != nil {
		return nil, err
	}
	return janusv1beta1.NewHAProxyServiceClient(conn), nil
}

func (g GRPC) network(ctx context.Context, m Member) (janusv1beta1.NetworkServiceClient, error) {
	conn, err := g.Conn(ctx, m)
	if err != nil {
		return nil, err
	}
	return janusv1beta1.NewNetworkServiceClient(conn), nil
}

func (g GRPC) cluster(ctx context.Context, m Member) (janusv1beta1.ClusterServiceClient, error) {
	conn, err := g.Conn(ctx, m)
	if err != nil {
		return nil, err
	}
	return janusv1beta1.NewClusterServiceClient(conn), nil
}

func (g GRPC) Version(ctx context.Context, m Member) (*janusv1beta1.VersionResponse, error) {
	c, err := g.system(ctx, m)
	if err != nil {
		return nil, err
	}
	v, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.VersionResponse, error) {
		return c.Version(ctx, &emptypb.Empty{}, opts...)
	})
	return v, nodeError(err)
}

func (g GRPC) Healthy(ctx context.Context, m Member) error {
	c, err := g.haproxy(ctx, m)
	if err != nil {
		return err
	}
	_, err = onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.ShowInfoResponse, error) {
		return c.ShowInfo(ctx, &emptypb.Empty{}, opts...)
	})
	return nodeError(err)
}

func (g GRPC) Probe(ctx context.Context, m Member, target string) error {
	c, err := g.system(ctx, m)
	if err != nil {
		return err
	}
	stream, err := c.Probe(ctx, &janusv1beta1.ProbeRequest{Kind: "tcp", Target: target})
	if err != nil {
		return nodeError(err)
	}
	var last string
	for {
		ev, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nodeError(err)
		}
		if ev.GetStage() == "connect" {
			if ev.GetOk() {
				return nil
			}
			last = ev.GetMessage()
		}
	}
	if last == "" {
		last = "no connection"
	}
	return &ProbeError{Msg: last}
}

// ProbeError: the member asked couldn't connect to the target - an
// answer, not a failure to ask.
type ProbeError struct{ Msg string }

func (e *ProbeError) Error() string { return e.Msg }

func (g GRPC) CertificateRequest(ctx context.Context, m Member) ([]byte, error) {
	c, err := g.system(ctx, m)
	if err != nil {
		return nil, err
	}
	resp, err := c.CertificateRequest(ctx, &janusv1beta1.CertificateRequestRequest{Purpose: janusv1beta1.CertificatePurpose_CERTIFICATE_PURPOSE_CLUSTER_MEMBER})
	if err != nil {
		return nil, nodeError(err)
	}
	return resp.GetCsr(), nil
}

func (g GRPC) ACMEStatus(ctx context.Context, m Member) (*janusv1beta1.ACMEStatusResponse, error) {
	c, err := g.haproxy(ctx, m)
	if err != nil {
		return nil, err
	}
	st, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.ACMEStatusResponse, error) {
		return c.ACMEStatus(ctx, &emptypb.Empty{}, opts...)
	})
	return st, nodeError(err)
}

func (g GRPC) ACMEConfig(ctx context.Context, m Member) (*janusv1beta1.ACMEConfig, error) {
	c, err := g.haproxy(ctx, m)
	if err != nil {
		return nil, err
	}
	resp, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.ACMEGetConfigResponse, error) {
		return c.ACMEGetConfig(ctx, &emptypb.Empty{}, opts...)
	})
	if err != nil {
		return nil, nodeError(err)
	}
	if resp.GetConfig() == nil {
		return &janusv1beta1.ACMEConfig{}, nil
	}
	return resp.GetConfig(), nil
}

func (g GRPC) ACMEApply(ctx context.Context, m Member, cfg *janusv1beta1.ACMEConfig, accountKey string, validateOnly bool) error {
	c, err := g.haproxy(ctx, m)
	if err != nil {
		return err
	}
	resp, err := c.ACMEApplyConfig(ctx, &janusv1beta1.ACMEApplyConfigRequest{Config: cfg, AccountKey: accountKey, ValidateOnly: validateOnly})
	if err != nil {
		return nodeError(err)
	}
	if !resp.GetAccepted() {
		return fmt.Errorf("letsencrypt.json: %s", strings.Join(resp.GetErrors(), "; "))
	}
	return nil
}

func (g GRPC) ACMECheckPath(ctx context.Context, m Member, path *janusv1beta1.ACMEPath) (*janusv1beta1.ACMECheckPathResponse, error) {
	c, err := g.haproxy(ctx, m)
	if err != nil {
		return nil, err
	}
	resp, err := c.ACMECheckPath(ctx, &janusv1beta1.ACMECheckPathRequest{Path: path})
	return resp, nodeError(err)
}

func (g GRPC) ACMERenew(ctx context.Context, m Member, names []string) ([]string, error) {
	c, err := g.haproxy(ctx, m)
	if err != nil {
		return nil, err
	}
	resp, err := c.ACMERenew(ctx, &janusv1beta1.ACMERenewRequest{Names: names})
	return resp.GetNames(), nodeError(err)
}

func (g GRPC) StateTransferRequest(ctx context.Context, m Member) ([]byte, error) {
	c, err := g.system(ctx, m)
	if err != nil {
		return nil, err
	}
	resp, err := c.CertificateRequest(ctx, &janusv1beta1.CertificateRequestRequest{Purpose: janusv1beta1.CertificatePurpose_CERTIFICATE_PURPOSE_STATE_TRANSFER})
	if err != nil {
		return nil, nodeError(err)
	}
	return resp.GetCsr(), nil
}

func (g GRPC) StateExportGrant(ctx context.Context, m Member, csr []byte) ([]byte, []byte, error) {
	c, err := g.system(ctx, m)
	if err != nil {
		return nil, nil, err
	}
	resp, err := c.StateExportGrant(ctx, &janusv1beta1.StateExportGrantRequest{Csr: csr})
	if err != nil {
		return nil, nil, nodeError(err)
	}
	return resp.GetCertificate(), resp.GetCa(), nil
}

func (g GRPC) StateImportFrom(ctx context.Context, m Member, addr string, ca, cert []byte) (*janusv1beta1.StateImportResponse, error) {
	c, err := g.system(ctx, m)
	if err != nil {
		return nil, err
	}
	resp, err := c.StateImportFrom(ctx, &janusv1beta1.StateImportFromRequest{Address: addr, Ca: ca, Certificate: cert, Options: &janusv1beta1.StateImportOptions{}})
	return resp, nodeError(err)
}

func (g GRPC) ClusterGet(ctx context.Context, m Member) (*janusv1beta1.ClusterInfo, error) {
	c, err := g.cluster(ctx, m)
	if err != nil {
		return nil, err
	}
	info, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.ClusterInfo, error) {
		return c.ClusterGet(ctx, &emptypb.Empty{}, opts...)
	})
	return info, nodeError(err)
}

func (g GRPC) ClusterSet(ctx context.Context, m Member, req *janusv1beta1.ClusterSetRequest) (*janusv1beta1.ClusterInfo, error) {
	c, err := g.cluster(ctx, m)
	if err != nil {
		return nil, err
	}
	info, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.ClusterInfo, error) {
		return c.ClusterSet(ctx, req, opts...)
	})
	return info, nodeError(err)
}

func (g GRPC) ClusterLeave(ctx context.Context, m Member) error {
	c, err := g.cluster(ctx, m)
	if err != nil {
		return err
	}
	_, err = c.ClusterLeave(ctx, &emptypb.Empty{})
	return nodeError(err)
}

func (g GRPC) ClusterStatus(ctx context.Context, m Member) (*janusv1beta1.ClusterStatusResponse, error) {
	c, err := g.cluster(ctx, m)
	if err != nil {
		return nil, err
	}
	st, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.ClusterStatusResponse, error) {
		return c.ClusterStatus(ctx, &emptypb.Empty{}, opts...)
	})
	return st, nodeError(err)
}

func (g GRPC) ClusterDrain(ctx context.Context, m Member, timeout time.Duration) (string, error) {
	c, err := g.cluster(ctx, m)
	if err != nil {
		return "", err
	}
	last, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.ClusterDrainProgress, error) {
		stream, err := c.ClusterDrain(ctx, &janusv1beta1.ClusterDrainRequest{TimeoutSeconds: uint32(timeout.Seconds())}, opts...)
		if err != nil {
			return nil, err
		}
		var last *janusv1beta1.ClusterDrainProgress
		for {
			p, err := stream.Recv()
			if err == io.EOF {
				return last, nil
			}
			if err != nil {
				if last != nil {
					// The node had begun: what it said stands, not a retry.
					return last, status.Error(codes.Aborted, status.Convert(err).Message())
				}
				return nil, err
			}
			last = p
		}
	})
	if err != nil {
		return "", nodeError(err)
	}
	if last == nil {
		return "", errors.New("the node said nothing of the drain")
	}
	if !last.GetDone() {
		return last.GetMessage(), errors.New(last.GetMessage())
	}
	return last.GetMessage(), nil
}

func (g GRPC) ClusterUndrain(ctx context.Context, m Member) error {
	c, err := g.cluster(ctx, m)
	if err != nil {
		return err
	}
	_, err = onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.ClusterInfo, error) {
		return c.ClusterUndrain(ctx, &emptypb.Empty{}, opts...)
	})
	return nodeError(err)
}

func (g GRPC) ClusterHandoff(ctx context.Context, m Member, req *janusv1beta1.ClusterHandoffRequest) (*janusv1beta1.ClusterHandoffResponse, error) {
	c, err := g.cluster(ctx, m)
	if err != nil {
		return nil, err
	}
	resp, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.ClusterHandoffResponse, error) {
		return c.ClusterHandoff(ctx, req, opts...)
	})
	return resp, nodeError(err)
}

func (g GRPC) ClusterPull(ctx context.Context, m Member, from string, items []janusv1beta1.ClusterItem) ([]string, error) {
	c, err := g.cluster(ctx, m)
	if err != nil {
		return nil, err
	}
	stream, err := c.ClusterPull(ctx, &janusv1beta1.ClusterPullRequest{From: from, Items: items})
	if err != nil {
		return nil, nodeError(err)
	}
	var lines []string
	for {
		p, err := stream.Recv()
		if err == io.EOF {
			return lines, nil
		}
		if err != nil {
			return lines, nodeError(err)
		}
		line := p.GetMessage()
		if p.GetName() != "" {
			line = p.GetName() + ": " + line
		}
		lines = append(lines, line)
	}
}

func (g GRPC) RotateTickets(ctx context.Context, m Member, renew bool) error {
	c, err := g.cluster(ctx, m)
	if err != nil {
		return err
	}
	_, err = c.TLSTicketKeysRotate(ctx, &janusv1beta1.TLSTicketKeysRotateRequest{Renew: renew})
	return nodeError(err)
}

func (g GRPC) HAProxyConfig(ctx context.Context, m Member) ([]byte, error) {
	c, err := g.haproxy(ctx, m)
	if err != nil {
		return nil, err
	}
	resp, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.GetConfigResponse, error) {
		return c.GetConfig(ctx, &emptypb.Empty{}, opts...)
	})
	if err != nil {
		return nil, nodeError(err)
	}
	if resp.GetRedacted() {
		return nil, errors.New("the node masked its configuration: the cluster engine may not apply one there")
	}
	return resp.GetConfig(), nil
}

func (g GRPC) HAProxyValidate(ctx context.Context, m Member, cfg []byte) ([]string, error) {
	c, err := g.haproxy(ctx, m)
	if err != nil {
		return nil, err
	}
	resp, err := c.ValidateConfig(ctx, &janusv1beta1.ValidateConfigRequest{Config: cfg})
	if err != nil {
		return nil, nodeError(err)
	}
	if !resp.GetValid() {
		return nil, fmt.Errorf("haproxy.cfg: %s", strings.Join(resp.GetErrors(), "; "))
	}
	return resp.GetWarnings(), nil
}

func (g GRPC) HAProxyApply(ctx context.Context, m Member, cfg []byte) error {
	c, err := g.haproxy(ctx, m)
	if err != nil {
		return err
	}
	stream, err := c.ApplyConfig(ctx, &janusv1beta1.ApplyConfigRequest{Config: cfg})
	if err != nil {
		return nodeError(err)
	}
	for {
		p, err := stream.Recv()
		if err == io.EOF {
			return errors.New("the node stopped before saying the configuration was applied")
		}
		if err != nil {
			return nodeError(err)
		}
		switch p.GetStage() {
		case "rejected":
			return fmt.Errorf("haproxy.cfg rejected: %s", p.GetMessage())
		case "done":
			if p.GetAccepted() {
				return nil
			}
			return fmt.Errorf("haproxy.cfg: %s", p.GetMessage())
		}
	}
}

func (g GRPC) Files(ctx context.Context, m Member) ([]*janusv1beta1.HAProxyFile, error) {
	c, err := g.haproxy(ctx, m)
	if err != nil {
		return nil, err
	}
	resp, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.FileListResponse, error) {
		return c.FileList(ctx, &emptypb.Empty{}, opts...)
	})
	if err != nil {
		return nil, nodeError(err)
	}
	return resp.GetFiles(), nil
}

func (g GRPC) FileGet(ctx context.Context, m Member, name string) ([]byte, error) {
	c, err := g.haproxy(ctx, m)
	if err != nil {
		return nil, err
	}
	resp, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.FileGetResponse, error) {
		return c.FileGet(ctx, &janusv1beta1.FileGetRequest{Name: name}, opts...)
	})
	if err != nil {
		return nil, nodeError(err)
	}
	return resp.GetContent(), nil
}

func (g GRPC) FilePut(ctx context.Context, m Member, name string, data []byte) error {
	c, err := g.haproxy(ctx, m)
	if err != nil {
		return err
	}
	_, err = c.FilePut(ctx, &janusv1beta1.FilePutRequest{Name: name, Content: data})
	return nodeError(err)
}

func (g GRPC) FileDelete(ctx context.Context, m Member, name string) error {
	c, err := g.haproxy(ctx, m)
	if err != nil {
		return err
	}
	_, err = c.FileDelete(ctx, &janusv1beta1.FileDeleteRequest{Name: name})
	return nodeError(err)
}

func (g GRPC) CertificateUpload(ctx context.Context, m Member, req *janusv1beta1.CertificateUploadRequest) error {
	c, err := g.haproxy(ctx, m)
	if err != nil {
		return err
	}
	_, err = c.CertificateUpload(ctx, req)
	return nodeError(err)
}

func (g GRPC) ModuleConfig(ctx context.Context, m Member, domain string) ([]byte, error) {
	if domain == "waf" {
		c, err := g.haproxy(ctx, m)
		if err != nil {
			return nil, err
		}
		// Nothing when it has no policy.
		resp, err := c.WAFGetPolicy(ctx, &emptypb.Empty{})
		if err != nil || resp.GetIsDefault() {
			return nil, nodeError(err)
		}
		return resp.GetPolicy(), nil
	}
	if domain == "security" {
		conn, err := g.Conn(ctx, m)
		if err != nil {
			return nil, err
		}
		// Its credentials masked, as the node gives it to anyone; nothing
		// when it has no policy.
		resp, err := janusv1beta1.NewSecurityServiceClient(conn).SecurityGetPolicy(ctx, &emptypb.Empty{})
		if err != nil || resp.GetIsDefault() {
			return nil, nodeError(err)
		}
		return resp.GetPolicy(), nil
	}
	c, err := g.network(ctx, m)
	if err != nil {
		return nil, err
	}
	switch domain {
	case "vrrp":
		resp, err := c.VRRPGetConfig(ctx, &emptypb.Empty{})
		return resp.GetConfig(), nodeError(err)
	case "bgp":
		resp, err := c.BGPGetConfig(ctx, &emptypb.Empty{})
		return resp.GetConfig(), nodeError(err)
	case "firewall":
		resp, err := c.FirewallGetRuleset(ctx, &emptypb.Empty{})
		return resp.GetRuleset(), nodeError(err)
	}
	return nil, fmt.Errorf("unknown module %q", domain)
}

func (g GRPC) ModuleApply(ctx context.Context, m Member, domain string, cfg []byte, validateOnly bool) error {
	if domain == "waf" {
		c, err := g.haproxy(ctx, m)
		if err != nil {
			return err
		}
		// No trial: a WAF policy can't cut a member off from its API.
		resp, err := c.WAFApplyPolicy(ctx, &janusv1beta1.WAFApplyPolicyRequest{Policy: cfg, ValidateOnly: validateOnly})
		if err != nil {
			return nodeError(err)
		}
		if !resp.GetAccepted() {
			return fmt.Errorf("%s: %s", WAFFile, strings.Join(resp.GetErrors(), "; "))
		}
		return nil
	}
	if domain == "security" {
		conn, err := g.Conn(ctx, m)
		if err != nil {
			return err
		}
		resp, err := janusv1beta1.NewSecurityServiceClient(conn).SecurityApplyPolicy(ctx, &janusv1beta1.SecurityApplyPolicyRequest{Policy: cfg, ValidateOnly: validateOnly})
		if err != nil {
			return nodeError(err)
		}
		if !resp.GetAccepted() {
			return fmt.Errorf("%s: %s", SecurityFile, strings.Join(resp.GetErrors(), "; "))
		}
		if validateOnly || resp.GetRevertAtUnix() == 0 {
			return nil
		}
		if g.ConfirmSecurity == nil {
			return fmt.Errorf("%s: on trial, and nothing here confirms it - it reverts by itself", SecurityFile)
		}
		if err := g.ConfirmSecurity(ctx, m, time.Unix(resp.GetRevertAtUnix(), 0)); err != nil {
			return fmt.Errorf("%s: not confirmed - %v", SecurityFile, err)
		}
		return nil
	}
	c, err := g.network(ctx, m)
	if err != nil {
		return err
	}
	// keepalived or BIRD refusing a configuration is an answer, not a
	// gRPC error: accepted false, their messages in errors. Taken for a
	// success, a refused keepalived.conf was journaled "applied" while the
	// members ran no VRRP at all (the Proxmox proof of #515, 2026-11-15).
	switch domain {
	case "vrrp":
		resp, err := c.VRRPApplyConfig(ctx, &janusv1beta1.VRRPApplyConfigRequest{Config: cfg, ValidateOnly: validateOnly})
		if err != nil {
			return nodeError(err)
		}
		return refused("keepalived.conf", resp.GetAccepted(), resp.GetErrors())
	case "bgp":
		resp, err := c.BGPApplyConfig(ctx, &janusv1beta1.BGPApplyConfigRequest{Config: cfg, ValidateOnly: validateOnly})
		if err != nil {
			return nodeError(err)
		}
		return refused("bird.conf", resp.GetAccepted(), resp.GetErrors())
	case "firewall":
		resp, err := c.FirewallApplyRuleset(ctx, &janusv1beta1.FirewallApplyRulesetRequest{Ruleset: cfg, ValidateOnly: validateOnly})
		if err != nil {
			return nodeError(err)
		}
		if !resp.GetAccepted() {
			return fmt.Errorf("firewall.nft: %s", strings.Join(resp.GetErrors(), "; "))
		}
		if validateOnly || resp.GetRevertAtUnix() == 0 {
			return nil
		}
		if err := g.ConfirmFirewall(ctx, m, time.Unix(resp.GetRevertAtUnix(), 0)); err != nil {
			return fmt.Errorf("firewall.nft: not confirmed - %v", err)
		}
		return nil
	}
	return fmt.Errorf("unknown module %q", domain)
}

// refused is a module daemon's answer to an apply or a check, as an
// error: nil when it accepted file, else what it said.
func refused(file string, accepted bool, errs []string) error {
	if accepted {
		return nil
	}
	if len(errs) == 0 {
		return fmt.Errorf("%s: refused, without a reason given", file)
	}
	return fmt.Errorf("%s: %s", file, strings.Join(errs, "; "))
}

func (g GRPC) Addresses(ctx context.Context, m Member) ([]netip.Addr, error) {
	prefixes, err := g.Prefixes(ctx, m)
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, p := range prefixes {
		out = append(out, p.Addr())
	}
	return out, nil
}

func (g GRPC) NetworkConfig(ctx context.Context, m Member) (*janusv1beta1.NetworkConfig, error) {
	c, err := g.network(ctx, m)
	if err != nil {
		return nil, err
	}
	resp, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.NetworkConfigGetResponse, error) {
		return c.NetworkConfigGet(ctx, &emptypb.Empty{}, opts...)
	})
	if err != nil {
		return nil, nodeError(err)
	}
	return resp.GetConfig(), nil
}

func (g GRPC) NetworkStatus(ctx context.Context, m Member) (*janusv1beta1.NetworkStatusResponse, error) {
	c, err := g.network(ctx, m)
	if err != nil {
		return nil, err
	}
	st, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.NetworkStatusResponse, error) {
		return c.NetworkStatus(ctx, &emptypb.Empty{}, opts...)
	})
	return st, nodeError(err)
}

func (g GRPC) Prefixes(ctx context.Context, m Member) ([]netip.Prefix, error) {
	st, err := g.NetworkStatus(ctx, m)
	if err != nil {
		return nil, err
	}
	var out []netip.Prefix
	for _, i := range st.GetInterfaces() {
		for _, a := range i.GetAddresses() {
			if p, err := netip.ParsePrefix(a); err == nil {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

func (g GRPC) BootTime(ctx context.Context, m Member) (time.Time, error) {
	c, err := g.system(ctx, m)
	if err != nil {
		return time.Time{}, err
	}
	// Never onceMore: an update's waitBack learns that the member went
	// through a reboot from this call failing - tried again until the
	// member is back, it answered after a quick reboot, and a member that
	// reverted to the slot it left read as never rebooted (v2026.10.31's
	// build, qemu-cluster-upgrade-test's failed update).
	st, err := c.SystemStat(ctx, &emptypb.Empty{})
	if err != nil {
		return time.Time{}, nodeError(err)
	}
	return time.Unix(int64(st.GetBootTimeUnix()), 0), nil //nolint:gosec // G115: a boot time in seconds fits
}

func (g GRPC) VRRPMasters(ctx context.Context, m Member) ([]string, error) {
	c, err := g.network(ctx, m)
	if err != nil {
		return nil, err
	}
	st, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.VRRPStatusResponse, error) {
		return c.VRRPStatus(ctx, &emptypb.Empty{}, opts...)
	})
	if err != nil {
		if s, ok := status.FromError(err); ok && s.Code() == codes.FailedPrecondition {
			return nil, nil // no keepalived in its image
		}
		return nil, nodeError(err)
	}
	var out []string
	for _, in := range st.GetInstances() {
		if in.GetRole() == "MASTER" {
			out = append(out, in.GetName())
		}
	}
	return out, nil
}

func (g GRPC) Announcing(ctx context.Context, m Member) (string, error) {
	c, err := g.network(ctx, m)
	if err != nil {
		return "", err
	}
	st, err := onceMore(func(opts ...grpc.CallOption) (*janusv1beta1.BGPStatusResponse, error) {
		return c.BGPStatus(ctx, &emptypb.Empty{}, opts...)
	})
	if err != nil {
		if s, ok := status.FromError(err); ok && s.Code() == codes.FailedPrecondition {
			return "", nil // no BIRD in its image
		}
		return "", nodeError(err)
	}
	return announcing(st), nil
}

// announcing is why a node whose BGP status is st announces nothing,
// "" when it does or has nothing to announce (Nodes.Announcing).
func announcing(st *janusv1beta1.BGPStatusResponse) string {
	if st.GetState() != janusv1beta1.ModuleState_MODULE_STATE_RUNNING {
		return ""
	}
	gated, sessions, exporting := false, 0, false
	for _, p := range st.GetProtocols() {
		if strings.HasPrefix(p.GetName(), "haproxy_") {
			gated = true
			if p.GetHeldDown() || p.GetState() != "up" {
				return fmt.Sprintf("its protocol %s is %s", p.GetName(), map[bool]string{true: "held down", false: p.GetState()}[p.GetHeldDown()])
			}
		}
		if p.GetProtocol() != "BGP" {
			continue
		}
		sessions++
		if p.GetBgpState() != "Established" && !strings.Contains(p.GetInfo(), "Established") {
			continue
		}
		for _, ch := range p.GetChannels() {
			if ch.GetExported() > 0 {
				exporting = true
			}
		}
	}
	if gated && sessions > 0 && !exporting {
		return "no BGP session established exports its routes yet"
	}
	return ""
}
