package rbac

import "slices"

// Domains: what an RPC is about, so a permission can be narrowed to some
// of them - a token that may run HAProxy only (the Controller's scoped
// tokens and grants, enforced by the Controller on every call it relays
// and by the node on the domains the Controller's certificate names).
// Every RPC is in exactly one; DomainObserve - reading a node's state -
// comes with every permission, as far as its role reaches.
const (
	DomainObserve  = "observe"
	DomainHAProxy  = "haproxy"
	DomainServices = "services" // services, reboots, their logs
	DomainNetwork  = "network"  // network, firewall, VRRP, BGP, Consul
	DomainSystem   = "system"   // updates, access, files, capture, exporters, reset
)

// NodeDomains are the domains a permission may name for a node's RPCs.
var NodeDomains = []string{DomainHAProxy, DomainServices, DomainNetwork, DomainSystem}

// Domain is each RPC's domain ("Service/Method", as Allowing names them).
var Domain = map[string]string{
	"SystemService/Version":                     DomainObserve,
	"SystemService/Hostname":                    DomainObserve,
	"SystemService/Reboot":                      DomainServices,
	"SystemService/Shutdown":                    DomainServices,
	"SystemService/Restart":                     DomainServices,
	"SystemService/Reset":                       DomainSystem,
	"SystemService/ApplyConfiguration":          DomainSystem,
	"SystemService/Events":                      DomainObserve,
	"SystemService/Dmesg":                       DomainSystem,
	"SystemService/Logs":                        DomainServices,
	"SystemService/LogBoots":                    DomainObserve,
	"SystemService/Audit":                       DomainSystem,
	"SystemService/LogForwardingGet":            DomainObserve,
	"SystemService/LogForwardingSet":            DomainSystem,
	"SystemService/LogForwardingTest":           DomainSystem,
	"SystemService/Stats":                       DomainObserve,
	"SystemService/SystemStat":                  DomainObserve,
	"SystemService/Memory":                      DomainObserve,
	"SystemService/CPUInfo":                     DomainObserve,
	"SystemService/LoadAvg":                     DomainObserve,
	"SystemService/DiskStats":                   DomainObserve,
	"SystemService/DiskUsage":                   DomainSystem,
	"SystemService/NetworkDeviceStats":          DomainObserve,
	"SystemService/Netstat":                     DomainObserve,
	"SystemService/ClientList":                  DomainObserve,
	"SystemService/Mounts":                      DomainObserve,
	"SystemService/Processes":                   DomainObserve,
	"SystemService/ServiceList":                 DomainObserve,
	"SystemService/ServiceStart":                DomainServices,
	"SystemService/ServiceStop":                 DomainServices,
	"SystemService/ServiceRestart":              DomainServices,
	"SystemService/List":                        DomainSystem,
	"SystemService/Read":                        DomainSystem,
	"SystemService/Copy":                        DomainSystem,
	"SystemService/PacketCapture":               DomainSystem,
	"SystemService/Probe":                       DomainNetwork,
	"SystemService/MetaWrite":                   DomainSystem,
	"SystemService/MetaDelete":                  DomainSystem,
	"SystemService/GenerateClientConfiguration": DomainSystem,
	"SystemService/CertificateRequest":          DomainSystem,
	"SystemService/StateExport":                 DomainSystem,
	"SystemService/StateImport":                 DomainSystem,
	"SystemService/StateExportGrant":            DomainSystem,
	"SystemService/StateImportFrom":             DomainSystem,
	"SystemService/MetricsConfigGet":            DomainObserve,
	"SystemService/MetricsConfigSet":            DomainSystem,
	"SystemService/ConsoleBudgetGet":            DomainObserve,
	"SystemService/ConsoleBudgetSet":            DomainSystem,
	"SystemService/NodeExporterConfigGet":       DomainObserve,
	"SystemService/NodeExporterConfigSet":       DomainSystem,
	"SystemService/SysctlList":                  DomainObserve,
	"SystemService/SysctlApply":                 DomainSystem,
	"SystemService/SysctlConfirm":               DomainSystem,
	"SystemService/SysctlCancel":                DomainSystem,
	"SystemService/SysctlHistory":               DomainObserve,

	"LifecycleService/Install":           DomainSystem,
	"LifecycleService/Upgrade":           DomainSystem,
	"LifecycleService/Rollback":          DomainSystem,
	"LifecycleService/UploadReleaseFile": DomainSystem,

	"AccessService/TrustGet":      DomainObserve,
	"AccessService/TrustSet":      DomainSystem,
	"AccessService/TrustReset":    DomainSystem,
	"AccessService/LocalCARotate": DomainSystem,

	// HAProxy's state is everyone's to read; its configuration - files,
	// maps, certificates, Let's Encrypt - is the haproxy domain's.
	"HAProxyService/Stats":                  DomainObserve,
	"HAProxyService/ShowInfo":               DomainObserve,
	"HAProxyService/BackendList":            DomainObserve,
	"HAProxyService/GetConfig":              DomainHAProxy,
	"HAProxyService/ApplyConfig":            DomainHAProxy,
	"HAProxyService/ValidateConfig":         DomainHAProxy,
	"HAProxyService/ConfigHistory":          DomainHAProxy,
	"HAProxyService/ConfigVersion":          DomainHAProxy,
	"HAProxyService/Reload":                 DomainHAProxy,
	"HAProxyService/ServerSetState":         DomainHAProxy,
	"HAProxyService/MapList":                DomainHAProxy,
	"HAProxyService/MapGet":                 DomainHAProxy,
	"HAProxyService/MapUpdate":              DomainHAProxy,
	"HAProxyService/ACLUpdate":              DomainHAProxy,
	"HAProxyService/CertificateList":        DomainHAProxy,
	"HAProxyService/CertificateUpload":      DomainHAProxy,
	"HAProxyService/CertificateDelete":      DomainHAProxy,
	"HAProxyService/FileList":               DomainHAProxy,
	"HAProxyService/FileGet":                DomainHAProxy,
	"HAProxyService/FilePut":                DomainHAProxy,
	"HAProxyService/FileDelete":             DomainHAProxy,
	"HAProxyService/ACMEStatus":             DomainHAProxy,
	"HAProxyService/ACMEGetConfig":          DomainHAProxy,
	"HAProxyService/ACMEApplyConfig":        DomainHAProxy,
	"HAProxyService/WAFStatus":              DomainHAProxy,
	"HAProxyService/WAFGetPolicy":           DomainHAProxy,
	"HAProxyService/WAFApplyPolicy":         DomainHAProxy,
	"HAProxyService/WAFMatches":             DomainHAProxy,
	"HAProxyService/ACMERenew":              DomainHAProxy,
	"HAProxyService/ACMECheckPath":          DomainHAProxy,
	"HAProxyService/ACMECertificateRequest": DomainHAProxy,
	"HAProxyService/ACMEInstallCertificate": DomainHAProxy,
	"HAProxyService/MapLookup":              DomainHAProxy,
	"HAProxyService/ACLLookup":              DomainHAProxy,
	"HAProxyService/TableList":              DomainHAProxy,
	"HAProxyService/TableShow":              DomainHAProxy,
	"HAProxyService/TableClear":             DomainHAProxy,
	"HAProxyService/SessionList":            DomainHAProxy,
	"HAProxyService/SessionShutdown":        DomainHAProxy,
	"HAProxyService/ErrorsShow":             DomainHAProxy,

	// The network's state is everyone's; its configuration the network
	// domain's.
	"NetworkService/NetworkStatus":        DomainObserve,
	"NetworkService/BGPStatus":            DomainObserve,
	"NetworkService/VRRPStatus":           DomainObserve,
	"NetworkService/ConsulStatus":         DomainObserve,
	"NetworkService/FirewallList":         DomainObserve,
	"NetworkService/BGPApplyConfig":       DomainNetwork,
	"NetworkService/BGPGetConfig":         DomainNetwork,
	"NetworkService/VRRPApplyConfig":      DomainNetwork,
	"NetworkService/VRRPGetConfig":        DomainNetwork,
	"NetworkService/ConsulApplyConfig":    DomainNetwork,
	"NetworkService/ConsulGetConfig":      DomainNetwork,
	"NetworkService/ConsulManagedGet":     DomainNetwork,
	"NetworkService/ConsulManagedSet":     DomainNetwork,
	"NetworkService/FirewallApplyRuleset": DomainNetwork,
	"NetworkService/FirewallGetRuleset":   DomainNetwork,
	"NetworkService/FirewallConfirm":      DomainNetwork,
	"NetworkService/FirewallSets":         DomainNetwork,
	"NetworkService/FirewallSetUpdate":    DomainNetwork,

	// The security extension is the firewall's neighbour. A domain of its
	// own waits for the day a Controller can tell which domains a node's
	// release knows: a node refuses a caller that names one it doesn't.
	"SecurityService/SecurityStatus":            DomainObserve,
	"SecurityService/SecurityGetPolicy":         DomainObserve,
	"SecurityService/SecurityApplyPolicy":       DomainNetwork,
	"SecurityService/SecurityConfirm":           DomainNetwork,
	"SecurityService/SecurityDecisions":         DomainObserve,
	"SecurityService/SecurityDecide":            DomainNetwork,
	"SecurityService/SecurityRevoke":            DomainNetwork,
	"SecurityService/SecurityExplain":           DomainObserve,
	"SecurityService/SecurityReport":            DomainNetwork,
	"SecurityService/SecurityListRefresh":       DomainNetwork,
	"SecurityService/SecurityListPut":           DomainNetwork,
	"SecurityService/SecurityFingerprints":      DomainObserve,
	"SecurityService/SecurityFingerprintDecide": DomainNetwork,
	"NetworkService/NetworkConfigGet":           DomainNetwork,
	// Other hosts' addresses and MACs on the node's links: the network
	// domain's, like the configuration.
	"NetworkService/NeighborList":         DomainNetwork,
	"NetworkService/NetworkConfigApply":   DomainNetwork,
	"NetworkService/NetworkConfigConfirm": DomainNetwork,

	// A cluster's composition is how the node is set up: the system
	// domain's, as the fleet trust is; seeing it is everyone's.
	"ClusterService/ClusterGet":          DomainObserve,
	"ClusterService/ClusterStatus":       DomainObserve,
	"ClusterService/ClusterSet":          DomainSystem,
	"ClusterService/ClusterLeave":        DomainSystem,
	"ClusterService/ClusterRelease":      DomainSystem,
	"ClusterService/ClusterDrain":        DomainSystem,
	"ClusterService/ClusterUndrain":      DomainSystem,
	"ClusterService/ClusterPull":         DomainSystem,
	"ClusterService/ClusterExport":       DomainSystem,
	"ClusterService/ClusterFlows":        DomainSystem,
	"ClusterService/ClusterHandoff":      DomainSystem,
	"ClusterService/TLSTicketKeysRotate": DomainSystem,

	// The node given a fleet, as TrustSet does.
	"PairingService/Pair":   DomainSystem,
	"PairingService/Rescue": DomainSystem,
}

// DomainOf is method's domain ("Service/Method" or its full name):
// DomainSystem, the widest, for one nobody placed - never silently open.
func DomainOf(method string) string {
	if d, ok := Domain[trim(method)]; ok {
		return d
	}
	return DomainSystem
}

// InDomains reports whether method may be called with permission over
// domains - every domain when there's none named; observing always.
func InDomains(method string, domains []string) bool {
	if len(domains) == 0 {
		return true
	}
	d := DomainOf(method)
	return d == DomainObserve || slices.Contains(domains, d)
}

func trim(method string) string {
	const prefix = "/janus.v1beta1."
	if len(method) > len(prefix) && method[:len(prefix)] == prefix {
		return method[len(prefix):]
	}
	return method
}
