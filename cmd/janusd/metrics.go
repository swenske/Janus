package main

import (
	"bufio"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/swenske/Janus/internal/acme"
	"github.com/swenske/Janus/internal/api"
	"github.com/swenske/Janus/internal/bgp"
	"github.com/swenske/Janus/internal/bootcommit"
	"github.com/swenske/Janus/internal/boottime"
	"github.com/swenske/Janus/internal/cluster"
	"github.com/swenske/Janus/internal/consolelimit"
	"github.com/swenske/Janus/internal/cpufeatures"
	"github.com/swenske/Janus/internal/exporter"
	"github.com/swenske/Janus/internal/extensions"
	"github.com/swenske/Janus/internal/firewall"
	"github.com/swenske/Janus/internal/haproxy"
	"github.com/swenske/Janus/internal/kmsgwatch"
	"github.com/swenske/Janus/internal/logship"
	"github.com/swenske/Janus/internal/logvol"
	"github.com/swenske/Janus/internal/netmgr"
	"github.com/swenske/Janus/internal/pki"
	"github.com/swenske/Janus/internal/security"
	"github.com/swenske/Janus/internal/timesync"
	"github.com/swenske/Janus/internal/vrrp"
	"github.com/swenske/Janus/internal/waf"
)

// metricsSources is what the node's exporter reads at scrape time.
type metricsSources struct {
	version    string
	started    time.Time
	ca         func() *pki.CA // the node's own CA, now
	serverCert *pki.ServerCert
	haproxy    *haproxy.Manager
	ext        *extensions.Manager
	net        *netmgr.Manager
	time       *timesync.Service
	kmsg       *kmsgwatch.Counts
	firewall   *firewall.Manager
	guard      *security.Manager // the security extension; nil without it
	waf        *waf.Manager      // the waf extension; nil without it
	vrrp       *vrrp.Manager
	bgp        *bgp.Manager
	acme       *acme.Manager
	cluster    *cluster.Store
	console    *consolelimit.Budget
	statePath  string         // STATE's mount point, for its filesystem's error count
	logVol     *logvol.Volume // the LOGS partition, nil without one
	ship       *logship.Shipper
	boot       *boottime.Times // this boot's timing, on a node

	certsMu      sync.Mutex
	certsAt      time.Time
	certsCache   []haproxy.CertInfo
	certsCacheOK bool
}

// haproxyCertTTL bounds how often a scrape asks HAProxy for its
// certificates - one stats socket command per certificate.
const haproxyCertTTL = time.Minute

func (m *metricsSources) collectors() []exporter.Collector {
	return []exporter.Collector{m.node, m.certificates, m.haproxyMetrics, m.services, m.network, m.firewallMetrics, m.guardMetrics, m.wafMetrics, m.vrrpMetrics, m.bgpMetrics, m.acmeMetrics, m.clusterMetrics, m.security, m.apiRequests, m.logshipMetrics, m.consoleMetrics}
}

func gauge(name, help string, samples ...exporter.Sample) exporter.Family {
	return exporter.Family{Name: name, Help: help, Type: exporter.Gauge, Samples: samples}
}

func counter(name, help string, samples ...exporter.Sample) exporter.Family {
	return exporter.Family{Name: name, Help: help, Type: exporter.Counter, Samples: samples}
}

func sample(v float64, labels ...string) exporter.Sample {
	return exporter.Sample{Labels: exporter.L(labels...), Value: v}
}

// clusterMetrics: the node's cluster (internal/cluster) and HAProxy's
// peers - nothing on a node that is in none.
func (m *metricsSources) clusterMetrics() []exporter.Family {
	if m.cluster == nil || m.haproxy == nil {
		return nil
	}
	mb := m.cluster.Membership()
	if mb == nil {
		return nil
	}
	fams := []exporter.Family{gauge("janus_cluster_info", "Always 1: the cluster the node is a member of, and its member name.", sample(1, "cluster_id", mb.ID, "cluster_name", mb.Name, "member", mb.Member))}
	section, err := m.haproxy.ShowPeersSettled(cluster.Section)
	if err != nil {
		return fams
	}
	peers := section.Peers
	var up, synced []exporter.Sample
	for _, p := range peers {
		if p.Local {
			continue
		}
		up = append(up, sample(exporter.Bool(p.Up()), "peer", p.Name))
		for _, t := range p.Tables {
			synced = append(synced, sample(exporter.Bool(t.Synced()), "peer", p.Name, "table", t.Name))
		}
	}
	return append(fams,
		gauge("janus_cluster_peer_up", "1 while HAProxy's connection to the peer is established: the stick tables replicate.", up...),
		gauge("janus_cluster_peer_table_synced", "1 while the peer keeps up with this node's updates to the stick table: all acknowledged, or under traffic, within two seconds, every one made before.", synced...),
	)
}

func (m *metricsSources) node() []exporter.Family {
	schematic := api.CurrentSchematic()
	fams := []exporter.Family{
		gauge("janus_build_info", "The Janus release the node runs, and its image schematic (docs/image-factory.md).",
			sample(1, "version", m.version, "go_version", runtime.Version(), "arch", runtime.GOARCH, "schematic", schematic)),
		gauge("janus_boot_info", "The A/B slot the node booted from, and its kernel.",
			sample(1, "slot", api.CurrentActiveSlot(), "kernel", api.KernelVersion())),
		gauge("janus_daemon_start_time_seconds", "When janusd started, as a Unix timestamp - it changes when janusd restarts.",
			sample(float64(m.started.Unix()))),
	}
	var exts []exporter.Sample
	if m.ext != nil {
		for _, man := range m.ext.Manifests() {
			exts = append(exts, sample(1, "extension", man.Name, "version", man.Version))
		}
	}
	fams = append(fams, gauge("janus_extension_info", "The optional extensions built into the node's image.", exts...))
	var comps []exporter.Sample
	if info := api.ImageInfo(); info != nil {
		pinned := func(b bool) string { return strconv.FormatBool(b) }
		comps = append(comps,
			sample(1, "component", "haproxy", "variant", info.HAProxy.Variant, "version", info.HAProxy.Version, "pinned", pinned(info.HAProxy.Pinned)),
			sample(1, "component", "kernel", "variant", info.Kernel.Variant, "version", info.Kernel.Version, "pinned", pinned(info.Kernel.Pinned)))
	}
	fams = append(fams, gauge("janus_component_info", "The HAProxy branch and kernel track the node's image is built with, and their versions - pinned=\"true\" when its schematic names the variant, else it follows each release's default.", comps...))
	if m.boot != nil {
		var stages []exporter.Sample
		for _, st := range m.boot.Stages() {
			stages = append(stages, sample(st.Seconds, "stage", st.Name))
		}
		fams = append(fams, gauge("janus_boot_stage_seconds", "Seconds after the kernel started at which each stage of this boot completed: kernel (init started), init (janusd started), haproxy (serving), api (listening). The firmware's own time comes before.", stages...))
	}
	var feats []exporter.Sample
	for _, f := range cpufeatures.Check(runtime.GOARCH, api.CPUFlags()) {
		feats = append(feats, sample(exporter.Bool(f.Present), "feature", f.ID))
	}
	fams = append(fams, gauge("janus_cpu_feature", "1 when the processor has every instruction set a faster path of the node's code needs (HAProxy's AWS-LC, Go), 0 when one is missing - feature=\"aes-gcm\" at 0: AES-GCM in software, and HAProxy prefers ChaCha20-Poly1305 (docs/guide/cpu-features.md).", feats...))
	vulns := map[string]float64{"vulnerable": 0, "mitigated": 0, "not_affected": 0, "unknown": 0}
	listed := api.CPUVulnerabilities()
	for _, v := range listed {
		vulns[cpufeatures.VulnerabilityState(v.GetState())]++
	}
	var vulnSamples []exporter.Sample
	if len(listed) > 0 {
		for _, state := range []string{"vulnerable", "mitigated", "not_affected", "unknown"} {
			vulnSamples = append(vulnSamples, sample(vulns[state], "state", state))
		}
	}
	fams = append(fams, gauge("janus_cpu_vulnerabilities", "The processor's known speculative-execution vulnerabilities by what the running kernel does about them (/sys/devices/system/cpu/vulnerabilities): state=\"vulnerable\" counts those left unmitigated - all the processor is affected by on an image whose schematic turns the CPU mitigations off (docs/architecture.md \"CPU mitigations\").", vulnSamples...))
	marker, err := bootcommit.Read()
	pending := err == nil && marker != nil
	fams = append(fams, gauge("janus_upgrade_pending_confirmation", "1 while an upgrade waits for its health confirmation - the node reverts to the previous slot if it doesn't come.",
		sample(exporter.Bool(pending))))
	return fams
}

func (m *metricsSources) certificates() []exporter.Family {
	var samples []exporter.Sample
	if m.ca != nil && m.ca() != nil && m.ca().Cert != nil {
		ca := m.ca().Cert
		samples = append(samples, sample(float64(ca.NotAfter.Unix()), "source", "api", "certificate", "ca", "cn", ca.Subject.CommonName))
	}
	if m.serverCert != nil {
		if t := m.serverCert.NotAfter(); !t.IsZero() {
			samples = append(samples, sample(float64(t.Unix()), "source", "api", "certificate", "server", "cn", ""))
		}
	}
	for _, c := range m.haproxyCerts() {
		t, err := time.Parse(time.RFC3339, c.NotAfter)
		if err != nil {
			continue
		}
		samples = append(samples, sample(float64(t.Unix()), "source", "haproxy", "certificate", c.Name, "cn", commonName(c.Subject)))
	}
	return []exporter.Family{gauge("janus_certificate_expiry_timestamp_seconds",
		"When a certificate expires, as a Unix timestamp: the node API's CA and server certificates, and every certificate HAProxy has loaded.", samples...)}
}

// haproxyCerts returns HAProxy's certificates, cached for haproxyCertTTL.
func (m *metricsSources) haproxyCerts() []haproxy.CertInfo {
	m.certsMu.Lock()
	defer m.certsMu.Unlock()
	if m.certsCacheOK && time.Since(m.certsAt) < haproxyCertTTL {
		return m.certsCache
	}
	certs, err := m.haproxy.CertificateList()
	m.certsAt = time.Now()
	if err != nil {
		m.certsCacheOK = false
		return nil
	}
	m.certsCache, m.certsCacheOK = certs, true
	return certs
}

// commonName pulls CN out of an OpenSSL one-line subject
// ("/O=Example/CN=www.example.com").
func commonName(subject string) string {
	for _, part := range strings.Split(subject, "/") {
		if v, ok := strings.CutPrefix(part, "CN="); ok {
			return v
		}
	}
	return ""
}

func (m *metricsSources) haproxyMetrics() []exporter.Family {
	info, err := m.haproxy.ShowInfo()
	c := m.haproxy.Counters()
	fams := []exporter.Family{
		gauge("janus_haproxy_up", "1 if HAProxy answers on its stats socket. HAProxy's own metrics can't say it's down.", sample(exporter.Bool(err == nil))),
		counter("janus_haproxy_starts_total", "HAProxy processes janusd started, reloads included.", sample(float64(c.Starts.Load()))),
		counter("janus_haproxy_reloads_total", "Seamless HAProxy reloads.", sample(float64(c.Reloads.Load()))),
		counter("janus_haproxy_unexpected_exits_total", "HAProxy processes that exited without being stopped or replaced by a reload.", sample(float64(c.UnexpectedExits.Load()))),
		counter("janus_haproxy_restarts_total", "Times janusd started HAProxy again after it exited on its own.", sample(float64(c.Restarts.Load()))),
		gauge("janus_haproxy_untracked_processes", "HAProxy processes that listen but aren't the one janusd runs - each one also an haproxy.untracked event. It may serve another configuration.", sample(float64(c.UntrackedListening.Load()))),
		counter("janus_haproxy_config_applies_total", "HAProxy configurations applied through the API, by result.",
			sample(float64(c.ApplyAccepted.Load()), "result", "accepted"), sample(float64(c.ApplyRejected.Load()), "result", "rejected")),
	}
	if err == nil {
		fams = append(fams, counter("janus_haproxy_dropped_logs_total", "Log lines the running HAProxy process dropped rather than wait: its stdout (janusd) or a log server couldn't take them at once, or two of its threads wrote to its stdout at the same time. Starts again at 0 with each process.", sample(float64(info.DroppedLogs))))
	}
	if t := c.LastApplyUnix.Load(); t > 0 {
		fams = append(fams, gauge("janus_haproxy_config_last_apply_timestamp_seconds", "When the last HAProxy configuration was applied through the API.", sample(float64(t))))
	}
	return fams
}

var serviceStates = []string{"running", "waiting", "restarting", "stopped"}

func (m *metricsSources) services() []exporter.Family {
	if m.ext == nil {
		return nil
	}
	var states, restarts []exporter.Sample
	for _, id := range m.ext.ServiceIDs() {
		st, err := m.ext.State(id)
		if err != nil {
			continue
		}
		for _, s := range serviceStates {
			states = append(states, sample(exporter.Bool(st.State == s), "service", id, "extension", st.Extension, "state", s))
		}
		restarts = append(restarts, sample(float64(st.Restarts), "service", id, "extension", st.Extension))
	}
	return []exporter.Family{
		gauge("janus_service_state", "The state of each extension service janusd runs: 1 for its current state.", states...),
		counter("janus_service_restarts_total", "Times an extension service exited and was restarted.", restarts...),
	}
}

func (m *metricsSources) network() []exporter.Family {
	var fams []exporter.Family
	if m.time != nil {
		ts := m.time.Status()
		fams = append(fams, gauge("janus_time_synchronized", "1 if janusd's NTP client has set the clock.", sample(exporter.Bool(ts.GetSynchronized()))))
		if ts.GetLastSyncUnix() > 0 {
			fams = append(fams,
				gauge("janus_time_last_sync_timestamp_seconds", "When the clock was last synchronized over NTP.", sample(float64(ts.GetLastSyncUnix()))),
				gauge("janus_time_offset_seconds", "The clock's offset measured at the last NTP synchronization.", sample(float64(ts.GetOffsetNs())/1e9)),
				gauge("janus_time_stratum", "The NTP stratum of the server last synchronized from.", sample(float64(ts.GetStratum()))))
		}
	}
	if m.net != nil {
		pending, revertAt := m.net.Trial()
		fams = append(fams, gauge("janus_network_trial_pending", "1 while a network configuration is on trial: it reverts unless confirmed.", sample(exporter.Bool(pending))))
		if pending {
			fams = append(fams, gauge("janus_network_trial_revert_timestamp_seconds", "When the network configuration on trial reverts unless confirmed.", sample(float64(revertAt.Unix()))))
		}
	}
	return fams
}

func (m *metricsSources) firewallMetrics() []exporter.Family {
	if m.firewall == nil || !firewall.Available() {
		return nil
	}
	_, isDefault, _ := firewall.Saved()
	pending, _ := m.firewall.Trial()
	fams := []exporter.Family{
		gauge("janus_firewall_configured", "1 if the node has a saved firewall ruleset (the nftables extension).", sample(exporter.Bool(!isDefault))),
		gauge("janus_firewall_trial_pending", "1 while a firewall ruleset is on trial: it reverts unless confirmed.", sample(exporter.Bool(pending))),
	}
	if sets, err := m.firewall.Sets(); err == nil {
		var samples []exporter.Sample
		for _, s := range sets {
			samples = append(samples, sample(float64(len(s.Elements)), "family", s.Family, "table", s.Table, "set", s.Name))
		}
		fams = append(fams, gauge("janus_firewall_set_elements", "Elements in each named set of the live firewall ruleset.", samples...))
	}
	return fams
}

var vrrpStates = []string{"MASTER", "BACKUP", "FAULT", "INIT", "STOP"}

// wafMetrics are the waf extension's: its mode, its engine, what it
// matched.
func (m *metricsSources) wafMetrics() []exporter.Family {
	if m.waf == nil || !m.waf.Available() {
		return nil
	}
	st, err := m.waf.Status()
	if err != nil {
		return nil
	}
	mode := map[string]float64{waf.ModeOff: 0, waf.ModeDetect: 1, waf.ModeBlock: 2}[st.Mode]
	fams := []exporter.Family{
		gauge("janus_waf_mode", "The waf extension's mode: 0 off (or no policy), 1 detect (judges and logs, refuses nothing), 2 block.", sample(mode)),
		counter("janus_waf_rule_matches_total", "Rules of the engine that found something in a request, since the node's daemon started.", sample(float64(st.Counts.Matches))),
		counter("janus_waf_requests_total", "Requests whose score reached the policy's threshold, by what became of them: refused (HAProxy answered 403 on the engine's verdict) or detected (detect mode: they went on).",
			sample(float64(st.Counts.Refused), "result", "refused"), sample(float64(st.Counts.Detected), "result", "detected")),
		counter("janus_waf_unjudged_requests_total", "Inspected requests the engine didn't judge - it was down, or answered too late: they went on, or got a 503, as the policy's on_error says. HAProxy's own count, a little under the truth when many threads count at once.",
			sample(float64(st.Counts.Unjudged))),
	}
	if st.Mode != waf.ModeOff {
		// Only where an engine is expected: a node whose policy inspects
		// nothing has none to run, and none to reach.
		fams = append(fams,
			gauge("janus_waf_engine_running", "1 while the engine runs, 0 when a policy inspects requests and it doesn't.", sample(exporter.Bool(st.Service.State == "running"))),
			gauge("janus_waf_engine_reached", "1 while HAProxy reaches the engine, 0 when it doesn't: the inspected requests then go on uninspected, or get a 503, as the policy's on_error says.", sample(exporter.Bool(st.Reached != "down"))))
	}
	return fams
}

// guardMetrics are the security extension's: what it refuses, its lists.
func (m *metricsSources) guardMetrics() []exporter.Family {
	if m.guard == nil || !security.Available() {
		return nil
	}
	st := m.guard.Status()
	mode := map[string]float64{security.ModeOff: 0, security.ModeObserve: 1, security.ModeBlock: 2}[st.Mode]
	var entries, matches, fetched, failing []exporter.Sample
	for _, l := range st.Lists {
		entries = append(entries, sample(float64(l.Guard.Entries), "list", l.List.Name))
		matches = append(matches, sample(float64(l.Hits), "list", l.List.Name))
		if !l.Guard.FetchedAt.IsZero() {
			fetched = append(fetched, sample(float64(l.Guard.FetchedAt.Unix()), "list", l.List.Name))
		}
		failing = append(failing, sample(exporter.Bool(l.Guard.Error != ""), "list", l.List.Name))
	}
	fams := []exporter.Family{
		gauge("janus_security_mode", "The security extension's mode: 0 off, 1 observe (counts, refuses nothing), 2 block.", sample(mode)),
		gauge("janus_security_trial_pending", "1 while a security policy is on trial: it reverts unless confirmed.", sample(exporter.Bool(st.TrialPending))),
		gauge("janus_security_decisions", "Decisions in force: addresses and prefixes blocked, allowed, or that the node would block.", sample(float64(st.Decisions))),
		counter("janus_security_refused_total", "Connections refused since the rules were loaded, by what refused them: a decision, a list, or a rule by country.",
			sample(float64(st.RefusedByDecisions), "by", "decisions"), sample(float64(st.RefusedByLists), "by", "lists"), sample(float64(st.RefusedByCountries), "by", "countries")),
		counter("janus_security_observed_total", "Connections that matched without being refused since the rules were loaded: the module, or the list, only observes.", sample(float64(st.Counters.Observed))),
	}
	if len(entries) > 0 {
		fams = append(fams,
			gauge("janus_security_list_entries", "Prefixes each list of the security policy holds.", entries...),
			counter("janus_security_list_matches_total", "Connections each list matched since the rules were loaded.", matches...),
			gauge("janus_security_list_error", "1 when a list's last fetch failed: what was fetched before is kept.", failing...))
	}
	if len(fetched) > 0 {
		fams = append(fams, gauge("janus_security_list_fetched_timestamp_seconds", "When each list was last fetched.", fetched...))
	}
	if len(st.Countries) > 0 {
		var matched, prefixes, failed, dated []exporter.Sample
		for _, c := range st.Countries {
			matched = append(matched, sample(float64(c.Matches), "rule", c.Rule.Name, "scope", c.Rule.Scope))
		}
		for _, d := range st.CountryData {
			prefixes = append(prefixes, sample(float64(d.Entries), "country", d.Country, "family", d.Family))
			failed = append(failed, sample(exporter.Bool(d.Error != ""), "country", d.Country, "family", d.Family))
			if !d.FetchedAt.IsZero() {
				dated = append(dated, sample(float64(d.FetchedAt.Unix()), "country", d.Country, "family", d.Family))
			}
		}
		fams = append(fams,
			counter("janus_security_country_matches_total", "Connections - requests, on an HTTP frontend - each rule by country matched since the rules were loaded.", matched...),
			gauge("janus_security_country_entries", "Prefixes the node has of each country its rules name; 0 until they come.", prefixes...),
			gauge("janus_security_country_error", "1 when a country's last fetch failed, nobody gave it, or what the node has is over two weeks old.", failed...))
		if len(dated) > 0 {
			fams = append(fams, gauge("janus_security_country_fetched_timestamp_seconds", "When each country's prefixes were last fetched.", dated...))
		}
	}
	if sl := st.Syslog; sl != nil {
		var held []exporter.Sample
		for _, src := range sl.Sources {
			held = append(held,
				sample(float64(src.Attributed), "source", src.Name, "result", security.HeardAttributed),
				sample(float64(src.Ambiguous), "source", src.Name, "result", security.HeardAmbiguous),
				sample(float64(src.Unattributed), "source", src.Name, "result", security.HeardUnattributed))
		}
		fams = append(fams,
			gauge("janus_security_syslog_listening", "1 while the node listens for the applications' syslog, 0 when it couldn't open its port.", sample(exporter.Bool(sl.Error == ""))),
			counter("janus_security_syslog_matched_total", "Refused sign-ins the applications logged, by source and by what became of each: attributed (held against one client), ambiguous (several clients could have been it), unattributed (no client found).", held...))
	}
	return fams
}

func (m *metricsSources) vrrpMetrics() []exporter.Family {
	if m.vrrp == nil || !m.vrrp.Available() {
		return nil
	}
	instances, err := m.vrrp.Status()
	if err != nil {
		return nil
	}
	return vrrpFamilies(instances)
}

// vrrpFamilies: the instances' state, and keepalived's own counters
// from the same dump - each only when keepalived reports it (a family
// without samples isn't written: no 0 for what it doesn't count).
func vrrpFamilies(instances []vrrp.Instance) []exporter.Family {
	var states, prio, masters, left, rcvd, sent, zeroRcvd, zeroSent, errs []exporter.Sample
	add := func(to *[]exporter.Sample, v *uint64, name string) {
		if v != nil {
			*to = append(*to, sample(float64(*v), "instance", name))
		}
	}
	for _, in := range instances {
		for _, s := range vrrpStates {
			states = append(states, sample(exporter.Bool(in.State == s), "instance", in.Name, "interface", in.Interface, "state", s))
		}
		prio = append(prio, sample(float64(in.EffectivePriority), "instance", in.Name))
		masters = append(masters, sample(float64(in.BecameMaster), "instance", in.Name))
		c := in.Counters
		add(&left, c.LeftMaster, in.Name)
		add(&rcvd, c.AdvertsReceived, in.Name)
		add(&sent, c.AdvertsSent, in.Name)
		add(&zeroRcvd, c.PriorityZeroReceived, in.Name)
		add(&zeroSent, c.PriorityZeroSent, in.Name)
		for _, e := range vrrp.AdvertErrorNames {
			if v, ok := c.AdvertErrors[e.Name]; ok {
				errs = append(errs, sample(float64(v), "instance", in.Name, "error", e.Name))
			}
		}
	}
	return []exporter.Family{
		gauge("janus_vrrp_instance_state", "Each VRRP instance's state (the keepalived extension): 1 for its current one.", states...),
		gauge("janus_vrrp_instance_effective_priority", "Each VRRP instance's priority, after tracking.", prio...),
		counter("janus_vrrp_instance_became_master_total", "Times each VRRP instance became master since keepalived started.", masters...),
		counter("janus_vrrp_instance_left_master_total", "Times each VRRP instance left MASTER since keepalived started.", left...),
		counter("janus_vrrp_instance_adverts_sent_total", "VRRP advertisements each instance sent since keepalived started: a master sends one every advert_int.", sent...),
		counter("janus_vrrp_instance_adverts_received_total", "Valid VRRP advertisements each instance received since keepalived started: a backup hears its master's. Flat on the backup: it doesn't hear the master.", rcvd...),
		counter("janus_vrrp_instance_priority_zero_sent_total", "Priority 0 advertisements each VRRP instance sent since keepalived started: leaving MASTER, so that a backup takes over at once.", zeroSent...),
		counter("janus_vrrp_instance_priority_zero_received_total", "Priority 0 advertisements each VRRP instance received since keepalived started: a master giving the virtual addresses up.", zeroRcvd...),
		counter("janus_vrrp_instance_advert_errors_total", "VRRP packets with an error each instance received since keepalived started, by error: packet_length, ttl, packet_type, authentication_type (dropped), address_list (other virtual addresses than its own).", errs...),
	}
}

// acmeStates are a Let's Encrypt certificate's states.
var acmeStates = []string{"pending", "valid", "due", "expired"}

func (m *metricsSources) acmeMetrics() []exporter.Family {
	if m.acme == nil || !m.acme.Available() {
		return nil
	}
	st := m.acme.Status()
	var states, renew, failures, success []exporter.Sample
	for _, c := range st.GetCertificates() {
		for _, s := range acmeStates {
			states = append(states, sample(exporter.Bool(c.GetState() == s), "name", c.GetName(), "state", s))
		}
		renew = append(renew, sample(float64(c.GetRenewAtUnix()), "name", c.GetName()))
		failures = append(failures, sample(float64(c.GetFailures()), "name", c.GetName()))
		success = append(success, sample(float64(c.GetLastSuccessUnix()), "name", c.GetName()))
	}
	return []exporter.Family{
		gauge("janus_acme_account_registered", "1 once the ACME CA knows the account (the letsencrypt extension).", sample(exporter.Bool(st.GetAccountUri() != ""))),
		gauge("janus_acme_certificate_state", "Each ACME certificate's state: 1 for its current one (pending: not obtained yet, a stand-in is served).", states...),
		gauge("janus_acme_certificate_renew_timestamp_seconds", "When each ACME certificate becomes due for renewal, as a Unix timestamp (0 until obtained).", renew...),
		gauge("janus_acme_certificate_failures", "Failed attempts in a row to obtain each ACME certificate.", failures...),
		gauge("janus_acme_certificate_last_success_timestamp_seconds", "When each ACME certificate was last obtained, as a Unix timestamp (0: never).", success...),
	}
}

func (m *metricsSources) bgpMetrics() []exporter.Family {
	if m.bgp == nil || !m.bgp.Available() {
		return nil
	}
	st, err := m.bgp.Status()
	if err != nil {
		return nil
	}
	return bgpFamilies(st.Protocols, time.Now())
}

// bgpStates are BIRD's protocol states.
var bgpStates = []string{"up", "down", "start", "stop"}

// bgpFamilies: each protocol's state and since when, its routes and
// BIRD's route change stats, all from the "show protocols all" janusd
// already reads - each only when BIRD prints it (a channel that's down
// has no counts, "filtered" exists with "import keep filtered on", "---"
// cells aren't counted): no 0 made up. A family without samples isn't
// written.
func bgpFamilies(protocols []bgp.Protocol, now time.Time) []exporter.Family {
	var up, state, since, established, held, routes, changes []exporter.Sample
	for _, p := range protocols {
		up = append(up, sample(exporter.Bool(p.State == "up"), "protocol", p.Name, "proto", p.Proto))
		states := bgpStates
		if !slices.Contains(states, p.State) {
			states = append(slices.Clone(states), p.State)
		}
		for _, s := range states {
			state = append(state, sample(exporter.Bool(p.State == s), "protocol", p.Name, "proto", p.Proto, "state", s))
		}
		if t, ok := p.SinceTime(now); ok {
			since = append(since, sample(float64(t.UnixMilli())/1000, "protocol", p.Name, "proto", p.Proto))
		}
		if p.Proto == "BGP" {
			established = append(established, sample(exporter.Bool(p.BGPState == "Established"), "protocol", p.Name, "neighbor", p.NeighborAddress))
		}
		if strings.HasPrefix(p.Name, bgp.GatePrefix) {
			held = append(held, sample(exporter.Bool(p.HeldDown), "protocol", p.Name))
		}
		for _, c := range p.Channels {
			route := func(v uint32, direction string) exporter.Sample {
				return sample(float64(v), "protocol", p.Name, "channel", c.Name, "direction", direction)
			}
			routes = append(routes, route(c.Imported, "imported"), route(c.Exported, "exported"))
			if c.Counted {
				routes = append(routes, route(c.Preferred, "preferred"))
			}
			if c.Filtered != nil {
				routes = append(routes, route(*c.Filtered, "filtered"))
			}
			for _, rc := range c.Changes {
				changes = append(changes, sample(float64(rc.Count), "protocol", p.Name, "channel", c.Name,
					"direction", rc.Direction, "kind", rc.Kind, "outcome", rc.Outcome))
			}
		}
	}
	return []exporter.Family{
		gauge("janus_bgp_protocol_up", "1 if each BIRD protocol is up (the bird extension).", up...),
		gauge("janus_bgp_protocol_state", "Each BIRD protocol's state: 1 for its current one (up, down, start: connecting, stop).", state...),
		gauge("janus_bgp_protocol_state_since_timestamp_seconds", "When each BIRD protocol last changed state, as a Unix timestamp: time() minus it is how long it has been up (or down).", since...),
		gauge("janus_bgp_session_established", "1 if each BGP session is established.", established...),
		gauge("janus_bgp_routes", "Routes of each BIRD protocol, per channel: imported, exported, preferred (the best ones it brought) and filtered (kept, with import keep filtered on).", routes...),
		counter("janus_bgp_route_changes_total", "BIRD's route change stats of each protocol and channel since it came up: updates and withdraws on import and export, by outcome (received, rejected, filtered, ignored, accepted).", changes...),
		gauge("janus_bgp_protocol_held_down", "1 while janusd keeps a haproxy_* protocol down: HAProxy doesn't answer.", held...),
	}
}

func (m *metricsSources) security() []exporter.Family {
	var fams []exporter.Family
	if data, err := os.ReadFile("/sys/fs/selinux/enforce"); err == nil {
		fams = append(fams, gauge("janus_selinux_enforcing", "1 if SELinux is enforcing, 0 if permissive.", sample(exporter.Bool(strings.TrimSpace(string(data)) == "1"))))
	}
	if m.kmsg != nil && m.kmsg.Running.Load() {
		fams = append(fams,
			counter("janus_selinux_denials_total", "SELinux denials in the kernel log since boot - there should be none.", sample(float64(m.kmsg.SELinuxDenials.Load()))),
			counter("janus_kernel_oom_kills_total", "Processes the kernel killed for lack of memory since boot.", sample(float64(m.kmsg.OOMKills.Load()))))
	}
	if n, ok := ext4Errors(m.statePath); ok {
		fams = append(fams, gauge("janus_state_filesystem_errors", "Errors the kernel recorded on the STATE filesystem (PKI, configuration) - it should be 0.", sample(float64(n))))
	}
	if m.logVol != nil {
		st := m.logVol.Stats()
		fams = append(fams,
			gauge("janus_logs_volume_size_bytes", "The size of the LOGS partition, where the node keeps its logs across reboots.", sample(float64(st.SizeBytes))),
			counter("janus_logs_volume_written_bytes_total", "Bytes written to the LOGS partition since janusd started.", sample(float64(st.WrittenBytes))),
			counter("janus_logs_volume_dropped_records_total", "Log records the LOGS partition couldn't take since janusd started (more printed than the disk wrote) - it should be 0.", sample(float64(st.Dropped))),
			counter("janus_logs_volume_errors_total", "Failed writes to the LOGS partition since janusd started - it should be 0.", sample(float64(st.Errors))))
	}
	return fams
}

// ext4Errors reads the error count of the ext4 filesystem mounted at
// mountPoint, from /sys/fs/ext4/<device>/errors_count.
func ext4Errors(mountPoint string) (uint64, bool) {
	if mountPoint == "" {
		return 0, false
	}
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		// "36 25 254:6 / /etc/.state rw,relatime - ext4 /dev/vda6 rw"
		fields := strings.Fields(sc.Text())
		if len(fields) < 10 || fields[4] != mountPoint {
			continue
		}
		sep := 6
		for sep < len(fields) && fields[sep] != "-" {
			sep++
		}
		if sep+2 >= len(fields) || fields[sep+1] != "ext4" {
			return 0, false
		}
		data, err := os.ReadFile(filepath.Join("/sys/fs/ext4", filepath.Base(fields[sep+2]), "errors_count"))
		if err != nil {
			return 0, false
		}
		n, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
		return n, err == nil
	}
	return 0, false
}

func (m *metricsSources) apiRequests() []exporter.Family {
	var samples []exporter.Sample
	for _, c := range api.APIRequests.Snapshot() {
		samples = append(samples, sample(float64(c.N), "method", c.Method, "code", c.Code))
	}
	return []exporter.Family{counter("janus_api_requests_total", "Calls to the node's API since janusd started, by method and status code - refused ones included.", samples...)}
}

// logshipMetrics are the log shipper's, a sample per target.
// consoleMetrics: the services' share of the console and what it left out.
func (m *metricsSources) consoleMetrics() []exporter.Family {
	if m.console == nil {
		return nil
	}
	rate, burst := m.console.Settings()
	var left []exporter.Sample
	for service, n := range m.console.LeftOut() {
		left = append(left, sample(float64(n), "service", service))
	}
	fams := []exporter.Family{
		gauge("janus_console_budget_bytes_per_second", "What the node's console gets of the services' output, bytes a second (0: nothing of it reaches the console; janusd's own log always does).", sample(float64(rate))),
		gauge("janus_console_budget_burst_bytes", "At most this much of the services' output on the console at once.", sample(float64(burst))),
	}
	if len(left) > 0 {
		fams = append(fams, counter("janus_console_lines_left_out_total", "Lines of a service's output the console didn't get since janusd started - kept whole in the service's log, the LOGS partition and the log targets.", left...))
	}
	return fams
}

func (m *metricsSources) logshipMetrics() []exporter.Family {
	if m.ship == nil {
		return nil
	}
	var up, sent, bytes, dropped, errs, queued []exporter.Sample
	for _, st := range m.ship.Status() {
		if st.State == "disabled" {
			continue
		}
		up = append(up, sample(exporter.Bool(st.State == "ok"), "target", st.Name, "kind", st.Kind))
		sent = append(sent, sample(float64(st.Sent), "target", st.Name))
		bytes = append(bytes, sample(float64(st.BytesSent), "target", st.Name))
		dropped = append(dropped, sample(float64(st.Dropped), "target", st.Name))
		errs = append(errs, sample(float64(st.Errors), "target", st.Name))
		queued = append(queued, sample(float64(st.QueuedRecords), "target", st.Name))
	}
	if len(up) == 0 {
		return nil
	}
	return []exporter.Family{
		gauge("janus_logship_target_up", "1 when the log target's last send worked, 0 while it fails (docs/guide/log-forwarding.md).", up...),
		counter("janus_logship_records_sent_total", "Log records sent to the target since janusd started.", sent...),
		counter("janus_logship_bytes_sent_total", "Bytes the records sent to the target took since janusd started: syslog messages with their framing, Elasticsearch request bodies as sent.", bytes...),
		counter("janus_logship_records_dropped_total", "Log records the target lost since janusd started: its queue in memory was full, or the LOGS partition wrote over them before they were sent - it should stay 0.", dropped...),
		counter("janus_logship_send_errors_total", "Failed sends to the target since janusd started (each is retried).", errs...),
		gauge("janus_logship_queued_records", "Log records waiting for the target: in memory, and on the LOGS partition behind its place.", queued...),
	}
}
