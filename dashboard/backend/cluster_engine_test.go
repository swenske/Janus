package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/swenske/Janus/dashboard/backend/internal/store"
	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/acme"
	"github.com/swenske/Janus/internal/clusters"
	"github.com/swenske/Janus/internal/security"
	"github.com/swenske/Janus/internal/waf"
)

// fakeMember is a node as the cluster engine sees it.
type fakeMember struct {
	schematic string
	healthy   bool
	info      *janusv1beta1.ClusterInfo
	cfg       []byte
	files     map[string][]byte
	secret    map[string]bool
	modules   map[string][]byte
	// learning: its HAProxy hasn't learnt its stick tables; alone: no
	// peer up; drained: the node's own, member or not.
	learning, alone, drained bool
	// undrained: when ClusterUndrain last ran (ClusterInfo.undrained_unix).
	undrained int64
	// version and slot: what it runs; boot: when it booted; down: it
	// doesn't answer (rebooting); masters: its VRRP MASTER instances;
	// learnAfter: ClusterStatus calls before learning is over.
	version, slot string
	// settingsUsed: what its Version says its settings use;
	// extensions: the extensions it says it runs.
	settingsUsed, extensions []string
	boot                     time.Time
	down                     bool
	masters                  []string
	learnAfter               int
	// announceAfter: Announcing calls before it announces its routes;
	// downFor: BootTime calls it doesn't answer (rebooting).
	announceAfter, downFor int
	// acme: its letsencrypt extension; nil: not in its image. acmeCfg:
	// its configuration, secrets and all.
	acme    *janusv1beta1.ACMEStatusResponse
	acmeCfg *janusv1beta1.ACMEConfig
	// acmeKey: the account key it was given; renewed: what ACMERenew
	// asked of it; answeredWhenOrders: what the other nodes answered
	// HTTP-01 with when it could last order with a configuration given -
	// at once, or when told it orders again (heldConfig: it followed
	// another member when given one).
	acmeKey            string
	renewed            []string
	answeredWhenOrders map[string]string
	heldConfig         bool
	// set: what the last ClusterSet said.
	set *janusv1beta1.ClusterSetRequest
	// addrs: the addresses on its interfaces besides its member address
	// (a link-local one, as a router's IPv6 route names).
	addrs []netip.Addr
	// noHandoff: why it can't hand connections over (ClusterInfo);
	// flows: its open connections, counted down by each ClusterHandoff
	// reading them (they end); handoffs: whose it copies, until when.
	noHandoff string
	// oldRelease: a release before ClusterHandoff, which says nothing.
	oldRelease bool
	// noSecurityLock: a release that can't lock the security policy.
	noSecurityLock bool
	flows          int
	handoffs       map[string]time.Time
	// netcfg: its network configuration; nil: its member address,
	// static, on "lan" (fakeNetwork).
	netcfg *janusv1beta1.NetworkConfig
	// leases: what DHCP gave its interfaces, by name; an interface left
	// out holds its member address (NetworkStatus).
	leases map[string]string
}

// clusterFake answers the cluster engine for every node, and keeps what
// it was asked, in order.
type clusterFake struct {
	mu       sync.Mutex
	nodes    map[string]*fakeMember // by node name
	calls    []string               // "node method[ detail]"
	fail     map[string]error       // "node method" -> error
	unreach  map[[2]string]bool     // node -> target name
	byAddr   map[string]string      // API address -> node name
	silent   map[string]bool        // API addresses nothing answers at
	warnings []string               // HAProxyValidate's
	notAfter time.Time              // the member certificates' expiry ClusterGet reports
}

func (f *clusterFake) call(m clusters.Member, method, detail string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := m.Name + " " + method
	if detail != "" {
		c += " " + detail
	}
	f.calls = append(f.calls, c)
	return f.fail[m.Name+" "+method]
}

func (f *clusterFake) node(m clusters.Member) *fakeMember {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nodes[m.Name]
}

func (f *clusterFake) Version(_ context.Context, m clusters.Member) (*janusv1beta1.VersionResponse, error) {
	if err := f.call(m, "Version", ""); err != nil {
		return nil, err
	}
	fm := f.node(m)
	f.mu.Lock()
	defer f.mu.Unlock()
	if fm.down {
		return nil, errors.New("connection refused")
	}
	v := &janusv1beta1.VersionResponse{SchematicId: fm.schematic, Version: fm.version, ActiveSlot: fm.slot, SettingsUsed: fm.settingsUsed}
	for _, e := range fm.extensions {
		v.Extensions = append(v.Extensions, &janusv1beta1.ExtensionInfo{Name: e})
	}
	return v, nil
}

func (f *clusterFake) BootTime(_ context.Context, m clusters.Member) (time.Time, error) {
	if err := f.call(m, "BootTime", ""); err != nil {
		return time.Time{}, err
	}
	fm := f.node(m)
	f.mu.Lock()
	defer f.mu.Unlock()
	if fm.down {
		return time.Time{}, errors.New("connection refused")
	}
	if fm.downFor > 0 {
		fm.downFor--
		return time.Time{}, errors.New("connection refused")
	}
	return fm.boot, nil
}

func (f *clusterFake) Announcing(_ context.Context, m clusters.Member) (string, error) {
	if err := f.call(m, "Announcing", ""); err != nil {
		return "", err
	}
	fm := f.node(m)
	f.mu.Lock()
	defer f.mu.Unlock()
	if fm.announceAfter > 0 {
		fm.announceAfter--
		return "no BGP session established exports its routes yet", nil
	}
	return "", nil
}

func (f *clusterFake) VRRPMasters(_ context.Context, m clusters.Member) ([]string, error) {
	if err := f.call(m, "VRRPMasters", ""); err != nil {
		return nil, err
	}
	fm := f.node(m)
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(fm.masters), nil
}

func (f *clusterFake) Healthy(_ context.Context, m clusters.Member) error {
	if err := f.call(m, "Healthy", ""); err != nil {
		return err
	}
	if !f.node(m).healthy {
		return errors.New("no answer on the stats socket")
	}
	return nil
}

func (f *clusterFake) Probe(_ context.Context, m clusters.Member, target string) error {
	if err := f.call(m, "Probe", target); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unreach[[2]string{m.Name, f.byAddr[target]}] || f.silent[target] {
		return &clusters.ProbeError{Msg: "connection timed out"}
	}
	return nil
}

func (f *clusterFake) CertificateRequest(_ context.Context, m clusters.Member) ([]byte, error) {
	if err := f.call(m, "CertificateRequest", ""); err != nil {
		return nil, err
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), nil
}

func (f *clusterFake) StateTransferRequest(_ context.Context, m clusters.Member) ([]byte, error) {
	if err := f.call(m, "StateTransferRequest", ""); err != nil {
		return nil, err
	}
	return []byte("csr of " + m.Name), nil
}

func (f *clusterFake) StateExportGrant(_ context.Context, m clusters.Member, csr []byte) ([]byte, []byte, error) {
	if err := f.call(m, "StateExportGrant", string(csr)); err != nil {
		return nil, nil, err
	}
	return []byte("grant of " + m.Name), []byte("ca of " + m.Name), nil
}

// StateImportFrom copies the node at addr's configuration and files onto
// m, as the pull and the restart into it would.
func (f *clusterFake) StateImportFrom(_ context.Context, m clusters.Member, addr string, ca, cert []byte) (*janusv1beta1.StateImportResponse, error) {
	if err := f.call(m, "StateImportFrom", addr+" "+string(cert)); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	from, ok := f.nodes[f.byAddr[addr]]
	if !ok {
		return nil, fmt.Errorf("nothing answers on %s", addr)
	}
	to := f.nodes[m.Name]
	to.cfg = slices.Clone(from.cfg)
	var names []string
	for k, v := range from.files {
		to.files[k] = slices.Clone(v)
		names = append(names, "haproxy/files/"+k)
	}
	return &janusv1beta1.StateImportResponse{Files: append(names, "haproxy/haproxy.cfg"), Rebooting: true}, nil
}

func (f *clusterFake) ClusterGet(_ context.Context, m clusters.Member) (*janusv1beta1.ClusterInfo, error) {
	if err := f.call(m, "ClusterGet", ""); err != nil {
		return nil, err
	}
	fm := f.node(m)
	f.mu.Lock()
	defer f.mu.Unlock()
	lockable := []string{"haproxy", "files", "vrrp", "bgp", "firewall", "acme", "security", "waf"}
	if fm.noSecurityLock {
		lockable = lockable[:6] // a release from before the security policy's lock
	}
	if fm.oldRelease {
		lockable = nil
	}
	if fm.info == nil {
		return &janusv1beta1.ClusterInfo{Drained: fm.drained, UndrainedUnix: fm.undrained, HandoffUnavailable: fm.noHandoff, HandoffSupported: !fm.oldRelease, Lockable: lockable}, nil
	}
	info := proto.Clone(fm.info).(*janusv1beta1.ClusterInfo)
	info.MemberCertNotAfterUnix = f.notAfter.Unix()
	info.Drained, info.UndrainedUnix, info.HandoffUnavailable, info.HandoffSupported, info.Lockable = fm.drained, fm.undrained, fm.noHandoff, !fm.oldRelease, lockable
	return info, nil
}

func (f *clusterFake) ClusterHandoff(_ context.Context, m clusters.Member, req *janusv1beta1.ClusterHandoffRequest) (*janusv1beta1.ClusterHandoffResponse, error) {
	owner := req.GetOwner()
	detail := owner
	switch {
	case req.GetStop() && owner == "":
		detail = "guards stop"
	case req.GetStop():
		detail += " stop"
	case req.GetRefuseSeconds() > 0:
		detail = strings.TrimSpace("refuse " + owner)
	case req.GetHoldSeconds() > 0:
		detail = "hold " + owner
	}
	if err := f.call(m, "ClusterHandoff", detail); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fm := f.nodes[m.Name]
	if fm.handoffs == nil {
		fm.handoffs = map[string]time.Time{}
	}
	if req.GetStop() {
		delete(fm.handoffs, owner)
		return &janusv1beta1.ClusterHandoffResponse{State: &janusv1beta1.ClusterHandoffState{Owner: owner}}, nil
	}
	if fm.noHandoff != "" {
		return nil, errors.New(fm.noHandoff)
	}
	if len(req.GetAddresses()) == 0 {
		return nil, errors.New("no address")
	}
	if owner == "" {
		return &janusv1beta1.ClusterHandoffResponse{}, nil
	}
	of := f.nodes[owner]
	fm.handoffs[owner] = time.Now().Add(time.Duration(req.GetSeconds()) * time.Second)
	n := of.flows
	if of.drained && of.flows > 0 {
		of.flows-- // a drained member's connections end, one a reading
	}
	return &janusv1beta1.ClusterHandoffResponse{State: &janusv1beta1.ClusterHandoffState{Owner: owner, Flows: uint32(n), UntilUnix: fm.handoffs[owner].Unix()}}, nil
}

func (f *clusterFake) ClusterSet(_ context.Context, m clusters.Member, req *janusv1beta1.ClusterSetRequest) (*janusv1beta1.ClusterInfo, error) {
	var names []string
	for _, m := range req.GetMembers() {
		names = append(names, m.GetName())
	}
	detail := strings.Join(names, ",")
	if req.GetMemberCert() != nil {
		detail += " +cert"
	}
	if err := f.call(m, "ClusterSet", detail); err != nil {
		return nil, err
	}
	fm := f.node(m)
	f.mu.Lock()
	defer f.mu.Unlock()
	drained := fm.info != nil && fm.info.GetDrained()
	fm.info = &janusv1beta1.ClusterInfo{Member: true, Id: req.GetId(), Name: req.GetName(), MemberName: req.GetMemberName(), Managed: slices.Clone(req.GetManaged()), Drained: drained}
	fm.set = proto.Clone(req).(*janusv1beta1.ClusterSetRequest)
	if fm.heldConfig && (req.GetAcmeOrderer() == "" || req.GetAcmeOrderer() == m.Name) {
		fm.heldConfig = false // it orders now, with what it was given
		fm.answeredWhenOrders = f.answersLocked(m.Name)
	}
	return fm.info, nil
}

func (f *clusterFake) ClusterLeave(_ context.Context, m clusters.Member) error {
	if err := f.call(m, "ClusterLeave", ""); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes[m.Name].info = nil
	return nil
}

func (f *clusterFake) ClusterStatus(_ context.Context, m clusters.Member) (*janusv1beta1.ClusterStatusResponse, error) {
	if err := f.call(m, "ClusterStatus", ""); err != nil {
		return nil, err
	}
	fm := f.node(m)
	f.mu.Lock()
	defer f.mu.Unlock()
	if fm.learnAfter > 0 {
		if fm.learnAfter--; fm.learnAfter == 0 {
			fm.learning = false
		}
	}
	return &janusv1beta1.ClusterStatusResponse{TablesLearnt: !fm.learning,
		Peers: []*janusv1beta1.ClusterPeer{{Name: "x", Up: !fm.alone, Tables: []*janusv1beta1.ClusterPeerTable{{Synced: true}}}}}, nil
}

func (f *clusterFake) ClusterDrain(_ context.Context, m clusters.Member, _ time.Duration) (string, error) {
	if err := f.call(m, "ClusterDrain", ""); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes[m.Name].drained = true
	return "out of service", nil
}

func (f *clusterFake) ClusterUndrain(_ context.Context, m clusters.Member) error {
	if err := f.call(m, "ClusterUndrain", ""); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes[m.Name].drained = false
	f.nodes[m.Name].undrained = time.Now().Unix()
	return nil
}

func (f *clusterFake) ClusterPull(_ context.Context, m clusters.Member, from string, items []janusv1beta1.ClusterItem) ([]string, error) {
	detail := from // "lb-1", "lb-1 runtime_certs" for some items only
	for _, it := range items {
		detail += " " + strings.ToLower(strings.TrimPrefix(it.String(), "CLUSTER_ITEM_"))
	}
	if err := f.call(m, "ClusterPull", detail); err != nil {
		return nil, err
	}
	// The ACME configuration, secrets and all: the source's - but a
	// certificate the member's haproxy.cfg uses stays (the node's
	// InstallPulledConfig).
	if slices.Contains(items, janusv1beta1.ClusterItem_CLUSTER_ITEM_ACME_CONFIG) || len(items) == 0 {
		f.mu.Lock()
		if src, to := f.nodes[from], f.nodes[m.Name]; src != nil && to != nil && src.acme != nil && to.acme != nil && src.acmeCfg != nil {
			next := proto.Clone(src.acmeCfg).(*janusv1beta1.ACMEConfig)
			for _, c := range to.acmeCfg.GetCertificates() {
				gone := !slices.ContainsFunc(next.Certificates, func(n *janusv1beta1.ACMECertificate) bool { return n.Name == c.Name })
				if gone && strings.Contains(string(to.cfg), "acme/"+c.Name+".pem") {
					next.Certificates = append(next.Certificates, proto.Clone(c).(*janusv1beta1.ACMECertificate))
				}
			}
			to.acmeCfg = next
		}
		f.mu.Unlock()
	}
	// The ACME certificates: the source's, as the pull would install them.
	if slices.Contains(items, janusv1beta1.ClusterItem_CLUSTER_ITEM_ACME_CERTS) || len(items) == 0 {
		f.mu.Lock()
		if src, to := f.nodes[from], f.nodes[m.Name]; src != nil && to != nil && src.acme != nil && to.acme != nil {
			to.acme.Certificates = nil
			for _, c := range src.acme.Certificates {
				to.acme.Certificates = append(to.acme.Certificates, proto.Clone(c).(*janusv1beta1.ACMECertificateStatus))
			}
		}
		f.mu.Unlock()
	}
	return []string{"pulled"}, nil
}

func (f *clusterFake) ACMEStatus(_ context.Context, m clusters.Member) (*janusv1beta1.ACMEStatusResponse, error) {
	if err := f.call(m, "ACMEStatus", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if a := f.nodes[m.Name].acme; a != nil {
		out := proto.Clone(a).(*janusv1beta1.ACMEStatusResponse)
		if cfg := f.nodes[m.Name].acmeCfg; cfg != nil {
			out.Configured, out.PathMode = true, cfg.GetPath().GetMode()
			if out.PathMode == janusv1beta1.ACMEPathMode_ACME_PATH_MODE_UNSPECIFIED {
				out.PathMode = janusv1beta1.ACMEPathMode_ACME_PATH_MODE_DIRECT
			}
		}
		if s := f.nodes[m.Name].set; s != nil && s.GetAcmeOrderer() != "" && s.GetAcmeOrderer() != m.Name {
			out.OrderedBy = s.GetAcmeOrderer()
		}
		out.AccountThumbprint = f.answerLocked(m.Name)
		return out, nil
	}
	return &janusv1beta1.ACMEStatusResponse{State: janusv1beta1.ModuleState_MODULE_STATE_NOT_ENABLED}, nil
}

func (f *clusterFake) ACMEConfig(_ context.Context, m clusters.Member) (*janusv1beta1.ACMEConfig, error) {
	if err := f.call(m, "ACMEConfig", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fm := f.nodes[m.Name]
	if fm.acme == nil {
		return nil, errors.New("the letsencrypt extension isn't in this image")
	}
	if fm.acmeCfg == nil {
		return &janusv1beta1.ACMEConfig{}, nil
	}
	return acme.Redacted(fm.acmeCfg), nil
}

// ACMEApply is the node's: an empty secret keeps the saved one; a
// certificate haproxy.cfg uses (acme/<name>.pem in it) can't go.
func (f *clusterFake) ACMEApply(_ context.Context, m clusters.Member, cfg *janusv1beta1.ACMEConfig, accountKey string, validateOnly bool) error {
	detail := strings.ToLower(strings.TrimPrefix(cfg.GetPath().GetMode().String(), "ACME_PATH_MODE_"))
	if accountKey != "" {
		detail += " +key"
	}
	for _, c := range cfg.GetCertificates() {
		detail += " " + c.GetName()
	}
	if validateOnly {
		detail += " check"
	}
	if err := f.call(m, "ACMEApply", detail); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fm := f.nodes[m.Name]
	if fm.acme == nil {
		return errors.New("the letsencrypt extension isn't in this image")
	}
	next := proto.Clone(cfg).(*janusv1beta1.ACMEConfig)
	if old := fm.acmeCfg; old != nil {
		if p := next.GetPath(); p != nil && p.ProxyPassword == "" && old.GetPath().GetProxyUrl() == p.ProxyUrl {
			p.ProxyPassword = old.GetPath().GetProxyPassword()
		}
		for _, p := range next.DnsProviders {
			for k, v := range p.Settings {
				if v != "" {
					continue
				}
				for _, op := range old.DnsProviders {
					if op.Name == p.Name && op.Type == p.Type {
						p.Settings[k] = op.Settings[k]
					}
				}
			}
		}
		for _, c := range old.Certificates {
			gone := !slices.ContainsFunc(next.Certificates, func(n *janusv1beta1.ACMECertificate) bool { return n.Name == c.Name })
			if gone && strings.Contains(string(fm.cfg), "acme/"+c.Name+".pem") {
				return fmt.Errorf("letsencrypt.json: haproxy.cfg doesn't load without the certificates removed here - take them out of it first: %s", c.Name)
			}
		}
	}
	for _, p := range next.DnsProviders {
		for k, v := range p.Settings {
			if v == "" {
				return fmt.Errorf("letsencrypt.json: dns_providers %s: %s is empty", p.Name, k)
			}
		}
	}
	if !validateOnly {
		if s := fm.set; s != nil && s.GetAcmeOrderer() != "" && s.GetAcmeOrderer() != m.Name {
			fm.heldConfig = true // it follows: it orders nothing yet
		} else {
			fm.answeredWhenOrders = f.answersLocked(m.Name)
		}
		fm.acmeCfg = next
		fm.acme.Configured = true
		fm.acme.PathMode = next.GetPath().GetMode()
		if accountKey != "" {
			fm.acmeKey = accountKey
			fm.acme.AccountThumbprint = "thumb-of-" + strings.TrimSpace(accountKey)
			if t, err := acme.AccountThumbprint([]byte(accountKey)); err == nil {
				fm.acme.AccountThumbprint = t
			}
		}
	}
	return nil
}

// answersLocked is what every node with the extension but name answers
// HTTP-01 with. Called with mu held.
func (f *clusterFake) answersLocked(name string) map[string]string {
	out := map[string]string{}
	for n, fm := range f.nodes {
		if n != name && fm.acme != nil {
			out[n] = f.answerLocked(n)
		}
	}
	return out
}

// answerLocked is the thumbprint node name answers HTTP-01 with, as the
// node's acme.Manager decides: the orderer's when it follows one and
// knows it, the Controller's when it orders for it, its own otherwise.
// Called with mu held.
func (f *clusterFake) answerLocked(name string) string {
	fm := f.nodes[name]
	if s := fm.set; s != nil && s.GetAcmeOrderer() != "" && s.GetAcmeOrderer() != name && s.GetAcmeThumbprint() != "" {
		return s.GetAcmeThumbprint()
	}
	if p := fm.acmeCfg.GetPath(); p.GetMode() == janusv1beta1.ACMEPathMode_ACME_PATH_MODE_CONTROLLER_ORDERED {
		return p.GetAccountThumbprint()
	}
	return fm.acme.GetAccountThumbprint()
}

func (f *clusterFake) ACMECheckPath(_ context.Context, m clusters.Member, path *janusv1beta1.ACMEPath) (*janusv1beta1.ACMECheckPathResponse, error) {
	if err := f.call(m, "ACMECheckPath", strings.ToLower(strings.TrimPrefix(path.GetMode().String(), "ACME_PATH_MODE_"))); err != nil {
		return nil, err
	}
	if path.GetProxyUrl() == "http://unreachable:3128" {
		return &janusv1beta1.ACMECheckPathResponse{Via: "through the proxy " + path.GetProxyUrl(), Error: "connection refused"}, nil
	}
	return &janusv1beta1.ACMECheckPathResponse{Ok: true, Directory: "https://ca.test/dir", Via: "directly", Milliseconds: 12}, nil
}

func (f *clusterFake) ACMERenew(_ context.Context, m clusters.Member, names []string) ([]string, error) {
	if err := f.call(m, "ACMERenew", strings.Join(names, ",")); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes[m.Name].renewed = append(f.nodes[m.Name].renewed, names...)
	if len(names) == 0 {
		names = []string{"site", "wild"}
	}
	return names, nil
}

func (f *clusterFake) RotateTickets(_ context.Context, m clusters.Member, renew bool) error {
	if renew {
		return f.call(m, "RotateTickets", "renew")
	}
	return f.call(m, "RotateTickets", "")
}

func (f *clusterFake) HAProxyConfig(_ context.Context, m clusters.Member) ([]byte, error) {
	if err := f.call(m, "HAProxyConfig", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nodes[m.Name].cfg, nil
}

func (f *clusterFake) HAProxyValidate(_ context.Context, m clusters.Member, cfg []byte) ([]string, error) {
	return f.warnings, f.call(m, "HAProxyValidate", "")
}

func (f *clusterFake) HAProxyApply(_ context.Context, m clusters.Member, cfg []byte) error {
	if err := f.call(m, "HAProxyApply", ""); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes[m.Name].cfg = cfg
	return nil
}

func (f *clusterFake) Files(_ context.Context, m clusters.Member) ([]*janusv1beta1.HAProxyFile, error) {
	if err := f.call(m, "Files", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fm := f.nodes[m.Name]
	var out []*janusv1beta1.HAProxyFile
	for name, b := range fm.files {
		out = append(out, &janusv1beta1.HAProxyFile{Name: name, Sha256: clusters.Sum(b), Secret: fm.secret[name]})
	}
	return out, nil
}

func (f *clusterFake) FileGet(_ context.Context, m clusters.Member, name string) ([]byte, error) {
	if err := f.call(m, "FileGet", name); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nodes[m.Name].files[name], nil
}

func (f *clusterFake) FilePut(_ context.Context, m clusters.Member, name string, data []byte) error {
	if err := f.call(m, "FilePut", name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes[m.Name].files[name] = data
	return nil
}

func (f *clusterFake) FileDelete(_ context.Context, m clusters.Member, name string) error {
	if err := f.call(m, "FileDelete", name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.nodes[m.Name].files, name)
	return nil
}

func (f *clusterFake) CertificateUpload(_ context.Context, m clusters.Member, req *janusv1beta1.CertificateUploadRequest) error {
	return f.call(m, "CertificateUpload", req.GetName())
}

func (f *clusterFake) ModuleConfig(_ context.Context, m clusters.Member, domain string) ([]byte, error) {
	if err := f.call(m, "ModuleConfig", domain); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	cfg := f.nodes[m.Name].modules[domain]
	if domain == "security" && cfg != nil {
		// As a node gives its policy back: its credentials masked.
		p, errs := security.Parse(cfg)
		if len(errs) > 0 {
			return nil, errors.New(strings.Join(errs, "; "))
		}
		return p.Redacted().Canonical(), nil
	}
	return cfg, nil
}

func (f *clusterFake) ModuleApply(_ context.Context, m clusters.Member, domain string, cfg []byte, validateOnly bool) error {
	detail := domain
	if validateOnly {
		detail += " check"
	} else if len(cfg) == 0 {
		detail += " stop"
	}
	if err := f.call(m, "ModuleApply", detail); err != nil {
		return err
	}
	if !validateOnly {
		f.mu.Lock()
		f.nodes[m.Name].modules[domain] = cfg
		f.mu.Unlock()
	}
	return nil
}

// callsOf are the calls made to node, method by method, from mark on.
func (f *clusterFake) callsOf(node string, mark int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls[mark:] {
		if rest, ok := strings.CutPrefix(c, node+" "); ok {
			out = append(out, rest)
		}
	}
	return out
}

// callsSince are every node's calls since mark, "node method[ detail]".
func (f *clusterFake) callsSince(mark int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls[mark:])
}

func (f *clusterFake) mark() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// clusterApp is an app with nodes lb-1..n, trusting the fleet, and the
// cluster engine on a fake.
func clusterApp(t *testing.T, names ...string) (*app, *clusterFake, map[string]*store.Node) {
	t.Helper()
	a, _ := newTestApp(t)
	st, err := clusters.Open(a.dataDir, testSealer{})
	if err != nil {
		t.Fatal(err)
	}
	a.clusters = newClusterEngine(a, st)
	f := &clusterFake{nodes: map[string]*fakeMember{}, fail: map[string]error{}, unreach: map[[2]string]bool{}, byAddr: map[string]string{}, notAfter: time.Now().Add(clusters.MemberValidity)}
	nodesByName := map[string]*store.Node{}
	for i, name := range names {
		n := &store.Node{Name: name, Address: fmt.Sprintf("10.0.0.%d:9505", i+1)}
		if err := a.store.Add(n); err != nil {
			t.Fatal(err)
		}
		if err := a.store.SetFleet(n.ID); err != nil {
			t.Fatal(err)
		}
		n, _ = a.store.Get(n.ID)
		nodesByName[name] = n
		f.nodes[name] = &fakeMember{schematic: "s1", healthy: true, cfg: []byte("global # " + name + "\n"), files: map[string][]byte{}, secret: map[string]bool{}, modules: map[string][]byte{}}
		f.byAddr[fmt.Sprintf("10.0.0.%d:9505", i+1)] = name
	}
	a.clusters.Nodes = f
	t.Cleanup(a.clusters.wait)
	return a, f, nodesByName
}

type testSealer struct{}

func (testSealer) Seal(p []byte, purpose string) ([]byte, error) {
	return append([]byte(purpose+"|"), p...), nil
}
func (testSealer) Open(s []byte, purpose string) ([]byte, error) {
	rest, ok := strings.CutPrefix(string(s), purpose+"|")
	if !ok {
		return nil, errors.New("another purpose")
	}
	return []byte(rest), nil
}

// newCluster records a cluster of the named nodes, lb-1 the source.
func newCluster(t *testing.T, a *app, nodes map[string]*store.Node, names ...string) *clusters.Cluster {
	t.Helper()
	c, err := a.clusters.Store.Create("edge", 0, []string{"haproxy", "files"})
	if err != nil {
		t.Fatal(err)
	}
	var members []clusters.Member
	for i, name := range names {
		members = append(members, clusters.Member{NodeID: nodes[name].ID, Name: name, Address: fmt.Sprintf("10.0.0.%d", i+1)})
	}
	c, err = a.clusters.Store.Update(c.ID, func(c *clusters.Cluster) error {
		c.Members, c.SecretsFrom = members, names[0]
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// inOrder: calls has want, in this order (other calls between them).
func inOrder(calls []string, want ...string) bool {
	i := 0
	for _, c := range calls {
		if i < len(want) && c == want[i] {
			i++
		}
	}
	return i == len(want)
}

func TestClusterCreate(t *testing.T) {
	a, f, nodes := clusterApp(t, "lb-1", "lb-2", "lb-3")
	f.nodes["lb-1"].files["maps/hosts.map"] = []byte("example.test be\n")
	f.nodes["lb-1"].files["certs/www.pem"] = []byte("key")
	f.nodes["lb-1"].secret["certs/www.pem"] = true
	c := newCluster(t, a, nodes, "lb-1", "lb-2", "lb-3")
	ctx := context.Background()
	if err := a.clusters.Create(ctx, c.ID, "lb-1", "admin"); err != nil {
		t.Fatal(err)
	}
	c, _ = a.clusters.Store.Get(c.ID)
	if c.Desired != 1 {
		t.Fatalf("desired %d", c.Desired)
	}
	v, _ := a.clusters.Store.Version(c.ID, 1)
	if string(v.Content["haproxy.cfg"]) != "global # lb-1\n" || string(v.Content["files/maps/hosts.map"]) != "example.test be\n" {
		t.Errorf("version 1 isn't lb-1's: %v", v.Files)
	}
	if _, ok := v.Content["files/certs/www.pem"]; ok {
		t.Error("a file holding a key reached the Controller")
	}
	if !strings.Contains(v.Note, "1 file(s) holding a key stay there") {
		t.Errorf("note: %q", v.Note)
	}
	for _, name := range []string{"lb-1", "lb-2", "lb-3"} {
		calls := f.callsOf(name, 0)
		if !slices.Contains(calls, "CertificateRequest") || !slices.Contains(calls, "ClusterSet lb-1,lb-2,lb-3 +cert") {
			t.Errorf("%s didn't join: %v", name, calls)
		}
		if string(f.nodes[name].cfg) != "global # lb-1\n" || string(f.nodes[name].files["maps/hosts.map"]) != "example.test be\n" {
			t.Errorf("%s doesn't run version 1", name)
		}
		pulled := slices.Contains(calls, "ClusterPull lb-1")
		if pulled != (name != "lb-1") {
			t.Errorf("%s pulled: %v", name, pulled)
		}
		if pulled && !inOrder(calls, "ClusterPull lb-1", "HAProxyApply", "ClusterPull lb-1 runtime_certs") {
			t.Errorf("%s: the secrets, the version, the certificates again - got %v", name, calls)
		}
		if st := a.clusters.Store.State(c.ID).Members[name]; st.Applied != 1 || st.Hashes["haproxy"] == "" {
			t.Errorf("%s's state: %+v", name, st)
		}
	}
	// Checked before anything: each member reached the others' API.
	if !slices.Contains(f.callsOf("lb-2", 0), "Probe 10.0.0.3:9505") {
		t.Errorf("lb-2 didn't probe lb-3: %v", f.callsOf("lb-2", 0))
	}
	if len(a.clusters.Store.Entries(c.ID, 100)) < 7 {
		t.Error("the journal says little")
	}
}

func TestClusterCreateRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(f *clusterFake, a *app, nodes map[string]*store.Node)
		want  string
	}{
		{"another image", func(f *clusterFake, _ *app, _ map[string]*store.Node) { f.nodes["lb-2"].schematic = "s2" }, "another image"},
		{"HAProxy down", func(f *clusterFake, _ *app, _ map[string]*store.Node) { f.nodes["lb-2"].healthy = false }, "HAProxy doesn't answer"},
		{"a member another cluster has", func(f *clusterFake, _ *app, _ map[string]*store.Node) {
			f.nodes["lb-2"].info = &janusv1beta1.ClusterInfo{Member: true, Id: "other", Name: "core"}
		}, "member of cluster core"},
		{"no way between them", func(f *clusterFake, _ *app, _ map[string]*store.Node) { f.unreach[[2]string{"lb-2", "lb-1"}] = true }, "doesn't reach lb-1's API"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, f, nodes := clusterApp(t, "lb-1", "lb-2")
			tc.setup(f, a, nodes)
			c := newCluster(t, a, nodes, "lb-1", "lb-2")
			err := a.clusters.Create(context.Background(), c.ID, "lb-1", "admin")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if slices.ContainsFunc(f.calls, func(c string) bool { return strings.Contains(c, "ClusterSet") }) {
				t.Error("a member joined although the checks refused")
			}
		})
	}
}

const keepalivedTmpl = "vrrp_instance v { priority {{ .Member.Vars.priority }} }\n"

func TestClusterApply(t *testing.T) {
	a, f, nodes := clusterApp(t, "lb-1", "lb-2", "lb-3")
	f.nodes["lb-1"].files["maps/old.map"] = []byte("old\n")
	c := newCluster(t, a, nodes, "lb-1", "lb-2", "lb-3")
	ctx := context.Background()
	if err := a.clusters.Create(ctx, c.ID, "lb-1", "admin"); err != nil {
		t.Fatal(err)
	}
	// Version 2: a new haproxy.cfg, a new map, the old one gone, VRRP.
	c, _ = a.clusters.Store.Update(c.ID, func(c *clusters.Cluster) error {
		for i := range c.Members {
			c.Members[i].Vars = map[string]string{"priority": fmt.Sprint(200 - 50*i)}
		}
		c.Managed = []string{"haproxy", "files", "vrrp"}
		return nil
	})
	v2, err := a.clusters.Store.NewVersion(c.ID, "admin", "", map[string][]byte{
		"haproxy.cfg": []byte("global # v2\n"), "files/maps/new.map": []byte("new\n"), "keepalived.conf": []byte(keepalivedTmpl),
	})
	if err != nil {
		t.Fatal(err)
	}
	mark := f.mark()
	if err := a.clusters.Apply(ctx, c.ID, v2.Version, nil, "admin"); err != nil {
		t.Fatal(err)
	}
	// Checked on the first member before any is touched; then, on each:
	// the locks back, the files, HAProxy, the old file gone, VRRP - and
	// its stick tables learnt back before the next member.
	want := []string{"HAProxyValidate", "ModuleApply vrrp check", "ClusterSet lb-1,lb-2,lb-3", "Files", "FilePut maps/new.map", "HAProxyApply", "Healthy", "FileDelete maps/old.map", "ModuleConfig vrrp", "ModuleApply vrrp", "ClusterStatus"}
	if got := f.callsOf("lb-1", mark); !slices.Equal(got, want) {
		t.Errorf("lb-1:\n got  %v\n want %v", got, want)
	}
	for i, name := range []string{"lb-1", "lb-2", "lb-3"} {
		if got := string(f.nodes[name].modules["vrrp"]); got != fmt.Sprintf("vrrp_instance v { priority %d }\n", 200-50*i) {
			t.Errorf("%s's keepalived.conf: %q", name, got)
		}
	}
	if c, _ = a.clusters.Store.Get(c.ID); c.Desired != 2 {
		t.Errorf("desired %d", c.Desired)
	}
	// Version 3 fails on lb-2: lb-1 runs it, lb-2 and lb-3 version 2.
	v3, _ := a.clusters.Store.NewVersion(c.ID, "admin", "", map[string][]byte{
		"haproxy.cfg": []byte("global # v3\n"), "files/maps/new.map": []byte("new\n"), "keepalived.conf": []byte(keepalivedTmpl),
	})
	f.fail["lb-2 HAProxyApply"] = errors.New("haproxy.cfg rejected: unknown keyword")
	err = a.clusters.Apply(ctx, c.ID, v3.Version, nil, "admin")
	if err == nil || !strings.Contains(err.Error(), "partially applied - lb-2") || !strings.Contains(err.Error(), "on lb-1") {
		t.Fatalf("got %v", err)
	}
	st := a.clusters.Store.State(c.ID)
	if st.Members["lb-1"].Applied != 3 || st.Members["lb-2"].Applied != 2 || st.Members["lb-3"].Applied != 2 || st.Members["lb-2"].Error == "" {
		t.Errorf("state after a failure: %+v", st.Members)
	}
	if string(f.nodes["lb-3"].cfg) != "global # v2\n" {
		t.Error("lb-3 was touched after lb-2 failed")
	}
	if strings.Contains(err.Error(), "doesn't answer") {
		t.Errorf("lb-2 still serves: %v", err)
	}
	// Refused, and lb-2 doesn't serve any more (#971): said.
	f.nodes["lb-2"].healthy = false
	err = a.clusters.Apply(ctx, c.ID, v3.Version, nil, "admin")
	if err == nil || !strings.Contains(err.Error(), "unknown keyword") || !strings.Contains(err.Error(), "lb-2's HAProxy doesn't answer now") {
		t.Errorf("a member out of service: %v", err)
	}
	if e := a.clusters.Store.State(c.ID).Members["lb-2"].Error; !strings.Contains(e, "doesn't answer now") {
		t.Errorf("lb-2's error: %q", e)
	}
	// Back to version 2, which lb-2 has already: applied again all the
	// same, and no success while its HAProxy doesn't answer.
	delete(f.fail, "lb-2 HAProxyApply")
	mark = f.mark()
	if err := a.clusters.Apply(ctx, c.ID, v2.Version, nil, "admin"); err == nil || !strings.Contains(err.Error(), "HAProxy doesn't answer") {
		t.Errorf("version 2 over an HAProxy that doesn't answer: %v", err)
	}
	if !slices.Contains(f.callsOf("lb-2", mark), "HAProxyApply") {
		t.Errorf("lb-2's haproxy.cfg wasn't applied again: %v", f.callsOf("lb-2", mark))
	}
	f.nodes["lb-2"].healthy = true
	f.warnings = []string{"bind on 55536-55899"}
	if err := a.clusters.Apply(ctx, c.ID, v2.Version, nil, "admin"); err != nil {
		t.Errorf("version 2 once lb-2's HAProxy answers: %v", err)
	}
	f.warnings = nil
	if e := a.clusters.Store.State(c.ID).Members["lb-2"].Error; e != "" {
		t.Errorf("lb-2's error stayed: %q", e)
	}
	if !slices.ContainsFunc(a.clusters.Store.Entries(c.ID, 100), func(e clusters.Entry) bool {
		return e.Action == "warning" && strings.Contains(e.Message, "55536-55899")
	}) {
		t.Error("the check's warning isn't in the journal")
	}
	if c, _ = a.clusters.Store.Get(c.ID); c.Desired != 2 {
		t.Errorf("a failed apply moved the desired version: %d", c.Desired)
	}
	// A version without the template a managed module needs: refused whole.
	v4, _ := a.clusters.Store.NewVersion(c.ID, "admin", "", map[string][]byte{"haproxy.cfg": []byte("global\n")})
	mark = f.mark()
	if err := a.clusters.Apply(ctx, c.ID, v4.Version, nil, "admin"); err == nil || !strings.Contains(err.Error(), "configures no vrrp") {
		t.Errorf("got %v", err)
	}
	if f.mark() != mark {
		t.Error("a refused version touched a member")
	}
}

func TestClusterReconcile(t *testing.T) {
	a, f, nodes := clusterApp(t, "lb-1", "lb-2")
	c := newCluster(t, a, nodes, "lb-1", "lb-2")
	ctx := context.Background()
	if err := a.clusters.Create(ctx, c.ID, "lb-1", "admin"); err != nil {
		t.Fatal(err)
	}
	c, _ = a.clusters.Store.Get(c.ID)
	// Someone changed lb-2's haproxy.cfg after releasing its lock.
	f.nodes["lb-2"].cfg = []byte("global # by hand\n")
	f.nodes["lb-2"].info.Managed = []string{"files"}
	if again := a.clusters.reconcile(ctx, c); again {
		t.Errorf("an error: %+v", a.clusters.Store.State(c.ID))
	}
	st := a.clusters.Store.State(c.ID).Members["lb-2"]
	if !slices.Equal(st.Drift, []string{"haproxy"}) || !slices.Equal(st.Released, []string{"haproxy"}) || st.PeersUp != 1 || !st.TablesSynced {
		t.Errorf("lb-2: %+v", st)
	}
	if string(f.nodes["lb-2"].cfg) != "global # by hand\n" {
		t.Error("the loop overwrote a drift")
	}
	if st1 := a.clusters.Store.State(c.ID).Members["lb-1"]; len(st1.Drift) > 0 {
		t.Errorf("lb-1 drifted: %+v", st1)
	}
	view := a.clusterView(c, nil)
	if !slices.ContainsFunc(view.Problems, func(p string) bool { return strings.Contains(p, "lb-2 has drifted: haproxy") }) {
		t.Errorf("problems: %v", view.Problems)
	}
	// The next apply takes it back, and the lock with it.
	if err := a.clusters.Apply(ctx, c.ID, 1, nil, "admin"); err != nil {
		t.Fatal(err)
	}
	if string(f.nodes["lb-2"].cfg) != "global # lb-1\n" || !slices.Contains(f.nodes["lb-2"].info.Managed, "haproxy") {
		t.Error("the apply didn't take lb-2 back")
	}
	a.clusters.reconcile(ctx, c)
	if st := a.clusters.Store.State(c.ID).Members["lb-2"]; len(st.Drift) > 0 || len(st.Released) > 0 {
		t.Errorf("after the apply: %+v", st)
	}
	// A member certificate past two thirds: renewed.
	f.notAfter = time.Now().Add(clusters.MemberValidity / 4)
	mark := f.mark()
	a.clusters.reconcile(ctx, c)
	if !slices.Contains(f.callsOf("lb-1", mark), "ClusterSet lb-1,lb-2 +cert") {
		t.Errorf("not renewed: %v", f.callsOf("lb-1", mark))
	}
	// The ticket ring: rotated on lb-1, pulled by lb-2, once a day.
	if !slices.Contains(f.callsOf("lb-1", 0), "RotateTickets") || !slices.Contains(f.callsOf("lb-2", 0), "ClusterPull lb-1 tls_ticket_keys") {
		t.Error("the ticket ring wasn't rotated")
	}
}

func TestClusterMembers(t *testing.T) {
	a, f, nodes := clusterApp(t, "lb-1", "lb-2", "lb-3")
	c := newCluster(t, a, nodes, "lb-1", "lb-2")
	ctx := context.Background()
	if err := a.clusters.Create(ctx, c.ID, "lb-1", "admin"); err != nil {
		t.Fatal(err)
	}
	// lb-3 joins: checked, signed, the others told, the secrets - the
	// version may name a file holding a key -, the version, the
	// certificates again.
	mark := f.mark()
	if err := a.clusters.AddMember(ctx, c.ID, clusters.Member{NodeID: nodes["lb-3"].ID, Name: "lb-3", Address: "10.0.0.3"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := f.callsOf("lb-1", mark); !slices.Contains(got, "ClusterSet lb-1,lb-2,lb-3") {
		t.Errorf("lb-1 wasn't told of lb-3: %v", got)
	}
	got3 := f.callsOf("lb-3", mark)
	if !inOrder(got3, "CertificateRequest", "ClusterSet lb-1,lb-2,lb-3 +cert", "ClusterPull lb-1", "HAProxyApply", "ClusterPull lb-1 runtime_certs") {
		t.Errorf("lb-3: %v", got3)
	}
	// lb-1 leaves: drained, out, the secrets from another, the others told.
	mark = f.mark()
	if err := a.clusters.RemoveMember(ctx, c.ID, "lb-1", false, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := f.callsOf("lb-1", mark); !slices.Equal(got, []string{"ClusterDrain", "ClusterLeave"}) {
		t.Errorf("lb-1: %v", got)
	}
	c, _ = a.clusters.Store.Get(c.ID)
	if c.Member("lb-1") != nil || c.SecretsFrom != "lb-2" {
		t.Errorf("after lb-1 left: %+v", c)
	}
	if !slices.Contains(f.callsOf("lb-3", mark), "ClusterSet lb-2,lb-3") {
		t.Errorf("lb-3 wasn't told: %v", f.callsOf("lb-3", mark))
	}
	// A member that doesn't drain stays, unless forced.
	f.fail["lb-2 ClusterDrain"] = errors.New("still MASTER of front")
	if err := a.clusters.RemoveMember(ctx, c.ID, "lb-2", false, "admin"); err == nil || !strings.Contains(err.Error(), "force") {
		t.Errorf("got %v", err)
	}
	if err := a.clusters.RemoveMember(ctx, c.ID, "lb-2", true, "admin"); err != nil {
		t.Errorf("forced: %v", err)
	}
	// The last member: the cluster goes instead.
	if err := a.clusters.RemoveMember(ctx, c.ID, "lb-3", false, "admin"); err == nil {
		t.Error("the last member removed")
	}
	if err := a.clusters.Remove(ctx, c.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.clusters.Store.Get(c.ID); ok || f.nodes["lb-3"].info != nil {
		t.Error("the cluster stayed")
	}
}

// A member that leaves knew the TLS ticket key ring: the members that
// stay get a new one - every key replaced on the member the secrets come
// from, pulled by the others. A renewal that fails is retried by the
// next check, and said meanwhile.
func TestClusterTicketsRenewedWhenAMemberLeaves(t *testing.T) {
	a, f, nodes := clusterApp(t, "lb-1", "lb-2", "lb-3")
	c := newCluster(t, a, nodes, "lb-1", "lb-2", "lb-3")
	ctx := context.Background()
	if err := a.clusters.Create(ctx, c.ID, "lb-1", "admin"); err != nil {
		t.Fatal(err)
	}
	mark := f.mark()
	if err := a.clusters.RemoveMember(ctx, c.ID, "lb-3", false, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := f.callsOf("lb-1", mark); !inOrder(got, "ClusterSet lb-1,lb-2", "RotateTickets renew") {
		t.Errorf("lb-1: %v", got)
	}
	if got := f.callsOf("lb-2", mark); !slices.ContainsFunc(got, func(c string) bool {
		return strings.HasPrefix(c, "ClusterPull lb-1") && strings.Contains(c, "tls_ticket_keys")
	}) {
		t.Errorf("lb-2 didn't pull the ring: %v", got)
	}
	if st := a.clusters.Store.State(c.ID); len(st.TicketsRenew) > 0 || st.TicketsRotated.IsZero() {
		t.Errorf("state after the renewal: %+v", st)
	}

	// lb-1 can't renew it: lb-2 is out all the same, the renewal waits for
	// the next check and the page says so.
	f.fail["lb-1 RotateTickets"] = errors.New("unavailable")
	err := a.clusters.RemoveMember(ctx, c.ID, "lb-2", false, "admin")
	if err == nil || !strings.Contains(err.Error(), "the next check tries again") {
		t.Fatalf("got %v", err)
	}
	c, _ = a.clusters.Store.Get(c.ID)
	if c.Member("lb-2") != nil || !slices.Equal(a.clusters.Store.State(c.ID).TicketsRenew, []string{"lb-2"}) {
		t.Fatalf("after a failed renewal: members %v, state %+v", c.Members, a.clusters.Store.State(c.ID))
	}
	if v := a.clusterView(c, nil); !slices.ContainsFunc(v.Problems, func(p string) bool { return strings.Contains(p, "still the one lb-2 knew") }) {
		t.Errorf("problems: %v", v.Problems)
	}
	delete(f.fail, "lb-1 RotateTickets")
	mark = f.mark()
	a.clusters.reconcile(ctx, c)
	if got := f.callsOf("lb-1", mark); !slices.Contains(got, "RotateTickets renew") {
		t.Errorf("the check didn't renew the ring: %v", got)
	}
	if st := a.clusters.Store.State(c.ID); len(st.TicketsRenew) > 0 {
		t.Errorf("still to renew: %+v", st)
	}
}

// A rolling apply waits, on each member, until its HAProxy has learnt the
// stick tables back from its peers before reloading the next: reloads
// inside HAProxy's resync window would leave no one to teach the others.
func TestClusterApplyWaitsForTheTables(t *testing.T) {
	a, f, nodes := clusterApp(t, "lb-1", "lb-2", "lb-3")
	c := newCluster(t, a, nodes, "lb-1", "lb-2", "lb-3")
	ctx := context.Background()
	if err := a.clusters.Create(ctx, c.ID, "lb-1", "admin"); err != nil {
		t.Fatal(err)
	}
	a.clusters.LearnTimeout = 1500 * time.Millisecond
	files := map[string][]byte{"haproxy.cfg": []byte("global # v2\n")}
	v, err := a.clusters.Store.NewVersion(c.ID, "admin", "v2", files)
	if err != nil {
		t.Fatal(err)
	}
	mark := f.mark()
	if err := a.clusters.Apply(ctx, c.ID, v.Version, nil, "admin"); err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, call := range f.callsSince(mark) {
		if strings.HasSuffix(call, " HAProxyApply") || strings.HasSuffix(call, " ClusterStatus") {
			order = append(order, call)
		}
	}
	if !inOrder(order, "lb-1 HAProxyApply", "lb-1 ClusterStatus", "lb-2 HAProxyApply", "lb-2 ClusterStatus", "lb-3 HAProxyApply", "lb-3 ClusterStatus") {
		t.Errorf("each member's tables before the next one's reload: %v", order)
	}

	// lb-2 doesn't learn while a peer is up: the apply stops there.
	f.nodes["lb-2"].learning = true
	v3, _ := a.clusters.Store.NewVersion(c.ID, "admin", "v3", map[string][]byte{"haproxy.cfg": []byte("global # v3\n")})
	mark = f.mark()
	err = a.clusters.Apply(ctx, c.ID, v3.Version, nil, "admin")
	if err == nil || !strings.Contains(err.Error(), "not learnt") || !strings.Contains(err.Error(), "partially applied - lb-2") {
		t.Errorf("lb-2 not learning: %v", err)
	}
	if slices.Contains(f.callsOf("lb-3", mark), "HAProxyApply") {
		t.Error("lb-3 reloaded while lb-2 hadn't its tables")
	}
	// With no peer up there's no one to learn from: on with the next.
	f.nodes["lb-2"].alone = true
	if err := a.clusters.Apply(ctx, c.ID, v3.Version, nil, "admin"); err != nil {
		t.Errorf("lb-2 alone: %v", err)
	}
	found := false
	for _, e := range a.clusters.Store.Entries(c.ID, 50) {
		if strings.Contains(e.Message, "lb-2 has no peer up") {
			found = true
		}
	}
	if !found {
		t.Error("the journal doesn't say lb-2 had no peer to learn from")
	}
}

// A member replaced (docs/cluster.md "Recycling members"): the newcomer
// joins drained and learns before it comes into service, the old member
// is drained then, and leaves last - the traffic moving once. A failure
// takes the newcomer out again; one draining the old member puts it back
// in service first.
func TestClusterReplace(t *testing.T) {
	a, f, nodes := clusterApp(t, "lb-1", "lb-2", "lb-3", "lb-4")
	c := newCluster(t, a, nodes, "lb-1", "lb-2", "lb-3")
	ctx := context.Background()
	if err := a.clusters.Create(ctx, c.ID, "lb-1", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.clusters.Store.Update(c.ID, func(c *clusters.Cluster) error {
		c.Member("lb-1").Vars = map[string]string{"priority": "150"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	lb4 := clusters.Member{NodeID: nodes["lb-4"].ID, Name: "lb-4", Address: "10.0.0.4"}

	// lb-4 fails on its way in: out again, lb-1 never drained.
	f.fail["lb-4 HAProxyApply"] = errors.New("haproxy -c: no")
	mark := f.mark()
	err := a.clusters.Replace(ctx, c.ID, "lb-1", lb4, clusters.ReplaceOptions{}, "admin")
	if err == nil || !strings.Contains(err.Error(), "lb-4 taken out again") {
		t.Errorf("lb-4 failing: %v", err)
	}
	if got := f.callsOf("lb-4", mark); !slices.Contains(got, "ClusterLeave") {
		t.Errorf("lb-4 not taken out: %v", got)
	}
	if slices.Contains(f.callsOf("lb-1", mark), "ClusterDrain") {
		t.Error("lb-1 drained although lb-4 never came in")
	}
	if cur, _ := a.clusters.Store.Get(c.ID); len(cur.Members) != 3 || cur.Member("lb-4") != nil {
		t.Errorf("the cluster after: %+v", cur.Members)
	}
	delete(f.fail, "lb-4 HAProxyApply")

	// lb-1 doesn't drain: back in service, lb-4 out.
	f.fail["lb-1 ClusterDrain"] = errors.New("still MASTER of front")
	mark = f.mark()
	err = a.clusters.Replace(ctx, c.ID, "lb-1", lb4, clusters.ReplaceOptions{}, "admin")
	if err == nil || !strings.Contains(err.Error(), "lb-1 didn't drain") {
		t.Errorf("lb-1 not draining: %v", err)
	}
	if !slices.Contains(f.callsOf("lb-1", mark), "ClusterUndrain") || !slices.Contains(f.callsOf("lb-4", mark), "ClusterLeave") {
		t.Errorf("lb-1 %v, lb-4 %v", f.callsOf("lb-1", mark), f.callsOf("lb-4", mark))
	}
	delete(f.fail, "lb-1 ClusterDrain")

	// For real: the order, the variables, lb-1 gone.
	mark = f.mark()
	if err := a.clusters.Replace(ctx, c.ID, "lb-1", lb4, clusters.ReplaceOptions{}, "admin"); err != nil {
		t.Fatal(err)
	}
	if !inOrder(f.callsSince(mark), "lb-4 ClusterSet lb-1,lb-2,lb-3,lb-4 +cert", "lb-4 ClusterDrain", "lb-4 ClusterStatus",
		"lb-4 ClusterUndrain", "lb-1 ClusterDrain", "lb-1 ClusterLeave", "lb-2 ClusterSet lb-2,lb-3,lb-4") {
		t.Errorf("the replacement's order: %v", f.callsSince(mark))
	}
	cur, _ := a.clusters.Store.Get(c.ID)
	if cur.Member("lb-1") != nil || cur.Member("lb-4") == nil || cur.Member("lb-4").Vars["priority"] != "150" {
		t.Errorf("after: %+v", cur.Members)
	}
	// lb-1 drained once, journaled once (campaigns 40, 41: twice - its
	// removal drained it again).
	if n := strings.Count(strings.Join(f.callsOf("lb-1", mark), " "), "ClusterDrain"); n != 1 {
		t.Errorf("lb-1 drained %d times: %v", n, f.callsOf("lb-1", mark))
	}
	drains := 0
	for _, e := range a.clusters.Store.Entries(c.ID, 100) {
		if e.Action == "drain" && e.Member == "lb-1" {
			drains++
		}
	}
	if drains != 1 {
		t.Errorf("lb-1's drain journaled %d times", drains)
	}
	if cur.SecretsFrom == "lb-1" {
		t.Error("the secrets still come from lb-1")
	}
}

// A member removed leaves drained - it may still run the cluster's VRRP
// or BGP configuration - and the journal says so; added again, it comes
// back in service (v2026.10.24-2's lab: a node removed sat drained, with
// nothing on it saying so, and would have joined again drained).
func TestClusterRejoinsInService(t *testing.T) {
	a, f, nodes := clusterApp(t, "lb-1", "lb-2", "lb-3")
	c := newCluster(t, a, nodes, "lb-1", "lb-2", "lb-3")
	ctx := context.Background()
	if err := a.clusters.Create(ctx, c.ID, "lb-1", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := a.clusters.RemoveMember(ctx, c.ID, "lb-3", false, "admin"); err != nil {
		t.Fatal(err)
	}
	said := func(words string) bool {
		return slices.ContainsFunc(a.clusters.Store.Entries(c.ID, 100), func(e clusters.Entry) bool { return strings.Contains(e.Message, words) })
	}
	if !f.nodes["lb-3"].drained || !said("lb-3 left the cluster, drained") {
		t.Errorf("lb-3 after its removal: drained %v, journal %+v", f.nodes["lb-3"].drained, a.clusters.Store.Entries(c.ID, 5))
	}
	mark := f.mark()
	if err := a.clusters.AddMember(ctx, c.ID, clusters.Member{NodeID: nodes["lb-3"].ID, Name: "lb-3", Address: "10.0.0.3"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := f.callsOf("lb-3", mark); !inOrder(got, "ClusterStatus", "ClusterUndrain") || f.nodes["lb-3"].drained || !said("lb-3 was drained") {
		t.Errorf("lb-3 joined again: %v, drained %v", got, f.nodes["lb-3"].drained)
	}
	// A node that wasn't drained isn't undrained.
	if slices.Contains(f.callsOf("lb-1", 0), "ClusterUndrain") {
		t.Errorf("lb-1 undrained: %v", f.callsOf("lb-1", 0))
	}
}

// A member the cluster drained that comes back in service after a
// reboot - its release kept no drain across one - is drained again by
// the next check, and the journal says why; one undrained on the node
// itself is in service, the record following it (#356).
func TestClusterKeepsTheDrain(t *testing.T) {
	a, f, nodes := clusterApp(t, "lb-1", "lb-2")
	c := newCluster(t, a, nodes, "lb-1", "lb-2")
	ctx := context.Background()
	if err := a.clusters.Create(ctx, c.ID, "lb-1", "admin"); err != nil {
		t.Fatal(err)
	}
	c, _ = a.clusters.Store.Get(c.ID)
	if err := a.clusters.Drain(ctx, c.ID, "lb-2", "admin"); err != nil {
		t.Fatal(err)
	}
	said := func(words string) bool {
		return slices.ContainsFunc(a.clusters.Store.Entries(c.ID, 100), func(e clusters.Entry) bool { return strings.Contains(e.Message, words) })
	}
	// Rebooting: it doesn't answer - still drained as the cluster knows it.
	f.fail["lb-2 ClusterGet"] = errors.New("connection refused")
	if again := a.clusters.reconcile(ctx, c); !again {
		t.Error("a member that doesn't answer isn't checked again soon")
	}
	if st := a.clusters.Store.State(c.ID).Members["lb-2"]; !st.Drained {
		t.Fatalf("lb-2 while it reboots: %+v", st)
	}
	// Back, in service: its release kept no drain.
	delete(f.fail, "lb-2 ClusterGet")
	f.nodes["lb-2"].drained = false
	mark := f.mark()
	if again := a.clusters.reconcile(ctx, c); again {
		t.Errorf("an error: %+v", a.clusters.Store.State(c.ID).Members["lb-2"])
	}
	if !slices.Contains(f.callsOf("lb-2", mark), "ClusterDrain") || !f.nodes["lb-2"].drained {
		t.Fatalf("lb-2 not drained again: %v", f.callsOf("lb-2", mark))
	}
	if st := a.clusters.Store.State(c.ID).Members["lb-2"]; !st.Drained || st.Error != "" {
		t.Errorf("lb-2 drained again: %+v", st)
	}
	if !said("lb-2 came back undrained after a reboot") {
		t.Errorf("the journal: %+v", a.clusters.Store.Entries(c.ID, 5))
	}
	// Drained it stays: nothing more.
	mark = f.mark()
	a.clusters.reconcile(ctx, c)
	if slices.Contains(f.callsOf("lb-2", mark), "ClusterDrain") {
		t.Error("drained twice")
	}
	// The drain again failing: a problem, tried at the next check.
	f.nodes["lb-2"].drained = false
	f.fail["lb-2 ClusterDrain"] = errors.New("deadline exceeded")
	if again := a.clusters.reconcile(ctx, c); !again {
		t.Error("a failed drain isn't tried again soon")
	}
	if st := a.clusters.Store.State(c.ID).Members["lb-2"]; !st.Drained || !strings.Contains(st.Error, "draining it again failed") {
		t.Errorf("lb-2 after a failed drain: %+v", st)
	}
	view := a.clusterView(c, nil)
	if !slices.ContainsFunc(view.Problems, func(p string) bool { return strings.Contains(p, "draining it again failed") }) {
		t.Errorf("problems: %v", view.Problems)
	}
	delete(f.fail, "lb-2 ClusterDrain")
	a.clusters.reconcile(ctx, c)
	if !f.nodes["lb-2"].drained {
		t.Fatal("not drained at the next check")
	}
	// Undrained on the node itself (janusctl cluster undrain): in
	// service, the cluster follows - never drained again.
	if err := f.ClusterUndrain(ctx, *c.Member("lb-2")); err != nil {
		t.Fatal(err)
	}
	mark = f.mark()
	a.clusters.reconcile(ctx, c)
	if slices.Contains(f.callsOf("lb-2", mark), "ClusterDrain") || f.nodes["lb-2"].drained {
		t.Fatal("an undrain on the node was fought")
	}
	if st := a.clusters.Store.State(c.ID).Members["lb-2"]; st.Drained {
		t.Errorf("the record didn't follow the node: %+v", st)
	}
	if !said("lb-2 was undrained on the node itself") {
		t.Errorf("the journal: %+v", a.clusters.Store.Entries(c.ID, 5))
	}
}

// Let's Encrypt in a cluster: the secrets' source orders, the others
// are told so with its thumbprint, and pull each renewal; a new source
// takes over.
func TestClusterLetsEncrypt(t *testing.T) {
	a, f, nodes := clusterApp(t, "lb-1", "lb-2", "lb-3")
	cert := func(name, serial string) *janusv1beta1.ACMECertificateStatus {
		return &janusv1beta1.ACMECertificateStatus{Name: name, State: "valid", Serial: serial}
	}
	running := janusv1beta1.ModuleState_MODULE_STATE_RUNNING
	f.mu.Lock()
	f.nodes["lb-1"].acme = &janusv1beta1.ACMEStatusResponse{State: running, Configured: true, AccountThumbprint: "thumb-1", Certificates: []*janusv1beta1.ACMECertificateStatus{cert("site", "01"), cert("wild", "02")}}
	f.nodes["lb-2"].acme = &janusv1beta1.ACMEStatusResponse{State: running, AccountThumbprint: "thumb-2"}
	f.mu.Unlock() // lb-3: no letsencrypt extension
	c := newCluster(t, a, nodes, "lb-1", "lb-2", "lb-3")
	ctx := context.Background()
	if err := a.clusters.Create(ctx, c.ID, "lb-1", "admin"); err != nil {
		t.Fatal(err)
	}
	// Made: everyone told lb-1 orders, with its thumbprint.
	for _, n := range []string{"lb-2", "lb-3"} {
		if s := f.node(clusters.Member{Name: n}).set; s.GetAcmeOrderer() != "lb-1" || s.GetAcmeThumbprint() != "thumb-1" {
			t.Errorf("%s told: %q %q", n, s.GetAcmeOrderer(), s.GetAcmeThumbprint())
		}
	}
	if !journalSays(t, a, c.ID, "ordered by lb-1: the others order nothing") {
		t.Errorf("the journal: %+v", a.clusters.Store.Entries(c.ID, 20))
	}
	// In step: a check pulls nothing.
	mark := f.mark()
	c, _ = a.clusters.Store.Get(c.ID)
	if err := a.clusters.SyncACME(ctx, c, "cluster"); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(f.callsSince(mark), func(s string) bool { return strings.Contains(s, "ClusterPull") }) {
		t.Errorf("pulled with nothing renewed: %v", f.callsSince(mark))
	}
	// lb-1 renews "site": lb-2 pulls; lb-3, without the extension, doesn't.
	f.mu.Lock()
	f.nodes["lb-1"].acme.Certificates[0].Serial = "03"
	f.mu.Unlock()
	mark = f.mark()
	if err := a.clusters.SyncACME(ctx, c, "cluster"); err != nil {
		t.Fatal(err)
	}
	if got := f.callsSince(mark); !slices.Contains(got, "lb-2 ClusterPull lb-1 acme_config acme_certs") || slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "lb-3 ClusterPull") }) {
		t.Errorf("after a renewal: %v", got)
	}
	if !journalSays(t, a, c.ID, "lb-2 pulled lb-1's renewed certificate(s): site") {
		t.Errorf("the journal: %+v", a.clusters.Store.Entries(c.ID, 20))
	}
	// lb-2 becomes the source: told it orders, it does; its thumbprint
	// then goes to the others.
	if _, err := a.clusters.Store.Update(c.ID, func(c *clusters.Cluster) error { c.SecretsFrom = "lb-2"; return nil }); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.nodes["lb-2"].acme.Configured = true
	f.mu.Unlock()
	c, _ = a.clusters.Store.Get(c.ID)
	// One check: lb-2, still following lb-1, told first, alone; its
	// thumbprint then goes to the others, each told once - never "lb-2
	// orders" without it (they'd answer HTTP-01 with their own account
	// until the next check: v2026.10.25-3's lab).
	mark = f.mark()
	if err := a.clusters.SyncACME(ctx, c, "cluster"); err != nil {
		t.Fatal(err)
	}
	if s := f.node(clusters.Member{Name: "lb-2"}).set; s.GetAcmeOrderer() != "lb-2" {
		t.Errorf("lb-2 not told it orders: %q", s.GetAcmeOrderer())
	}
	for _, n := range []string{"lb-1", "lb-3"} {
		if s := f.node(clusters.Member{Name: n}).set; s.GetAcmeOrderer() != "lb-2" || s.GetAcmeThumbprint() != "thumb-2" {
			t.Errorf("%s after lb-2 took over: %q %q", n, s.GetAcmeOrderer(), s.GetAcmeThumbprint())
		}
	}
	got := f.callsSince(mark)
	if first := slices.IndexFunc(got, func(s string) bool { return strings.Contains(s, "ClusterSet") }); first < 0 || !strings.HasPrefix(got[first], "lb-2 ClusterSet") {
		t.Errorf("lb-2 not told first: %v", got)
	}
	for _, n := range []string{"lb-1", "lb-3"} {
		if k := len(slices.DeleteFunc(slices.Clone(got), func(s string) bool { return !strings.HasPrefix(s, n+" ClusterSet") })); k != 1 {
			t.Errorf("%s told %d times in the check, want once: %v", n, k, got)
		}
	}
	if !journalSays(t, a, c.ID, "ordered by lb-2: the others order nothing") {
		t.Errorf("the journal: %+v", a.clusters.Store.Entries(c.ID, 20))
	}
	// Each one told reloads HAProxy when its HTTP-01 answer changes: its
	// stick tables learnt back before the next one is told - members
	// reloading together lose them.
	var order []string
	for _, call := range got {
		if strings.Contains(call, " ClusterSet ") || strings.HasSuffix(call, " ClusterStatus") {
			order = append(order, strings.SplitN(call, " ", 3)[0]+" "+strings.SplitN(call, " ", 3)[1])
		}
	}
	if !inOrder(order, "lb-2 ClusterSet", "lb-2 ClusterStatus", "lb-1 ClusterSet", "lb-1 ClusterStatus", "lb-2 ClusterSet", "lb-2 ClusterStatus", "lb-3 ClusterSet", "lb-3 ClusterStatus") {
		t.Errorf("each member's tables before the next one is told: %v", order)
	}
	// One that doesn't learn them, a peer up: the others aren't told.
	a.clusters.LearnTimeout = 1500 * time.Millisecond
	if _, err := a.clusters.Store.Update(c.ID, func(c *clusters.Cluster) error { c.SecretsFrom = "lb-1"; return nil }); err != nil {
		t.Fatal(err)
	}
	c, _ = a.clusters.Store.Get(c.ID)
	f.mu.Lock()
	f.nodes["lb-1"].learning = true
	f.mu.Unlock()
	mark = f.mark()
	if err := a.clusters.SyncACME(ctx, c, "cluster"); err == nil || !strings.Contains(err.Error(), "not learnt") {
		t.Errorf("lb-1 not learning its tables: %v", err)
	}
	if calls := f.callsSince(mark); slices.ContainsFunc(calls, func(s string) bool {
		return strings.HasPrefix(s, "lb-2 ClusterSet") || strings.HasPrefix(s, "lb-3 ClusterSet")
	}) {
		t.Errorf("told the others while lb-1 hadn't its tables: %v", calls)
	}
}

// Prefixes: its addrs as a host's (/32, /128), its member address in a
// /24 - and 10.0.2.15/24, what every QEMU guest has on its user-mode NIC.
func (f *clusterFake) Prefixes(_ context.Context, m clusters.Member) ([]netip.Prefix, error) {
	if err := f.call(m, "Prefixes", ""); err != nil {
		return nil, err
	}
	var out []netip.Prefix
	for _, a := range f.node(m).addrs {
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	if a, err := netip.ParseAddr(m.Address); err == nil {
		out = append(out, netip.PrefixFrom(a, 24))
	}
	return append(out, netip.MustParsePrefix("10.0.2.15/24")), nil
}

// fakeNetwork is m's network configuration: its own, or its member
// address static on "lan".
func (f *clusterFake) fakeNetwork(m clusters.Member) *janusv1beta1.NetworkConfig {
	if cfg := f.node(m).netcfg; cfg != nil {
		return proto.Clone(cfg).(*janusv1beta1.NetworkConfig)
	}
	return &janusv1beta1.NetworkConfig{Interfaces: []*janusv1beta1.NetworkInterface{{Name: "lan", Mac: "52:54:00:aa:00:01",
		Mode: janusv1beta1.AddressingMode_ADDRESSING_MODE_STATIC, Addresses: []string{m.Address + "/24"}, Gateway: "10.0.0.254"}}}
}

func (f *clusterFake) NetworkConfig(_ context.Context, m clusters.Member) (*janusv1beta1.NetworkConfig, error) {
	if err := f.call(m, "NetworkConfig", ""); err != nil {
		return nil, err
	}
	return f.fakeNetwork(m), nil
}

// NetworkStatus: its configuration's interfaces, a DHCP one holding the
// member address.
func (f *clusterFake) NetworkStatus(_ context.Context, m clusters.Member) (*janusv1beta1.NetworkStatusResponse, error) {
	if err := f.call(m, "NetworkStatus", ""); err != nil {
		return nil, err
	}
	st := &janusv1beta1.NetworkStatusResponse{Managed: true, DnsServers: []string{"10.0.0.53"}}
	for _, i := range f.fakeNetwork(m).GetInterfaces() {
		is := &janusv1beta1.NetworkInterfaceStatus{Name: i.GetName(), Kind: "physical", Mac: i.GetMac(), Mode: i.GetMode(), Addresses: i.GetAddresses()}
		if i.GetMode() == janusv1beta1.AddressingMode_ADDRESSING_MODE_DHCP {
			is.Addresses = []string{m.Address + "/24"}
			if l := f.node(m).leases[i.GetName()]; l != "" {
				is.Addresses = []string{l}
			}
		}
		st.Interfaces = append(st.Interfaces, is)
	}
	return st, nil
}

func (f *clusterFake) Addresses(_ context.Context, m clusters.Member) ([]netip.Addr, error) {
	if err := f.call(m, "Addresses", ""); err != nil {
		return nil, err
	}
	out := slices.Clone(f.node(m).addrs)
	if a, err := netip.ParseAddr(m.Address); err == nil {
		out = append(out, a)
	}
	return out, nil
}

const securityPolicyDoc = `{
  "mode": "block",
  "lists": [
    {"name": "open", "url": "https://lists.example.org/drop.json"},
    {"name": "ours", "url": "https://lists.example.net/blocked.tsv", "format": "tsv",
     "header": {"name": "Authorization", "value": "%s"}}
  ]
}`

// The WAF policy as a cluster's domain: a version's waf.json is every
// member's policy, locked there; a broken one never makes a version, a
// member that changed its own is told drifted and never overwritten.
func TestClusterWAF(t *testing.T) {
	a, f, nodes := clusterApp(t, "lb-1", "lb-2")
	c := newCluster(t, a, nodes, "lb-1", "lb-2")
	ctx := context.Background()
	if err := a.clusters.Create(ctx, c.ID, "lb-1", "admin"); err != nil {
		t.Fatal(err)
	}
	files := func(policy string) map[string][]byte {
		return map[string][]byte{"haproxy.cfg": []byte("global # lb-1\n"), "waf.json": []byte(policy)}
	}
	// A policy a node would refuse never makes a version.
	if _, err := a.clusters.Store.NewVersion(c.ID, "admin", "", files(`{"mode": "blok"}`)); err == nil || !strings.Contains(err.Error(), `waf.json: mode "blok"`) {
		t.Fatalf("a version with a broken policy: %v", err)
	}
	v2, err := a.clusters.Store.NewVersion(c.ID, "admin", "", files(`{"mode":"detect","inspect":{"paths":["/login"]},"exclude":[942100,913100]}`))
	if err != nil {
		t.Fatal(err)
	}
	// Managed, and a version without the file: refused before any member
	// is touched.
	if err := a.clusters.SetManaged(c.ID, []string{"haproxy", "files", "waf"}, 2, "admin"); err != nil {
		t.Fatal(err)
	}
	v3, err := a.clusters.Store.NewVersion(c.ID, "admin", "", map[string][]byte{"haproxy.cfg": []byte("global # lb-1\n")})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.clusters.Apply(ctx, c.ID, v3.Version, nil, "admin"); err == nil || !strings.Contains(err.Error(), "configures no waf") {
		t.Fatalf("a version without waf.json, the domain managed: %v", err)
	}
	if err := a.clusters.Apply(ctx, c.ID, v2.Version, nil, "admin"); err != nil {
		t.Fatal(err)
	}
	// Every member has it, as a node saves it, and locks it.
	want, errs := waf.Parse([]byte(`{"mode":"detect","inspect":{"paths":["/login"]},"exclude":[942100,913100]}`))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	for _, name := range []string{"lb-1", "lb-2"} {
		if got := f.nodes[name].modules["waf"]; !bytes.Equal(got, want.Canonical()) {
			t.Errorf("%s's policy: %s", name, got)
		}
		if !slices.Contains(f.nodes[name].info.Managed, "waf") {
			t.Errorf("%s doesn't lock the policy: %v", name, f.nodes[name].info.Managed)
		}
	}
	// The same version again changes nothing on a member.
	mark := f.mark()
	if err := a.clusters.Apply(ctx, c.ID, v2.Version, nil, "admin"); err != nil {
		t.Fatal(err)
	}
	if calls := f.callsSince(mark); slices.ContainsFunc(calls, func(c string) bool {
		return strings.Contains(c, "ModuleApply") && strings.Contains(c, "waf") && !strings.HasSuffix(c, "check")
	}) {
		t.Errorf("the same policy was applied again: %v", calls)
	}
	// A member whose policy was changed by hand: drifted, said, never
	// overwritten by the check.
	f.nodes["lb-2"].modules["waf"] = []byte(`{"mode": "block"}`)
	c, _ = a.clusters.Store.Get(c.ID)
	a.clusters.reconcile(ctx, c)
	if ms := a.clusters.Store.State(c.ID).Members["lb-2"]; !slices.Equal(ms.Drift, []string{"waf"}) {
		t.Errorf("lb-2's drift: %+v", ms)
	}
	if got := string(f.nodes["lb-2"].modules["waf"]); got != `{"mode": "block"}` {
		t.Errorf("the check overwrote lb-2's policy: %s", got)
	}
	// An apply takes it back.
	if err := a.clusters.Apply(ctx, c.ID, v2.Version, nil, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := f.nodes["lb-2"].modules["waf"]; !bytes.Equal(got, want.Canonical()) {
		t.Errorf("lb-2's policy after an apply: %s", got)
	}
}

// The security policy as a cluster's domain: the same on every member, a
// list's credential never in a version - the cluster keeps it apart and
// sends it with the policy.
func TestClusterSecurity(t *testing.T) {
	a, f, nodes := clusterApp(t, "lb-1", "lb-2")
	c := newCluster(t, a, nodes, "lb-1", "lb-2")
	ctx := context.Background()
	if err := a.clusters.Create(ctx, c.ID, "lb-1", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := a.clusters.SetManaged(c.ID, []string{"haproxy", "files", "security"}, 2, "admin"); err != nil {
		t.Fatal(err)
	}
	files := func(policy string) map[string][]byte {
		return map[string][]byte{"haproxy.cfg": []byte("global # lb-1\n"), "security.json": []byte(policy)}
	}
	// A version never holds a credential, nor a policy the node refuses.
	if _, err := a.clusters.Store.NewVersion(c.ID, "admin", "", files(fmt.Sprintf(securityPolicyDoc, "Bearer abc"))); err == nil || !strings.Contains(err.Error(), "holds a credential (list ours's Authorization header)") {
		t.Fatalf("a version with a credential: %v", err)
	}
	if _, err := a.clusters.Store.NewVersion(c.ID, "admin", "", files(`{"mode": "blok"}`)); err == nil || !strings.Contains(err.Error(), "security.json: mode") {
		t.Fatalf("a version with a broken policy: %v", err)
	}
	proxied := `{"mode": "block", "fetch": {"via": "proxy", "proxy": {"url": "http://p.example:3128", "username": "u", "password": %q}}}`
	if _, err := a.clusters.Store.NewVersion(c.ID, "admin", "", files(fmt.Sprintf(proxied, "pw"))); err == nil || !strings.Contains(err.Error(), "the password of the lists' proxy") {
		t.Fatalf("a version with the proxy's password: %v", err)
	}
	v2, err := a.clusters.Store.NewVersion(c.ID, "admin", "", files(fmt.Sprintf(securityPolicyDoc, security.Secret)))
	if err != nil {
		t.Fatal(err)
	}
	// Without the credential nothing is applied, and no member touched.
	mark := f.mark()
	err = a.clusters.Apply(ctx, c.ID, v2.Version, nil, "admin")
	if err == nil || !strings.Contains(err.Error(), "the cluster has no credential for list ours") {
		t.Fatalf("an apply without the credential: %v", err)
	}
	if calls := f.callsSince(mark); slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "Apply") && !strings.HasSuffix(c, "check") }) {
		t.Errorf("a member was touched: %v", calls)
	}
	// The cluster manages the policy from version 2 on, and no member
	// runs it yet: none locked it, so none "took it back".
	c, _ = a.clusters.Store.Get(c.ID)
	a.clusters.reconcile(ctx, c)
	for name, ms := range a.clusters.Store.State(c.ID).Members {
		if len(ms.Released) > 0 {
			t.Errorf("%s is said to have released %v after an apply that never reached it", name, ms.Released)
		}
	}
	var kept *clusters.KeptError
	if err := a.clusters.SetSecuritySecret(ctx, c.ID, "Not A Name", "x", "admin"); err == nil || errors.As(err, &kept) {
		t.Errorf("a credential for what isn't a list's name: %v", err)
	}
	if err := a.clusters.SetSecuritySecret(ctx, c.ID, "ours", "two\nlines", "admin"); err == nil {
		t.Error("a credential of two lines")
	}
	// The apply that stopped left its error on the cluster, as the job
	// that ran it does; another kind of error is not the credential's to
	// clear.
	stopped := err.Error()
	setError := func(msg string) {
		t.Helper()
		if _, err := a.clusters.Store.Update(c.ID, func(c *clusters.Cluster) error { c.Error = msg; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	setError(stopped)
	if err := a.clusters.SetSecuritySecret(ctx, c.ID, "ours", "Bearer abc", "admin"); err != nil {
		t.Fatal(err)
	}
	c, _ = a.clusters.Store.Get(c.ID)
	if !slices.Equal(c.SecuritySecrets, []string{"ours"}) {
		t.Errorf("the cluster's credentials: %v", c.SecuritySecrets)
	}
	if c.Error != "" {
		t.Errorf("the missing credential's error stays once it is given: %q", c.Error)
	}
	setError("lb-2: connection refused")
	if err := a.clusters.SetSecuritySecret(ctx, c.ID, "ours", "Bearer abc", "admin"); err != nil {
		t.Fatal(err)
	}
	if c, _ = a.clusters.Store.Get(c.ID); c.Error != "lb-2: connection refused" {
		t.Errorf("another error was cleared by a credential: %q", c.Error)
	}
	setError("")
	if err := a.clusters.Apply(ctx, c.ID, v2.Version, nil, "admin"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"lb-1", "lb-2"} {
		got := string(f.nodes[name].modules["security"])
		if !strings.Contains(got, `"value": "Bearer abc"`) || strings.Contains(got, security.Secret) {
			t.Errorf("%s's policy: %s", name, got)
		}
		if !slices.Contains(f.nodes[name].info.Managed, "security") {
			t.Errorf("%s doesn't lock the policy: %v", name, f.nodes[name].info.Managed)
		}
	}
	// What a member gives back has the credential masked: that isn't a
	// drift, and the same version applied again changes nothing.
	c, _ = a.clusters.Store.Get(c.ID)
	a.clusters.reconcile(ctx, c)
	for name, ms := range a.clusters.Store.State(c.ID).Members {
		if len(ms.Drift) > 0 {
			t.Errorf("%s drifted: %v", name, ms.Drift)
		}
	}
	mark = f.mark()
	if err := a.clusters.Apply(ctx, c.ID, v2.Version, nil, "admin"); err != nil {
		t.Fatal(err)
	}
	applies := func(calls []string) int {
		n := 0
		for _, c := range calls {
			if strings.HasSuffix(c, " ModuleApply security") {
				n++
			}
		}
		return n
	}
	if calls := f.callsSince(mark); applies(calls) != 0 {
		t.Errorf("the same policy was applied again: %v", calls)
	}
	// A policy changed by hand on a member, its lock released: drift.
	f.nodes["lb-2"].modules["security"] = []byte(`{"mode": "observe"}`)
	a.clusters.reconcile(ctx, c)
	if ms := a.clusters.Store.State(c.ID).Members["lb-2"]; !slices.Equal(ms.Drift, []string{"security"}) {
		t.Errorf("lb-2's drift: %v", ms.Drift)
	}
	if err := a.clusters.Apply(ctx, c.ID, v2.Version, nil, "admin"); err != nil {
		t.Fatal(err)
	}
	// A credential replaced reaches the members at once.
	mark = f.mark()
	if err := a.clusters.SetSecuritySecret(ctx, c.ID, "ours", "Bearer new", "admin"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"lb-1", "lb-2"} {
		if got := string(f.nodes[name].modules["security"]); !strings.Contains(got, `"value": "Bearer new"`) {
			t.Errorf("%s after the credential changed: %s", name, got)
		}
	}
	if n := applies(f.callsSince(mark)); n != 2 {
		t.Errorf("%d applies of the policy for a new credential, want one a member", n)
	}
	// A member that can't be given it: the credential is kept all the
	// same, and the error says it is.
	f.fail["lb-2 ModuleApply"] = errors.New("unreachable")
	err = a.clusters.SetSecuritySecret(ctx, c.ID, "ours", "Bearer newer", "admin")
	if !errors.As(err, &kept) || !strings.Contains(err.Error(), "the credential is kept, but not every member has it yet") || !strings.Contains(err.Error(), "lb-2: unreachable") {
		t.Errorf("a credential a member couldn't be given: %v", err)
	}
	delete(f.fail, "lb-2 ModuleApply")
	if got := string(f.nodes["lb-1"].modules["security"]); !strings.Contains(got, `"value": "Bearer newer"`) {
		t.Errorf("lb-1 after a credential lb-2 couldn't take: %s", got)
	}
	// Once a member ran the cluster's policy and no longer locks it, it
	// did release it.
	f.nodes["lb-2"].info.Managed = []string{"haproxy", "files"}
	a.clusters.reconcile(ctx, c)
	if ms := a.clusters.Store.State(c.ID).Members["lb-2"]; !slices.Contains(ms.Released, "security") {
		t.Errorf("lb-2 released the policy and the check doesn't say so: %+v", ms.Released)
	}
	if err := a.clusters.Apply(ctx, c.ID, v2.Version, nil, "admin"); err != nil {
		t.Fatal(err)
	}
	// The view names the lists, never a credential; the journal neither.
	view := a.clusterView(c, nil)
	if !slices.Equal(view.SecuritySecrets, []string{"ours"}) || len(view.SecuritySecretsMissing) != 0 {
		t.Errorf("view: %v, missing %v", view.SecuritySecrets, view.SecuritySecretsMissing)
	}
	for _, e := range a.clusters.Store.Entries(c.ID, 100) {
		if strings.Contains(e.Message, "Bearer") {
			t.Errorf("the journal holds a credential: %s", e.Message)
		}
	}
	// Taken away: the cluster says what its version still asks for, and
	// a new member couldn't be given the policy.
	if err := a.clusters.SetSecuritySecret(ctx, c.ID, "ours", "", "admin"); err != nil {
		t.Fatal(err)
	}
	c, _ = a.clusters.Store.Get(c.ID)
	view = a.clusterView(c, nil)
	if !slices.Equal(view.SecuritySecretsMissing, []string{"ours"}) || !slices.ContainsFunc(view.Problems, func(p string) bool {
		return strings.Contains(p, "asks for a credential the cluster doesn't have (ours)")
	}) {
		t.Errorf("after the credential was taken away: missing %v, problems %v", view.SecuritySecretsMissing, view.Problems)
	}
	if err := a.clusters.SetSecuritySecret(ctx, c.ID, "ours", "", "admin"); err == nil {
		t.Error("a credential the cluster doesn't have was taken away")
	}
	// A member whose release can't lock the policy: said before any is
	// touched.
	if err := a.clusters.SetSecuritySecret(ctx, c.ID, "ours", "Bearer new", "admin"); err != nil {
		t.Fatal(err)
	}
	// The password of the lists' proxy is a credential too, under a name
	// no list can have.
	vp, err := a.clusters.Store.NewVersion(c.ID, "admin", "", files(fmt.Sprintf(proxied, security.Secret)))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.clusters.Apply(ctx, c.ID, vp.Version, nil, "admin"); err == nil || !strings.Contains(err.Error(), security.ProxySecret) {
		t.Errorf("an apply without the proxy's password: %v", err)
	}
	if err := a.clusters.SetSecuritySecret(ctx, c.ID, security.ProxySecret, "pr0xy-pw", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := a.clusters.Apply(ctx, c.ID, vp.Version, nil, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := string(f.nodes["lb-1"].modules["security"]); !strings.Contains(got, `"password": "pr0xy-pw"`) {
		t.Errorf("lb-1's policy through the proxy: %s", got)
	}
	f.nodes["lb-2"].noSecurityLock = true
	v3, _ := a.clusters.Store.NewVersion(c.ID, "admin", "", files(`{"mode": "observe"}`))
	if err := a.clusters.Apply(ctx, c.ID, v3.Version, nil, "admin"); err == nil || !strings.Contains(err.Error(), "lb-2's release can't lock the security policy") {
		t.Errorf("a member that can't lock the policy: %v", err)
	}
}
