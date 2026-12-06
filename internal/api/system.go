// Package api implements the Janus gRPC control-plane services
// declared in api/proto/janus/v1alpha1. Every service is registered
// from day one (see cmd/janusd); a method not implemented yet returns
// codes.Unimplemented (see docs/api-routes.md).
package api

import (
	"context"
	"crypto/x509"
	"log"
	"net/netip"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	janusv1alpha1 "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/bootslot"
	"github.com/swenske/Janus/internal/cluster"
	"github.com/swenske/Janus/internal/consolelimit"
	"github.com/swenske/Janus/internal/exporter"
	"github.com/swenske/Janus/internal/extensions"
	"github.com/swenske/Janus/internal/haproxy"
	"github.com/swenske/Janus/internal/logship"
	"github.com/swenske/Janus/internal/logvol"
	"github.com/swenske/Janus/internal/pki"
	"github.com/swenske/Janus/internal/ring"
	"github.com/swenske/Janus/internal/schematic"
	"github.com/swenske/Janus/internal/secureboot"
	"github.com/swenske/Janus/internal/settingscompat"
	"github.com/swenske/Janus/internal/statexfer"
	"github.com/swenske/Janus/internal/sysctl"
)

// System implements janusv1alpha1.SystemServiceServer. Every method it
// doesn't override falls through to UnimplementedSystemServiceServer's
// generated codes.Unimplemented response.
type System struct {
	janusv1alpha1.UnimplementedSystemServiceServer

	// BuildVersion is the daemon build version, set by cmd/janusd
	// from build-time ldflags.
	BuildVersion string

	// LocalCA is the node's own CA, now (LocalCARotate replaces it): it
	// issues the client certificates GenerateClientConfiguration hands
	// out. Reaching this RPC at all already required a valid client
	// certificate (mTLS is enforced on the whole listener, see
	// cmd/janusd) - this is for rotating/reissuing credentials, not
	// bootstrapping the very first one (that comes from the admin
	// certificate LoadOrBootstrap prints on first boot).
	LocalCA func() *pki.CA

	// Cluster is the node's cluster membership (internal/cluster):
	// CertificateRequest makes its member key there.
	Cluster *cluster.Store

	// StateRoot is the STATE partition's mount point, for StateExport and
	// StateImport (internal/statexfer); "" off a node.
	StateRoot string

	// Logs holds each managed service's captured output, by service id
	// ("janusd", "haproxy") - see Logs.
	ServiceLogs map[string]*ring.Ring[string]

	// LogVolume keeps the logs across reboots (internal/logvol) - nil on
	// a node without a LOGS partition. LogDevice is its device.
	LogVolume *logvol.Volume
	LogDevice string

	// LogShip sends the logs to the configured servers
	// (internal/logship); its configuration is kept in LogShipDir.
	LogShip    *logship.Shipper
	LogShipDir string

	// Clients are the connections to the API (ClientList) - nil: none
	// kept.
	Clients *Clients

	// HAProxy is the supervised haproxy, for the service-control and
	// Stats RPCs.
	HAProxy *haproxy.Manager

	// Extensions runs the services of the image's optional extensions.
	// Nil or empty for an image without any.
	Extensions *extensions.Manager

	// Exporter serves the node's Prometheus metrics (MetricsConfig*).
	Exporter *exporter.Server
	// Main returns the main interface's addresses, where the exporters
	// listen by default (netmgr's MainAddresses; nil: every address).
	Main func() []netip.Addr

	// Sysctl changes the whitelisted kernel parameters (Sysctl*).
	Sysctl *sysctl.Manager
	// Console is the services' share of the console (nil: not managed
	// by this janusd - the budget can't be read or set).
	Console *consolelimit.Budget

	// transfer is the key this node pulls another's state with
	// (state_grant.go).
	transfer transferKey
}

func (s *System) Version(_ context.Context, _ *emptypb.Empty) (*janusv1alpha1.VersionResponse, error) {
	resp := &janusv1alpha1.VersionResponse{
		Version:       s.BuildVersion,
		GoVersion:     runtime.Version(),
		KernelVersion: KernelVersion(),
		ActiveSlot:    CurrentActiveSlot(),
		SchematicId:   CurrentSchematic(),
		Arch:          runtime.GOARCH,
		SecureBoot:    secureBootState(secureboot.Current()),
		Settings:      selfSettings(),
	}
	// What its settings use (what could be read: settingsUsed's error
	// is Rollback's and Upgrade's to log).
	if used, _ := settingsUsed(); len(used) > 0 {
		resp.SettingsUsed = settingscompat.Schema(used).Flatten()
	}
	if s.Extensions != nil {
		for _, m := range s.Extensions.Manifests() {
			resp.Extensions = append(resp.Extensions, &janusv1alpha1.ExtensionInfo{Name: m.Name, Version: m.Version, Description: m.Description})
		}
	}
	resp.InactiveSlot = InactiveSlotImage()
	resp.SlotBytes = SlotBytes()
	if info := ImageInfo(); info != nil {
		resp.Schematic = string(info.Schematic)
		resp.Haproxy = imageComponent(info.HAProxy)
		resp.Kernel = imageComponent(info.Kernel)
		return resp, nil
	}
	// An image that doesn't say (a local or test build): what can be told
	// from the running system.
	if resp.SchematicId == schematic.DefaultID() {
		resp.Schematic = string(schematic.Default().Canonical())
	}
	if s.HAProxy != nil {
		if info, err := s.HAProxy.ShowInfo(); err == nil {
			v := HAProxyVersion(info.Version)
			resp.Haproxy = &janusv1alpha1.ImageComponent{Version: v, Variant: haproxyBranch(v)}
		}
	}
	return resp, nil
}

// secureBootState is internal/secureboot's state as the API says it.
func secureBootState(s secureboot.State) janusv1alpha1.SecureBoot {
	switch s {
	case secureboot.StateNoUEFI:
		return janusv1alpha1.SecureBoot_SECURE_BOOT_NO_UEFI
	case secureboot.StateOff:
		return janusv1alpha1.SecureBoot_SECURE_BOOT_OFF
	case secureboot.StateOn:
		return janusv1alpha1.SecureBoot_SECURE_BOOT_ON
	}
	return janusv1alpha1.SecureBoot_SECURE_BOOT_UNSPECIFIED
}

func imageComponent(c schematic.ImageComponent) *janusv1alpha1.ImageComponent {
	return &janusv1alpha1.ImageComponent{Variant: c.Variant, Version: c.Version, Pinned: c.Pinned, ReleaseDefault: c.Default}
}

// HAProxyVersion is the release in show info's Version ("3.4.6-56332c5":
// "3.4.6").
func HAProxyVersion(v string) string {
	v, _, _ = strings.Cut(v, "-")
	return v
}

// haproxyBranch is a HAProxy version's branch ("3.4.6": "3.4").
func haproxyBranch(v string) string {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 3 {
		return ""
	}
	return parts[0] + "." + parts[1]
}

var (
	imageInfoOnce sync.Once
	imageInfo     *schematic.ImageInfo
	// imageInfoPath and cmdlinePath are variables for tests.
	imageInfoPath = schematic.ImageInfoPath
	cmdlinePath   = "/proc/cmdline"
)

// ImageInfo is what the node's image says it is built with
// (schematic.ImageInfoPath, under dm-verity with the rest of the
// rootfs), read once: nil when the image doesn't say, or when its
// schematic isn't the one the node booted (logged - the signed command
// line is authoritative).
func ImageInfo() *schematic.ImageInfo {
	imageInfoOnce.Do(func() {
		data, err := os.ReadFile(imageInfoPath)
		if err != nil {
			if !os.IsNotExist(err) {
				log.Printf("image: %v", err)
			}
			return
		}
		info, _, err := schematic.ParseImageInfo(data)
		if err != nil {
			log.Printf("image: %s: %v", imageInfoPath, err)
			return
		}
		if booted := currentSchematic(cmdlinePath); booted != info.SchematicID {
			log.Printf("image: %s describes schematic %s, but this node booted %s - not reported", imageInfoPath, info.SchematicID, booted)
			return
		}
		imageInfo = info
	})
	return imageInfo
}

// CurrentSchematic is the image schematic this node booted, from its
// signed kernel command line; empty if it can't be read.
func CurrentSchematic() string { return currentSchematic(cmdlinePath) }

func currentSchematic(path string) string {
	cmdline, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	id, ok := schematic.FromCmdline(string(cmdline))
	if !ok {
		return ""
	}
	return id
}

// KernelVersion reads /proc/sys/kernel/osrelease (e.g. "6.18.53") -
// the same value `uname -r` reports, simpler to read than parsing
// /proc/version's full free-form string. Empty on any read error - this
// field is informational, never worth failing Version over.
func KernelVersion() string {
	data, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// CurrentActiveSlot best-effort resolves which A/B slot this boot came
// from, the same way internal/api/lifecycle.go's resolveBootContext
// does - but never errors: an initramfs-only test boot, or any other
// non-A/B boot, legitimately has no slot to report, and that's not a
// reason to fail Version (unlike Rollback, which genuinely can't
// proceed without one).
func CurrentActiveSlot() string {
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return ""
	}
	dataDev, ok := bootslot.DataDevice(string(cmdline))
	if !ok {
		return ""
	}
	slot, ok := bootslot.ActiveSlot(dataDev)
	if !ok {
		return ""
	}
	return slot
}

// clientNamePattern is what an issued client certificate's common name
// may be (64 is X.509's upper bound for one).
var clientNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._@:+-]{0,63}$`)

// CertificateRequest makes a new key on the node for the given purpose
// and returns a signing request for it: the caller brings the
// certificate back.
func (s *System) CertificateRequest(ctx context.Context, req *janusv1alpha1.CertificateRequestRequest) (*janusv1alpha1.CertificateRequestResponse, error) {
	caller, _ := CallerFrom(ctx)
	switch req.GetPurpose() {
	case janusv1alpha1.CertificatePurpose_CERTIFICATE_PURPOSE_CLUSTER_MEMBER:
		if s.Cluster == nil {
			return nil, status.Error(codes.Unimplemented, "this janusd keeps no cluster membership")
		}
		csr, err := s.Cluster.NewCSR()
		if err != nil {
			return nil, status.Errorf(codes.Internal, "the member key: %v", err)
		}
		log.Printf("cluster: a signing request made for the member certificate - by %s", caller)
		return &janusv1alpha1.CertificateRequestResponse{Csr: csr}, nil
	case janusv1alpha1.CertificatePurpose_CERTIFICATE_PURPOSE_STATE_TRANSFER:
		if err := s.transferAllowed(caller, false); err != nil { // a signing request: its key stays here
			return nil, err
		}
		if why := statexfer.InUse(s.StateRoot); why != "" {
			return nil, status.Errorf(codes.FailedPrecondition, "this node is in use (%s): Reset it first (janusctl system reset -state), then import", why)
		}
		csr, err := s.transfer.newCSR()
		if err != nil {
			return nil, status.Errorf(codes.Internal, "the state transfer key: %v", err)
		}
		log.Printf("state: a signing request made to pull another node's state - by %s", caller)
		return &janusv1alpha1.CertificateRequestResponse{Csr: csr}, nil
	}
	return nil, status.Errorf(codes.InvalidArgument, "purpose %s: unknown", req.GetPurpose())
}

func (s *System) GenerateClientConfiguration(_ context.Context, req *janusv1alpha1.GenerateClientConfigurationRequest) (*janusv1alpha1.GenerateClientConfigurationResponse, error) {
	roles := req.GetRoles()
	if len(roles) == 0 {
		roles = []string{pki.RoleAdmin}
	}
	for _, role := range roles {
		// Reject anything but the three human roles rather than silently
		// issuing a certificate whose role nothing checks for (see
		// internal/rbac) - or the Controller's, which a fleet issues.
		if role != pki.RoleAdmin && role != pki.RoleOperator && role != pki.RoleReader {
			return nil, status.Errorf(codes.InvalidArgument, "unknown role %q (known roles: %q, %q, %q)", role, pki.RoleAdmin, pki.RoleOperator, pki.RoleReader)
		}
	}

	name := req.GetName()
	if name == "" {
		name = "client"
	}
	if !clientNamePattern.MatchString(name) {
		return nil, status.Errorf(codes.InvalidArgument, "name %q: up to 64 letters, digits, spaces and ._@:+-, starting with a letter or digit", name)
	}
	// The node names its rescue certificates rescue:<name>, a recovery
	// kit's are kit:<name>: one it issues here mustn't pass for either in
	// its logs and audit.
	for _, reserved := range []string{"rescue:", "kit:"} {
		if strings.HasPrefix(strings.ToLower(name), reserved) {
			return nil, status.Errorf(codes.InvalidArgument, "name %q: %s<name> is how the node names %s certificates", name, reserved, map[string]string{"rescue:": "its rescue", "kit:": "a recovery kit's"}[reserved])
		}
	}
	validity := time.Duration(req.GetTtlSeconds()) * time.Second
	if validity != 0 && (validity < time.Minute || validity > pki.LeafValidity) {
		return nil, status.Errorf(codes.InvalidArgument, "ttl_seconds %d: between 60 and %d (one year), or 0 for one year", req.GetTtlSeconds(), int(pki.LeafValidity.Seconds()))
	}

	certPEM, keyPEM, err := s.LocalCA().Issue(pki.IssueOptions{
		CommonName:  name,
		Roles:       roles,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		Validity:    validity,
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "issue client certificate: %v", err)
	}

	return &janusv1alpha1.GenerateClientConfigurationResponse{
		Ca:  s.LocalCA().CertPEM,
		Crt: certPEM,
		Key: keyPEM,
	}, nil
}
