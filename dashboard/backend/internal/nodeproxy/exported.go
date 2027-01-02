package nodeproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/swenske/Janus/dashboard/backend/internal/store"
	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/cpufeatures"
	"github.com/swenske/Janus/internal/schematic"
	"github.com/swenske/Janus/internal/settingscompat"
)

// Shutdown has the node soft-stop HAProxy and power off - the clean half of
// destroying its machine, or of changing its hardware. It is asked again for
// a few seconds while the connection is down: right after the node started
// again, the shared connection is the one that broke, and the first try fails
// though the node answers - the callers then cut its power. Asked twice, a
// node powers off all the same, so this change can be sent again.
func Shutdown(ctx context.Context, node *store.Node) error {
	conn, err := dialNode(node)
	if err != nil {
		return err
	}
	return shutdown(ctx, conn)
}

// shutdownWait bounds shutdown's tries: a node that is down for good
// mustn't hold its machine's destruction.
var shutdownWait = 5 * time.Second

func shutdown(ctx context.Context, conn *grpc.ClientConn) error {
	conn.ResetConnectBackoff() // a try now, not after the backoff
	ctx, cancel := context.WithTimeout(ctx, shutdownWait)
	defer cancel()
	_, err := onceMore(ctx, func(opts ...grpc.CallOption) (*janusv1beta1.ShutdownResponse, error) {
		return janusv1beta1.NewSystemServiceClient(conn).Shutdown(ctx, &emptypb.Empty{}, opts...)
	})
	return err
}

// SSE is the per-node pages' Server-Sent Events writer (heartbeat
// included), for dashboardd's own streams.
type SSE struct{ s *sseWriter }

func NewSSE(w http.ResponseWriter, r *http.Request) (*SSE, bool) {
	s, ok := newSSE(w, r)
	if !ok {
		return nil, false
	}
	return &SSE{s: s}, true
}

// Comment writes an SSE comment, which browsers ignore - sent first, it
// opens the stream at once (EventSource reports it open) rather than at
// the first event.
func (s *SSE) Comment(text string) error { return s.s.write(": " + text + "\n\n") }

// Send writes one event ("" for the default "message" event). An error
// for the browser goes out as "failure", never "error" (EventSource's
// own connection-error event).
func (s *SSE) Send(event, payload string) error { return s.s.send(event, payload) }

// FactoryCatalog is what the image factory builds - extensions, HAProxy
// branches, kernel tracks - from its newest release that offers them,
// pre-releases left out (cached).
func FactoryCatalog(ctx context.Context) (*FactoryCatalogView, error) {
	return factoryCatalog(ctx)
}

// FactoryCatalogFor is what the image factory builds from version - a
// pre-release a machine is created with, say (cached).
func FactoryCatalogFor(ctx context.Context, version string) (*FactoryCatalogView, error) {
	return factoryCatalogFor(ctx, version)
}

// FactoryCatalogView is GET /api/factory/catalog's answer.
type FactoryCatalogView = factoryCatalogView

// ApplyNetwork puts cfg on trial on node and confirms it - from the
// address the node is reachable at afterwards, recorded in st if it
// moved. Unconfirmed, the node goes back to its previous configuration
// by itself, and this says why.
func ApplyNetwork(ctx context.Context, node *store.Node, st *store.Store, cfg *janusv1beta1.NetworkConfig) error {
	return ApplyNetworkWithin(ctx, node, st, cfg, time.Minute)
}

// ApplyNetworkWithin is ApplyNetwork, the node waiting window for the
// confirmation (5 s to 5 min) - confirmations tried until shortly before
// it ends, each over a new connection.
func ApplyNetworkWithin(ctx context.Context, node *store.Node, st *store.Store, cfg *janusv1beta1.NetworkConfig, window time.Duration) error {
	res, _, err := applyNetwork(ctx, node, cfg, uint32(window/time.Second))
	if err != nil {
		return err
	}
	confirmNetwork(node, st, res)
	if !res.Confirmed {
		return errors.New(res.Error)
	}
	if res.Error != "" {
		return errors.New(res.Error)
	}
	return nil
}

// Upgrade installs the update bundle at source on node (the node fetches
// it and checks its signature) and follows it until the node reboots
// into it, the way mode says - confirmed by the node itself once healthy
// (wait_for_health). It returns the node's last message, which says how
// it reboots.
func Upgrade(ctx context.Context, node *store.Node, source *janusv1beta1.ImageSource, mode janusv1beta1.RebootMode) (string, error) {
	conn, err := dialNode(node)
	if err != nil {
		return "", err
	}
	return upgradeFrom(ctx, janusv1beta1.NewLifecycleServiceClient(conn), source, mode)
}

// upgradeFrom has the node install the bundle at source, returning
// what it said last - once it reboots.
func upgradeFrom(ctx context.Context, client janusv1beta1.LifecycleServiceClient, source *janusv1beta1.ImageSource, mode janusv1beta1.RebootMode) (string, error) {
	stream, err := client.Upgrade(ctx, &janusv1beta1.UpgradeRequest{Source: source, WaitForHealth: true, RebootMode: mode})
	if err != nil {
		return "", errors.New(status.Convert(err).Message())
	}
	var last, said string
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			// The node reboots once it switched slots: the stream may
			// break then, as expected.
			if last == "rebooting" || last == "switching-slot" {
				return said, nil
			}
			return "", errors.New(status.Convert(err).Message())
		}
		last, said = msg.GetStage(), msg.GetMessage()
	}
	if last == "" {
		return "", errors.New("the upgrade reported nothing")
	}
	return said, nil
}

// cantFetchHint is how a node's Upgrade ends the error of a bundle it
// couldn't download (internal/api/lifecycle.go, since v2026.10.01-3).
const cantFetchHint = " - if the node can't reach that server"

// CantFetch reports whether err - Upgrade's - says the node couldn't
// download the bundle from its URL, and why, the advice left out: the
// Controller can push it then (RelayUpgrade).
func CantFetch(err error) (why string, ok bool) {
	if err == nil {
		return "", false
	}
	why, _, ok = strings.Cut(err.Error(), cantFetchHint)
	return why, ok
}

type NodeInfo struct {
	Version    string
	Schematic  string
	Extensions []string
	HAProxy    string
	Kernel     string
	// CPUMitigations is the schematic's choice as it names it: "off",
	// "on", or "" (the release's default).
	CPUMitigations string
	SecureBoot     string
	// InactiveVersion is the version in the node's other A/B slot - what
	// a rollback boots -, InactiveError why it can't be told
	// (VersionResponse.inactive_slot): both empty from a node that
	// doesn't say.
	InactiveVersion, InactiveError string
	// SettingsUsed is, by document, the settings the node's stored
	// documents use (VersionResponse.settings_used): nil from a node
	// that doesn't say.
	SettingsUsed map[string][]string
	// CPU is what the node's processor gives Janus's code
	// (internal/cpufeatures), present or missing: nil from a node before
	// CPUInfoResponse.flags, or whose CPUInfo failed - a nice-to-have.
	CPU []cpufeatures.Status
}

// SecureBootName is a node's Secure Boot state as the Controller's API
// says it: "on", "off", "none" (not a UEFI boot), or "" for a node too
// old to say.
func SecureBootName(sb janusv1beta1.SecureBoot) string {
	switch sb {
	case janusv1beta1.SecureBoot_SECURE_BOOT_ON:
		return "on"
	case janusv1beta1.SecureBoot_SECURE_BOOT_OFF:
		return "off"
	case janusv1beta1.SecureBoot_SECURE_BOOT_NO_UEFI:
		return "none"
	}
	return ""
}

func GetNodeInfo(ctx context.Context, node *store.Node) (*NodeInfo, error) {
	conn, err := dialNode(node)
	if err != nil {
		return nil, err
	}
	v, err := janusv1beta1.NewSystemServiceClient(conn).Version(ctx, &emptypb.Empty{})
	if err != nil {
		return nil, errors.New(status.Convert(err).Message())
	}
	info := &NodeInfo{Version: v.GetVersion(), Schematic: v.GetSchematicId(), SecureBoot: SecureBootName(v.GetSecureBoot()), SettingsUsed: settingscompat.Unflatten(v.GetSettingsUsed())}
	if info.Schematic == "" {
		info.Schematic = schematic.DefaultID()
	}
	if in := v.GetInactiveSlot(); in != nil {
		info.InactiveVersion, info.InactiveError = in.GetVersion(), in.GetError()
	}
	for _, e := range v.GetExtensions() {
		info.Extensions = append(info.Extensions, e.GetName())
	}
	sc := NodeSchematic(v)
	info.HAProxy, info.Kernel, info.CPUMitigations = sc.HAProxyBranch(), sc.KernelTrack(), sc.Customization.CPUMitigations
	if cpu, err := janusv1beta1.NewSystemServiceClient(conn).CPUInfo(ctx, &emptypb.Empty{}); err == nil {
		info.CPU = cpufeatures.Check(v.GetArch(), cpu.GetFlags())
	}
	return info, nil
}

// NetworkConfig is node's network configuration as it keeps it.
func NetworkConfig(ctx context.Context, node *store.Node) (*janusv1beta1.NetworkConfig, error) {
	conn, err := dialNode(node)
	if err != nil {
		return nil, err
	}
	resp, err := janusv1beta1.NewNetworkServiceClient(conn).NetworkConfigGet(ctx, &emptypb.Empty{})
	if err != nil {
		return nil, errors.New(status.Convert(err).Message())
	}
	return resp.GetConfig(), nil
}

// NetworkStatus is node's network as it is: interfaces and addresses.
func NetworkStatus(ctx context.Context, node *store.Node) (*janusv1beta1.NetworkStatusResponse, error) {
	conn, err := dialNode(node)
	if err != nil {
		return nil, err
	}
	resp, err := janusv1beta1.NewNetworkServiceClient(conn).NetworkStatus(ctx, &emptypb.Empty{})
	if err != nil {
		return nil, errors.New(status.Convert(err).Message())
	}
	return resp, nil
}

// Bundle is where a node fetches an update from.
type Bundle struct {
	Version   string
	Schematic string
	BaseURL   string // the directory rootfs.squashfs, rootfs.verity, uki-*.efi are in
	SHA256    string // rootfs.squashfs's
}

// ResolveBundle finds version's update bundle built from schematic sc -
// GitHub's release for the default schematic, the image factory's build
// otherwise (State "building" in the error: ask again later).
func ResolveBundle(ctx context.Context, version string, sc *schematic.Schematic) (*Bundle, string, error) {
	img, err := ResolveVMImage(ctx, version, sc, "rootfs.squashfs")
	if err != nil {
		return nil, "", err
	}
	if img.State != "ready" {
		msg := img.Message
		if msg == "" {
			msg = "the update bundle is " + img.State
		}
		return nil, img.State, errors.New(msg)
	}
	base := strings.TrimSuffix(img.URL, "/rootfs.squashfs")
	if base == img.URL {
		return nil, "", fmt.Errorf("unexpected bundle URL %s", img.URL)
	}
	return &Bundle{Version: img.Version, Schematic: img.Schematic, BaseURL: base, SHA256: img.SHA256}, "ready", nil
}
