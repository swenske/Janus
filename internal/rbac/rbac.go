// Package rbac is which role may call which RPC on a node: janusd
// enforces it (internal/api/authz.go), the Controller reads it to show a
// page only what its account may do.
//
// Three roles. RoleReader is scoped to observability/status only.
// Notably NOT reader-accessible: List/Read/Copy/Dmesg/Logs/DiskUsage/
// PacketCapture - these don't mutate anything, but they can expose
// sensitive file contents or traffic, which is a different risk than
// "can this identity see a metric." RoleOperator runs what's set up:
// HAProxy's configuration and runtime state (maps, ACLs, certificates,
// files, ACME, servers' state), services and their logs, reboots - not
// how the node is set up (network, firewall, VRRP/BGP/Consul, upgrades,
// reset, its files, packet capture, credentials). RoleAdmin: everything.
package rbac

import (
	"slices"
	"strings"

	"github.com/swenske/Janus/internal/apicompat"
	"github.com/swenske/Janus/internal/pki"
)

var (
	adminOnly = []string{pki.RoleAdmin}
	operators = []string{pki.RoleAdmin, pki.RoleOperator}
	readers   = []string{pki.RoleAdmin, pki.RoleOperator, pki.RoleReader}
)

// Required is the roles that may call each RPC (its full method name).
// Fail closed: an RPC missing here is admin-only (RolesFor).
var Required = map[string][]string{
	// SystemService
	"/janus.v1beta1.SystemService/Version":                     readers,
	"/janus.v1beta1.SystemService/Hostname":                    readers,
	"/janus.v1beta1.SystemService/Reboot":                      operators,
	"/janus.v1beta1.SystemService/Shutdown":                    operators,
	"/janus.v1beta1.SystemService/Restart":                     operators,
	"/janus.v1beta1.SystemService/Reset":                       adminOnly,
	"/janus.v1beta1.SystemService/ApplyConfiguration":          adminOnly,
	"/janus.v1beta1.SystemService/Events":                      readers,
	"/janus.v1beta1.SystemService/Dmesg":                       adminOnly, // kernel log can leak boot secrets/paths
	"/janus.v1beta1.SystemService/Logs":                        operators, // service logs can leak request data: not readers
	"/janus.v1beta1.SystemService/LogBoots":                    readers,   // boots and sizes, no log line
	"/janus.v1beta1.SystemService/Audit":                       adminOnly, // who did what, from where
	"/janus.v1beta1.SystemService/LogForwardingGet":            readers,   // secrets come back empty
	"/janus.v1beta1.SystemService/LogForwardingSet":            adminOnly,
	"/janus.v1beta1.SystemService/LogForwardingTest":           adminOnly, // connects where it's told, with the saved secrets
	"/janus.v1beta1.SystemService/Stats":                       readers,
	"/janus.v1beta1.SystemService/SystemStat":                  readers,
	"/janus.v1beta1.SystemService/Memory":                      readers,
	"/janus.v1beta1.SystemService/CPUInfo":                     readers,
	"/janus.v1beta1.SystemService/LoadAvg":                     readers,
	"/janus.v1beta1.SystemService/DiskStats":                   readers,
	"/janus.v1beta1.SystemService/DiskUsage":                   adminOnly, // walks arbitrary paths
	"/janus.v1beta1.SystemService/NetworkDeviceStats":          readers,
	"/janus.v1beta1.SystemService/Netstat":                     readers,
	"/janus.v1beta1.SystemService/ClientList":                  readers, // the others' names: admins only
	"/janus.v1beta1.SystemService/Mounts":                      readers,
	"/janus.v1beta1.SystemService/Processes":                   readers,
	"/janus.v1beta1.SystemService/ServiceList":                 readers,
	"/janus.v1beta1.SystemService/ServiceStart":                operators,
	"/janus.v1beta1.SystemService/ServiceStop":                 operators,
	"/janus.v1beta1.SystemService/ServiceRestart":              operators,
	"/janus.v1beta1.SystemService/List":                        adminOnly, // filesystem access
	"/janus.v1beta1.SystemService/Read":                        adminOnly, // can read secrets/keys
	"/janus.v1beta1.SystemService/Copy":                        adminOnly, // can read secrets/keys
	"/janus.v1beta1.SystemService/PacketCapture":               adminOnly, // can capture unencrypted traffic
	"/janus.v1beta1.SystemService/Probe":                       operators, // connects where it's told - as a backend an operator configures does
	"/janus.v1beta1.SystemService/MetaWrite":                   adminOnly,
	"/janus.v1beta1.SystemService/MetaDelete":                  adminOnly,
	"/janus.v1beta1.SystemService/GenerateClientConfiguration": adminOnly,      // issuing credentials is itself a privileged operation
	"/janus.v1beta1.SystemService/CertificateRequest":          adminOnly,      // a new key the node will present as its own
	"/janus.v1beta1.SystemService/StateExport":                 stateExporters, // serves the node's private keys - never through the Controller (system_state.go)
	"/janus.v1beta1.SystemService/StateImport":                 adminOnly,      // replaces the node's configuration, its identity even
	"/janus.v1beta1.SystemService/StateExportGrant":            adminOnly,      // lets another node pull the state, keys included
	"/janus.v1beta1.SystemService/StateImportFrom":             adminOnly,      // as StateImport
	"/janus.v1beta1.SystemService/MetricsConfigGet":            readers,
	"/janus.v1beta1.SystemService/MetricsConfigSet":            adminOnly,
	"/janus.v1beta1.SystemService/ConsoleBudgetGet":            readers,
	"/janus.v1beta1.SystemService/ConsoleBudgetSet":            adminOnly,
	"/janus.v1beta1.SystemService/NodeExporterConfigGet":       readers,
	"/janus.v1beta1.SystemService/NodeExporterConfigSet":       adminOnly,
	"/janus.v1beta1.SystemService/SysctlList":                  readers,
	"/janus.v1beta1.SystemService/SysctlApply":                 adminOnly, // kernel parameters, node-wide
	"/janus.v1beta1.SystemService/SysctlConfirm":               adminOnly,
	"/janus.v1beta1.SystemService/SysctlCancel":                adminOnly,
	"/janus.v1beta1.SystemService/SysctlHistory":               readers,

	// LifecycleService - installing/upgrading/rolling back the machine
	// is always privileged, no reader carve-out.
	"/janus.v1beta1.LifecycleService/Install":           adminOnly,
	"/janus.v1beta1.LifecycleService/Upgrade":           adminOnly,
	"/janus.v1beta1.LifecycleService/Rollback":          adminOnly,
	"/janus.v1beta1.LifecycleService/UploadReleaseFile": adminOnly, // writes to persistent STATE storage, same trust level as Upgrade itself

	// AccessService - a fleet's trust decides who else gets in: admin,
	// and TrustReset only through the node's own CA (access.go).
	"/janus.v1beta1.AccessService/TrustGet":      readers,
	"/janus.v1beta1.AccessService/TrustSet":      adminOnly,
	"/janus.v1beta1.AccessService/TrustReset":    adminOnly,
	"/janus.v1beta1.AccessService/LocalCARotate": adminOnly,

	// HAProxyService
	"/janus.v1beta1.HAProxyService/GetConfig":              readers,
	"/janus.v1beta1.HAProxyService/ApplyConfig":            operators,
	"/janus.v1beta1.HAProxyService/ValidateConfig":         operators, // runs `haproxy -c` on the caller's input - an operator's to apply, not a reader's
	"/janus.v1beta1.HAProxyService/ConfigHistory":          readers,   // masked like GetConfig
	"/janus.v1beta1.HAProxyService/ConfigVersion":          readers,   // masked like GetConfig
	"/janus.v1beta1.HAProxyService/Reload":                 operators,
	"/janus.v1beta1.HAProxyService/Stats":                  readers,
	"/janus.v1beta1.HAProxyService/ShowInfo":               readers,
	"/janus.v1beta1.HAProxyService/BackendList":            readers,
	"/janus.v1beta1.HAProxyService/ServerSetState":         operators,
	"/janus.v1beta1.HAProxyService/MapList":                readers,
	"/janus.v1beta1.HAProxyService/MapGet":                 readers,
	"/janus.v1beta1.HAProxyService/MapUpdate":              operators,
	"/janus.v1beta1.HAProxyService/ACLUpdate":              operators,
	"/janus.v1beta1.HAProxyService/CertificateList":        readers, // names/expiry only, not key material
	"/janus.v1beta1.HAProxyService/CertificateUpload":      operators,
	"/janus.v1beta1.HAProxyService/CertificateDelete":      operators,
	"/janus.v1beta1.HAProxyService/FileList":               readers,
	"/janus.v1beta1.HAProxyService/FileGet":                readers, // private keys are never read back
	"/janus.v1beta1.HAProxyService/FilePut":                operators,
	"/janus.v1beta1.HAProxyService/FileDelete":             operators,
	"/janus.v1beta1.HAProxyService/ACMEStatus":             readers,
	"/janus.v1beta1.HAProxyService/ACMEGetConfig":          readers, // secrets come back empty
	"/janus.v1beta1.HAProxyService/ACMEApplyConfig":        operators,
	"/janus.v1beta1.HAProxyService/WAFStatus":              readers,
	"/janus.v1beta1.HAProxyService/WAFGetPolicy":           readers, // a policy holds no secret
	"/janus.v1beta1.HAProxyService/WAFApplyPolicy":         operators,
	"/janus.v1beta1.HAProxyService/WAFMatches":             operators, // what clients sent is in them, as in a service's log
	"/janus.v1beta1.HAProxyService/ACMERenew":              operators,
	"/janus.v1beta1.HAProxyService/ACMECheckPath":          operators, // reaches out to the CA
	"/janus.v1beta1.HAProxyService/ACMECertificateRequest": operators, // a new key, kept on the node
	"/janus.v1beta1.HAProxyService/ACMEInstallCertificate": operators,
	"/janus.v1beta1.HAProxyService/MapLookup":              readers,
	"/janus.v1beta1.HAProxyService/ACLLookup":              readers,
	"/janus.v1beta1.HAProxyService/TableList":              readers,
	"/janus.v1beta1.HAProxyService/TableShow":              readers, // clients' addresses and counters, as Netstat shows connections
	"/janus.v1beta1.HAProxyService/TableClear":             operators,
	"/janus.v1beta1.HAProxyService/SessionList":            readers,
	"/janus.v1beta1.HAProxyService/SessionShutdown":        operators,
	"/janus.v1beta1.HAProxyService/ErrorsShow":             operators, // requests' raw bytes, as Logs: not readers

	// NetworkService
	"/janus.v1beta1.NetworkService/BGPStatus":            readers,
	"/janus.v1beta1.NetworkService/BGPApplyConfig":       adminOnly,
	"/janus.v1beta1.NetworkService/BGPGetConfig":         operators, // the configuration may hold session passwords (TCP MD5)
	"/janus.v1beta1.NetworkService/VRRPStatus":           readers,
	"/janus.v1beta1.NetworkService/VRRPApplyConfig":      adminOnly,
	"/janus.v1beta1.NetworkService/VRRPGetConfig":        operators, // the configuration may hold auth_pass
	"/janus.v1beta1.NetworkService/ConsulStatus":         readers,
	"/janus.v1beta1.NetworkService/ConsulApplyConfig":    adminOnly,
	"/janus.v1beta1.NetworkService/ConsulGetConfig":      adminOnly, // the configuration may hold the gossip key and ACL tokens
	"/janus.v1beta1.NetworkService/ConsulManagedGet":     readers,   // its secrets are left out
	"/janus.v1beta1.NetworkService/ConsulManagedSet":     adminOnly,
	"/janus.v1beta1.NetworkService/FirewallList":         readers,
	"/janus.v1beta1.NetworkService/FirewallApplyRuleset": adminOnly,
	"/janus.v1beta1.NetworkService/FirewallGetRuleset":   readers,
	"/janus.v1beta1.NetworkService/FirewallConfirm":      adminOnly,
	"/janus.v1beta1.NetworkService/FirewallSets":         readers,
	"/janus.v1beta1.NetworkService/FirewallSetUpdate":    adminOnly,

	// The security extension: who is refused is read by everyone, decided
	// by operators; the policy - what the node does by itself, and from
	// which lists - is an admin's.
	"/janus.v1beta1.SecurityService/SecurityStatus":            readers,
	"/janus.v1beta1.SecurityService/SecurityGetPolicy":         readers, // its sources' credentials are masked
	"/janus.v1beta1.SecurityService/SecurityApplyPolicy":       adminOnly,
	"/janus.v1beta1.SecurityService/SecurityConfirm":           adminOnly,
	"/janus.v1beta1.SecurityService/SecurityDecisions":         readers,
	"/janus.v1beta1.SecurityService/SecurityDecide":            operators,
	"/janus.v1beta1.SecurityService/SecurityRevoke":            operators,
	"/janus.v1beta1.SecurityService/SecurityExplain":           readers,
	"/janus.v1beta1.SecurityService/SecurityReport":            operators,
	"/janus.v1beta1.SecurityService/SecurityListRefresh":       operators,
	"/janus.v1beta1.SecurityService/SecurityListPut":           operators,
	"/janus.v1beta1.SecurityService/SecurityFingerprints":      readers,
	"/janus.v1beta1.SecurityService/SecurityFingerprintDecide": operators,
	"/janus.v1beta1.NetworkService/NetworkConfigGet":           readers, // no secrets in it
	"/janus.v1beta1.NetworkService/NetworkConfigApply":         adminOnly,
	"/janus.v1beta1.NetworkService/NetworkConfigConfirm":       adminOnly,
	"/janus.v1beta1.NetworkService/NetworkStatus":              readers,
	"/janus.v1beta1.NetworkService/NeighborList":               readers,

	// ClusterService - the composition is the orchestrator's to set;
	// ClusterExport takes no role at all: a member certificate of this
	// node's cluster opens it (authz.go), nothing else does.
	"/janus.v1beta1.ClusterService/ClusterGet":          readers,
	"/janus.v1beta1.ClusterService/ClusterSet":          adminOnly,
	"/janus.v1beta1.ClusterService/ClusterLeave":        adminOnly,
	"/janus.v1beta1.ClusterService/ClusterRelease":      adminOnly,
	"/janus.v1beta1.ClusterService/ClusterStatus":       readers,
	"/janus.v1beta1.ClusterService/ClusterDrain":        adminOnly,
	"/janus.v1beta1.ClusterService/ClusterUndrain":      adminOnly,
	"/janus.v1beta1.ClusterService/ClusterPull":         adminOnly, // brings another member's secrets onto this node
	"/janus.v1beta1.ClusterService/ClusterExport":       clusterMembers,
	"/janus.v1beta1.ClusterService/ClusterFlows":        clusterMembers, // a member's connections, for the others' handoff
	"/janus.v1beta1.ClusterService/ClusterHandoff":      adminOnly,      // copies another member's packets to it
	"/janus.v1beta1.ClusterService/TLSTicketKeysRotate": adminOnly,

	// The pairing window (internal/pairing) takes no certificate at all:
	// its own port, its own server, the code's secret checked by the
	// call. On the API's port it's never served - this pseudo-role,
	// which no certificate carries, keeps it shut there too.
	"/janus.v1beta1.PairingService/Pair":   pairingCode,
	"/janus.v1beta1.PairingService/Rescue": pairingCode,
}

// pairingCode is the pairing window's pseudo-role: never in a
// certificate - the window's own server answers Pair, checking the code.
var pairingCode = []string{"janus:pairing"}

// RoleClusterMember is the pseudo-role of a cluster member's certificate
// (pki.RoleClusterMember): the only one ClusterExport takes - checked
// against this node's own cluster by authz.go, never granted to a user.
var clusterMembers = []string{pki.RoleClusterMember}

// stateExporters: an admin, or a new node's state transfer certificate
// (pki.RoleStateTransfer) - which this node's own CA signed, for one
// export, and which opens nothing else (checked by authz.go).
var stateExporters = []string{pki.RoleAdmin, pki.RoleStateTransfer}

// RolesFor is the roles that may call fullMethod - admin only for an RPC
// nobody classified, never silently open to readers. Either name of a
// call counts (apicompat.Canonical).
func RolesFor(fullMethod string) []string {
	if required, ok := Required[apicompat.Canonical(fullMethod)]; ok {
		return required
	}
	return adminOnly
}

// Allowed reports whether one of roles may call fullMethod.
func Allowed(fullMethod string, roles []string) bool {
	return slices.ContainsFunc(roles, func(r string) bool { return slices.Contains(RolesFor(fullMethod), r) })
}

// Allowing is the RPCs one of roles may call, as "Service/Method" - what
// the Controller hands a node's page.
func Allowing(roles []string) []string {
	var out []string
	for m := range Required {
		if Allowed(m, roles) {
			out = append(out, strings.TrimPrefix(m, "/janus.v1beta1."))
		}
	}
	slices.Sort(out)
	return out
}
