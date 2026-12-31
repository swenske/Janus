// Command janusd is the Janus control-plane daemon: it serves the
// SystemService/LifecycleService/HAProxyService/NetworkService gRPC API
// (see api/proto/janus/v1beta1) that janusctl and any external
// controller use instead of SSH.
//
// mTLS is mandatory on every connection (internal/pki) - there is no
// plaintext or unauthenticated mode - and every RPC is role-checked
// against the calling certificate's roles (internal/api's
// UnaryAuthInterceptor/StreamAuthInterceptor, see internal/api/authz.go
// for the actual os:admin/os:reader split). On first boot (empty
// -pki-dir) a CA, this node's server certificate, and an initial admin
// client certificate are generated and the admin certificate/key are
// printed once, since there's no shell to retrieve them from later (see
// docs/architecture.md's "no shell" design goal) - copy them somewhere
// safe immediately. Phase 3's Install flow will replace this with a
// proper side channel.
package main

import (
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/acme"
	"github.com/swenske/Janus/internal/api"
	"github.com/swenske/Janus/internal/apicompat"
	"github.com/swenske/Janus/internal/bgp"
	"github.com/swenske/Janus/internal/bootcommit"
	"github.com/swenske/Janus/internal/bootrevert"
	"github.com/swenske/Janus/internal/boottime"
	"github.com/swenske/Janus/internal/cluster"
	"github.com/swenske/Janus/internal/consoledrain"
	"github.com/swenske/Janus/internal/consolelimit"
	"github.com/swenske/Janus/internal/consul"
	"github.com/swenske/Janus/internal/events"
	"github.com/swenske/Janus/internal/exporter"
	"github.com/swenske/Janus/internal/extensions"
	"github.com/swenske/Janus/internal/firewall"
	"github.com/swenske/Janus/internal/haproxy"
	"github.com/swenske/Janus/internal/kmsgwatch"
	"github.com/swenske/Janus/internal/logship"
	"github.com/swenske/Janus/internal/logvol"
	"github.com/swenske/Janus/internal/netconfig"
	"github.com/swenske/Janus/internal/netmgr"
	"github.com/swenske/Janus/internal/nocloud"
	"github.com/swenske/Janus/internal/nodeexporter"
	"github.com/swenske/Janus/internal/oomadj"
	"github.com/swenske/Janus/internal/pairing"
	"github.com/swenske/Janus/internal/pki"
	"github.com/swenske/Janus/internal/ring"
	"github.com/swenske/Janus/internal/schematic"
	"github.com/swenske/Janus/internal/selfregister"
	"github.com/swenske/Janus/internal/shutdown"
	"github.com/swenske/Janus/internal/statexfer"
	"github.com/swenske/Janus/internal/sysctl"
	"github.com/swenske/Janus/internal/timesync"
	"github.com/swenske/Janus/internal/vrrp"
	"github.com/swenske/Janus/internal/waf"
)

// version is set via -ldflags "-X main.version=..." by the release build
// (see Makefile), left as "dev" for local builds.
var version = "dev"

// serviceLogLines is how many lines of each service's output
// SystemService.Logs keeps in memory.
const serviceLogLines = 5000

func main() {
	// Before anything else: the hidden re-exec that runs HAProxy in a
	// mount namespace with STATE's secrets detached (haproxyjail.go, set
	// as the Manager's Spawn under -manage-host). It exec's haproxy or
	// exits - it never returns here.
	if len(os.Args) > 1 && os.Args[1] == haproxyJailArg {
		runHAProxyJail(os.Args[2:])
		return
	}

	showVersion := flag.Bool("version", false, "print the daemon version and exit")
	addr := flag.String("addr", ":9505", "gRPC listen address")
	rescueFile := flag.String("rescue-file", "auto", "what init found on this boot's rescue volume (internal/nocloud.Rescue): a rescue window opens, whatever the node trusts - \"auto\": "+nocloud.RescueRunFile+" with -manage-host, none without")
	pairingAddr := flag.String("pairing-addr", "auto", "the pairing window's address (internal/pairing): open while the node trusts no fleet and no Controller, its code on the console - \"auto\": :"+pairing.DefaultPort+" with -manage-host, none without; empty: none")
	pkiDir := flag.String("pki-dir", "/etc/janus/pki", "directory holding the node's CA/server/admin certificates (generated here on first boot)")
	haproxyBin := flag.String("haproxy-binary", "/usr/local/sbin/haproxy", "path to the haproxy binary")
	haproxyCfg := flag.String("haproxy-config", "/etc/haproxy/haproxy.cfg", "path to haproxy's active config file")
	haproxyPid := flag.String("haproxy-pid", "/run/janus/haproxy.pid", "path to haproxy's pid file")
	haproxySock := flag.String("haproxy-stats-socket", "/run/janus/haproxy-admin.sock", "path to haproxy's stats socket (must match the 'stats socket' line in haproxy-config)")
	haproxyCertStore := flag.String("haproxy-cert-store", "", "where certificates uploaded at runtime are kept, to be put back into HAProxy after each reload or restart (default: runtime-certs next to -haproxy-config - STATE's haproxy/ on a node)")
	haproxyDrain := flag.Duration("haproxy-drain", 2*time.Second, "with the keepalived or bird extension, how long a deliberate stop of HAProxy (service stop, reboot, shutdown, update, rollback) waits between giving up the virtual IPs and anycast routes and closing its listeners - the traffic moves to another node meanwhile")
	haproxyChrootDir := flag.String("haproxy-chroot-dir", "/var/empty", "directory haproxy chroots into after binding listeners and dropping privileges (must match the 'chroot' line in haproxy-config); created here since this rootfs has no package manager to have provisioned it")
	manageHost := flag.Bool("manage-host", false, "this janusd runs a Janus node: it configures the node's network, hostname and clock (internal/netmgr, internal/timesync). Off, they're only reported - never set this on a machine whose network janusd mustn't touch")
	configDir := flag.String("config-dir", exporter.Dir, "directory for janusd's persistent settings (the exporter's, the optional modules'); a node's is on STATE")
	eventsDir := flag.String("events-dir", "", "directory keeping the event log across restarts, reboots and updates (internal/events); empty: in memory only - with -manage-host, "+nodeEventsDir+" on STATE")
	bootDHCP := flag.Duration("boot-dhcp", 0, "on a node, before janusd runs: bring the network up by DHCP within this time, then exit - init does it to fetch a NoCloud seed (seedfrom); the janusd it starts next takes the lease over (internal/netmgr)")
	flag.Parse()
	if *bootDHCP > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), *bootDHCP)
		l, err := netmgr.BootDHCP(ctx, "/etc/resolv.conf")
		cancel()
		if err != nil {
			log.Fatalf("netmgr: %v", err)
		}
		log.Printf("netmgr: %s: DHCP lease %s from %s (router %s)", l.Interface, l.Address, l.Server, l.Router)
		return
	}
	started := time.Now()
	exporter.Dir = *configDir
	nodeexporter.Dir = *configDir
	consolelimit.Dir = *configDir

	if *showVersion {
		fmt.Println("janusd " + version)
		return
	}

	// Captured for SystemService.Logs from the start - except the
	// one-time PKI print below, so the admin private key never sits in
	// memory where an API client could read it back.
	serviceLogs := map[string]*ring.Ring[string]{
		"janusd":  ring.New[string](serviceLogLines),
		"haproxy": ring.New[string](serviceLogLines),
	}
	// And on the LOGS partition (internal/logvol), across reboots - a
	// node installed before it existed has none.
	var logVol *logvol.Volume
	var logDev, logWhy string
	if *manageHost {
		logVol, logDev, logWhy = openLogVolume()
	}
	// And to the log servers configured (internal/logship) - applied once
	// the event log is loaded and the network is up, below.
	logshipDir := filepath.Join(*configDir, "logforward")
	// The audit (api.AuditLog): every call that changed something, every
	// call refused - kept on STATE with the event log, below.
	api.AuditLog = events.NewLog("audit", api.AuditCapacity)
	shipOpt := logship.Options{
		Meta:   logship.Meta{Agent: "janusd", AgentVersion: version, Slot: api.CurrentActiveSlot(), Schematic: api.CurrentSchematic()},
		Volume: logVol,
		Feeds:  []logship.Feed{eventsFeed(), auditFeed(api.AuditLog)},
		OnState: func(target, state, lastError string) {
			typ := "logship.failing"
			if state == "ok" {
				typ = "logship.recovered"
			}
			events.Publish(typ, map[string]string{"target": target, "error": lastError})
		},
	}
	if *manageHost {
		shipOpt.CursorFile = filepath.Join(logshipDir, logship.CursorFile)
	}
	ship := logship.New(shipOpt)
	logs := &logHub{vol: logVol, ship: ship}
	captured := io.MultiWriter(os.Stderr, &ring.LineWriter{Ring: serviceLogs["janusd"], Tee: logs.tee("janusd")})
	log.SetOutput(captured)
	// Another node's state (SystemService.StateImport, internal/statexfer):
	// staged on STATE by the import, put in place now - before anything
	// here reads STATE, so nothing this run keeps in memory writes over it.
	var imported *statexfer.Applied
	if *manageHost {
		var err error
		if imported, err = statexfer.ApplyStaged(nodeStateRoot); err != nil {
			log.Printf("state: %v", err)
		} else if imported != nil {
			from := "another node"
			if imported.Manifest != nil {
				from = imported.Manifest.Hostname
			}
			log.Printf("state: %s's state put in place (%d files)", from, len(imported.Files))
		}
	}
	// What the services print is kept whole above; on the console they
	// share a budget that never waits (internal/consolelimit).
	consoleCfg := consolelimit.DefaultConfig()
	if *manageHost {
		var isDefault bool
		var err error
		if consoleCfg, isDefault, err = consolelimit.Load(); err != nil {
			log.Printf("console: the saved budget isn't usable, the default applies: %v", err)
		} else if !isDefault {
			log.Printf("console: the services' budget is %d bytes a second, %d in a burst (config/console.json)", consoleCfg.RateBytesPerSecond, consoleCfg.BurstBytes)
		}
	}
	console := consolelimit.New(os.Stdout, consoleCfg.RateBytesPerSecond, consoleCfg.BurstBytes)
	logVolumeSays(logVol, logDev, logWhy)
	if logVol != nil {
		shutdown.Before(func() { _ = logVol.Flush() })
	}
	if *manageHost {
		go func() {
			if err := logvol.FollowKmsg("/dev/kmsg", "/run/janus/logvol-kmsg-seq", logs.kernel); err != nil {
				log.Printf("logs: the kernel's messages aren't kept: %v", err)
			}
		}()
	}

	// The event log, kept where it survives a reboot or an update before
	// anything is published: what happened before still shows after.
	if *manageHost {
		oomadj.Enable() // what janusd starts gets its OOM score (internal/oomadj)
	}
	if *eventsDir == "" && *manageHost {
		*eventsDir = nodeEventsDir
	}
	if *eventsDir != "" {
		if err := events.Persist(*eventsDir); err != nil {
			log.Printf("events: %v - the event log is kept in memory only", err)
		} else {
			shutdown.Before(events.Flush)
		}
		// The audit beside it (STATE's events/ on a node).
		if err := api.AuditLog.Persist(*eventsDir); err != nil {
			log.Printf("audit: %v - the audit is kept in memory only", err)
		} else {
			shutdown.Before(api.AuditLog.Flush)
		}
	}
	// First in each run's events: what follows is this run's - after a
	// restart, a reboot or an update.
	events.Publish("janusd.started", map[string]string{"version": version, "slot": api.CurrentActiveSlot(), "boot": bootID()})
	if imported != nil && imported.Manifest != nil {
		events.Publish("system.state_applied", map[string]any{"from": imported.Manifest.Hostname, "files": len(imported.Files), "identity": imported.Manifest.Identity})
	}

	// A rescue volume at boot (init's file): a rescue window, and maybe
	// no saved firewall ruleset this boot - it may shut the window's port.
	rescuePathV := rescuePath(*rescueFile, *manageHost)
	rescue, rescueUntil := bootRescue(rescuePathV, time.Now())

	// The firewall (the nftables extension) before anything listens: the
	// window where the node is up without its saved ruleset is the boot
	// itself, until here.
	firewall.Dir = *configDir
	fwMgr := firewall.New()
	// The security extension's rules with it: a table of janusd's own
	// beside the ruleset, loaded before anything listens too - and left
	// out, like the ruleset, by a rescue volume that says skip: a wrong
	// list must not shut the rescue window either.
	secSkip := ""
	if rescue != nil && rescue.Firewall == "skip" {
		secSkip = "the rescue volume says skip"
	}
	secMgr := newSecurity(*manageHost, *configDir, *haproxyCfg, apiPorts(*addr, pairingListen(*pairingAddr, *manageHost)), secSkip)
	switch {
	case *manageHost && rescue != nil && rescue.Firewall == "skip":
		log.Printf("firewall: the rescue volume says skip - the saved ruleset isn't applied this boot")
	case *manageHost:
		if err := fwMgr.Boot(); err != nil {
			log.Printf("firewall: %v - the node runs without its saved ruleset", err)
		}
	}
	bootSecurity(secMgr)
	// The waf extension's policy, read before HAProxy starts: it asks
	// for the files made from it.
	wafMgr := newWAF(*manageHost, *haproxyCfg)

	// Network, hostname and clock come first: the node's certificates
	// are issued for its hostname and addresses, and dated by its clock.
	var serverCert *pki.ServerCert // set once the PKI is loaded
	var timeSvc *timesync.Service
	var followMain func() // set once the exporters run
	netMgr := netmgr.New(netmgr.Options{
		Manage: *manageHost,
		OnChange: func() {
			// The addresses or hostname may have changed: the server
			// certificate must cover them, and the NTP servers may have;
			// the exporters follow the main interface.
			if serverCert != nil {
				refreshServerCert(serverCert)
			}
			if timeSvc != nil {
				timeSvc.Kick()
			}
			if followMain != nil {
				followMain()
			}
		},
	})
	if err := netMgr.Start(); err != nil {
		log.Printf("netmgr: the stored network configuration can't apply (%v) - running on the defaults this boot", err)
		events.Publish("network.fallback", map[string]string{"error": err.Error()})
	}
	// The node's cluster membership (internal/cluster), next to HAProxy's
	// files: the peers listener's certificates are HAProxy's to read.
	// Read before the log servers get anything: what they're sent says
	// the cluster the node is a member of - as it is when it's sent,
	// ClusterSet and ClusterLeave changing it at runtime.
	clusterDir := filepath.Join(filepath.Dir(*haproxyCfg), "cluster")
	clusterStore, err := cluster.Open(clusterDir, func() string { h, _ := os.Hostname(); return h })
	if err != nil {
		log.Printf("cluster: %v - the node is in no cluster this boot", err)
	}
	// A drain outlives a reboot: read before the health gates below exist,
	// keepalived and BIRD never see this member in service until it is
	// undrained.
	if clusterStore.Drained() {
		log.Printf("cluster: drained before this start, still drained - HAProxy reads as unhealthy to keepalived and BIRD until undrained")
	}
	ship.SetCluster(func() logship.Cluster {
		id, name, member := clusterStore.Identity()
		return logship.Cluster{ID: id, Name: name, Member: member}
	})
	// The log servers, now that the event log is what it was - each
	// target goes on from where it was - and the network and hostname
	// are the node's: what was logged since janusd started (the
	// kernel's boot on a node without LOGS) goes then, under its name.
	if cfg, err := logship.LoadConfig(logshipDir); err != nil {
		log.Printf("logship: %v - logs aren't sent anywhere", err)
	} else {
		ship.Apply(cfg)
		if n := len(cfg.Targets); n > 0 {
			log.Printf("logship: sending to %d targets", n)
		}
	}
	shutdown.Before(ship.Flush)
	// The reboot line comes after the shutdown hooks: written to LOGS
	// again (it was flushed by them), and sent while it can be.
	api.DrainLogs = func(d time.Duration) {
		if logVol != nil {
			_ = logVol.Flush()
		}
		ship.Drain(d)
	}
	timeSvc = timesync.New(timesync.Options{
		Manage: *manageHost,
		Servers: func() ([]string, string) {
			cfg, _ := netMgr.Config()
			return netconfig.EffectiveNTP(cfg, netMgr.DHCPNTPServers())
		},
	})
	// HAProxy first: it needs neither the clock nor the PKI, and a node
	// that waits for NTP below must still serve traffic meanwhile.
	// haproxy needs its pid-file/stats-socket directory (and this
	// daemon's own runtime dir in general) to exist - the target OS has
	// no package manager / installer to have created it ahead of time,
	// so this is the one place that responsibility can live.
	if err := os.MkdirAll(filepath.Dir(*haproxyPid), 0o755); err != nil {
		log.Fatalf("mkdir %s: %v", filepath.Dir(*haproxyPid), err)
	}

	// The chroot jail haproxy.cfg's `chroot` directive points into.
	// Nothing is ever accessed inside it after the chroot() call (every
	// file haproxy needs - config, maps, ACLs, certs - is opened before
	// it drops privileges), so it's created empty and inaccessible on
	// purpose: mode 0000, not even readable by its own owner.
	if err := os.MkdirAll(*haproxyChrootDir, 0o000); err != nil {
		log.Fatalf("mkdir %s: %v", *haproxyChrootDir, err)
	}

	haproxyMgr := haproxy.NewManager(*haproxyBin, *haproxyCfg, *haproxyPid, *haproxySock)
	haproxyMgr.Output = &ring.LineWriter{Ring: serviceLogs["haproxy"], Tee: logs.tee("haproxy")}
	haproxyMgr.Console = console.For("haproxy")
	haproxyMgr.CertStoreDir = *haproxyCertStore
	if haproxyMgr.CertStoreDir == "" {
		haproxyMgr.CertStoreDir = filepath.Join(filepath.Dir(*haproxyCfg), "runtime-certs")
	}
	haproxyMgr.FilesDir = filepath.Join(filepath.Dir(*haproxyCfg), "files")
	peersFile := ""
	if *manageHost {
		// On a node, a configuration keeps the privilege drop into the
		// chroot above and janusd's stats socket, and daemonizes or runs
		// nothing (internal/haproxy.GlobalPolicy). On a host, in CI, the
		// configuration is whatever the test needs.
		haproxyMgr.Policy = haproxy.NodePolicy(*haproxyChrootDir, *haproxySock)
		// And HAProxy - the real process and every `haproxy -c` - runs in
		// a mount namespace where STATE's secrets are absent, so a
		// configuration an operator applies cannot have HAProxy open and
		// serve them (security review 2026-11-05 #1). On a host or in CI
		// (no -manage-host) HAProxy is exec'd directly: nothing there to
		// protect, and the mount dance needs CAP_SYS_ADMIN.
		if self, err := os.Executable(); err != nil {
			log.Fatalf("locate the janusd binary for the HAProxy jail: %v", err)
		} else {
			haproxyMgr.Spawn = haproxyJailSpawn(self)
		}
		// A reload hands the listeners over to the new HAProxy instead of
		// closing them (#680): a socket of janusd's own beside its stats
		// socket, declared in a file of the Manager's. Only on a node:
		// several janusd on one host would share the path.
		haproxyMgr.Handover = haproxy.HandoverSocketFor(*haproxySock)
		// And HAProxy runs with the peers section generated from the
		// membership - the node alone when it is in none, so a reload keeps
		// the stick tables - and this node's name as its local peer. Only on
		// a node: several janusd on one host would fight for the listener.
		peersFile = filepath.Join(filepath.Dir(*haproxyCfg), cluster.PeersFile)
		if _, err := clusterStore.WritePeersFile(peersFile); err != nil {
			log.Printf("cluster: %v - HAProxy runs without a peers section", err)
			peersFile = ""
		} else {
			// Regenerated before each start and check: the local peer name
			// follows the hostname on a node that is in no cluster.
			haproxyMgr.ExtraConfigs = func() []string {
				if _, err := clusterStore.WritePeersFile(peersFile); err != nil {
					log.Printf("cluster: %v", err)
				}
				files := []string{peersFile}
				// The security extension's stick table, written again
				// like the peers section.
				if secMgr != nil {
					if f := secMgr.HAProxyFiles(); f != "" {
						files = append(files, f)
					}
				}
				// The waf extension's backend, and the SPOE file beside it.
				if wafMgr != nil {
					if f := wafMgr.HAProxyFiles(); f != "" {
						files = append(files, f)
					}
				}
				return files
			}
			haproxyMgr.LocalPeer = clusterStore.LocalPeer
			haproxyMgr.Policy.PeersSection = cluster.Section
			// A reload waits until the running process has learnt the
			// stick tables: only then does it teach them to the next one
			// (#701).
			haproxyMgr.PeersSection = cluster.Section
			haproxyMgr.Policy.PeersPort = clusterStore.BindPort
			// A stop for good: HAProxy waits for a successor to teach its
			// tables to, and none comes - ended once its clients are served
			// (the requests "show sess" lists just before; keep-alive
			// connections idle then don't count).
			haproxyMgr.StopWatch = func(pid int) func() bool {
				return clientsWatch("/proc", pid, clusterStore.BindPort(), haproxyStreams(haproxyMgr.SessionList))
			}
		}
		// The member certificate's key and the ticket keys, never served.
		api.SecretPaths = append(api.SecretPaths, clusterDir, filepath.Join("/etc/.state/haproxy", "cluster"))
		// The TLS ticket key ring, for a configuration to name from the
		// first boot on: a session then resumes across reloads.
		if created, err := clusterStore.EnsureTicketKeys(); err != nil {
			log.Printf("cluster: TLS ticket key ring: %v", err)
		} else if created {
			log.Printf("cluster: TLS ticket key ring made at %s", clusterStore.TicketKeysPath())
		}
	}
	// HAProxy's health: it answers on its stats socket, and isn't being
	// stopped - a soft stop closes the listeners long before the process
	// exits. For keepalived's track_file, BIRD's haproxy_* protocols and
	// the HTTP-01 challenges HAProxy answers.
	haproxyHealthy := func() bool {
		if !haproxyMgr.Serving() {
			return false
		}
		_, err := haproxyMgr.ShowInfo()
		return err == nil
	}
	// A drained cluster member (ClusterService.ClusterDrain) reads as
	// unhealthy to keepalived and BIRD - the traffic moves to a peer while
	// HAProxy keeps answering - never to the HTTP-01 challenges.
	gateHealthy := func() bool { return !clusterStore.OutOfService() && haproxyHealthy() }
	gateChanged := cluster.Either(haproxyMgr.Changed, clusterStore.DrainChanged)

	// The letsencrypt extension (internal/acme) before HAProxy starts: its
	// certificate files - stand-ins until the CA's arrive - must be there
	// for a configuration that loads them, and HAProxy's environment has
	// the account's thumbprint, for the HTTP-01 challenges.
	acme.Dir = *configDir
	acme.CertDir = filepath.Join(filepath.Dir(*haproxyCfg), "acme")
	serviceLogs[acme.LogID] = ring.New[string](serviceLogLines)
	acmeMgr := acme.New(acme.Options{
		HAProxy: haproxyMgr, HAProxyConfig: *haproxyCfg, Healthy: haproxyHealthy,
		Output: io.MultiWriter(console.For(acme.LogID), &ring.LineWriter{Ring: serviceLogs[acme.LogID], Tee: logs.tee(acme.LogID)}),
	})
	if *manageHost && acmeMgr.Available() {
		if err := acmeMgr.Boot(); err != nil {
			log.Printf("letsencrypt: %v", err)
		}
		// A member another orders for: before HAProxy starts, whose
		// environment has the HTTP-01 answer.
		acmeMgr.Follow(clusterStore.Membership().ACMEFollow())
		haproxyMgr.Env = acmeMgr.Env
	} else {
		delete(serviceLogs, acme.LogID)
	}

	// The kernel parameters (internal/sysctl). init applied the saved
	// ones at boot; a janusd restarted during a trial puts them back
	// here, before HAProxy opens its listeners. A trial's reload never
	// starts an HAProxy someone stopped.
	sysctl.Dir = *configDir
	sysctlMgr := sysctl.NewManager(*manageHost, nil, func() error {
		if !haproxyMgr.Serving() {
			return nil
		}
		return haproxyMgr.Reload()
	})
	sysctlMgr.Boot()
	// What the suggestions rest on: the node's own counters, by hour,
	// kept on STATE - only on a Janus node.
	if *manageHost {
		obs := sysctl.NewObserver(haproxyMgr.Pid)
		obs.Logf = log.Printf
		obs.Internal = func(a netip.AddrPort) bool { return int(a.Port()) == clusterStore.BindPort() }
		sysctlMgr.Observe(obs)
		shutdown.Before(obs.Close)
		go obs.Run(context.Background())
	}

	// Start haproxy from whatever config is already on disk (the
	// bootstrap default at first boot - see rootfs/base/etc/haproxy -
	// or the last config ApplyConfig wrote), so a node runs HAProxy from
	// boot without needing an API call first. Not fatal: a dev build
	// without the haproxy binary in place should still serve the gRPC
	// API for everything else.
	haproxyRunning := true
	if err := haproxyMgr.Boot(); err != nil {
		haproxyRunning = false
		log.Printf("haproxy: initial start failed (continuing without it): %v", err)
	}
	haproxyServingAt, _ := boottime.Uptime()
	if *manageHost {
		// An HAProxy listening that janusd doesn't run (internal/haproxy
		// untracked.go): reported, never killed.
		go haproxyMgr.WatchUntracked(context.Background(), 30*time.Second)
	}
	// vCPUs and memory plugged into or taken out of the running machine.
	if *manageHost {
		go followHotplug(context.Background(), haproxyMgr)
	}

	// The image's optional extensions (internal/extensions): their
	// services start with HAProxy, before the NTP wait and the PKI, for
	// the same reason.
	extManifests, err := extensions.Load(extensions.Dir)
	if err != nil {
		log.Printf("extensions: %v - no extension service started", err)
		extManifests = nil
	}
	extMgr := extensions.NewManager(extManifests, func(id string) io.Writer {
		serviceLogs[id] = ring.New[string](serviceLogLines)
		return io.MultiWriter(console.For(id), &ring.LineWriter{Ring: serviceLogs[id], Tee: logs.tee(id)})
	})
	// keepalived (the VRRP extension) waits for its configuration file:
	// put the saved one there, and the HAProxy health file it can track,
	// before the services start.
	vrrpMgr := vrrp.New(extMgr)
	startWAF(wafMgr, haproxyMgr, extMgr, serviceLogs[waf.ServiceID])
	if *manageHost && vrrpMgr.Available() {
		if err := vrrpMgr.Boot(); err != nil {
			log.Printf("vrrp: %v", err)
		}
		go vrrp.KeepHealth(gateHealthy, gateChanged, 2*time.Second, nil)
	}
	// BIRD (the BGP extension) likewise; its haproxy_* protocols are kept
	// down while HAProxy doesn't answer or the member is drained - in the
	// copy of bird.conf BIRD starts from too, so they don't come up before
	// the gate's first look - checked every second, and at once on a
	// change.
	bgpMgr := bgp.New(extMgr)
	if *manageHost && bgpMgr.Available() {
		if err := bgpMgr.Boot(gateHealthy()); err != nil {
			log.Printf("bgp: %v", err)
		}
		go bgpMgr.KeepGate(gateHealthy, gateChanged, time.Second, nil)
	}
	// The Consul agent (consul extension) waits for its configuration
	// likewise; janusd's own part of it (data directory, node ID) first.
	// With a Controller managing the agent (ConsulManagedSet), janusd
	// registers the node's own services in it.
	consulMgr := consul.New(extMgr)
	consulMgr.Main = func() string { return mainIPv4(netMgr.MainAddresses()) }
	var consulReg *consul.Registrar
	if *manageHost && consulMgr.Available() {
		if err := consulMgr.Boot(); err != nil {
			log.Printf("consul: %v", err)
		}
		consulReg = startConsulRegistrar(consulMgr, haproxyMgr, *haproxyCfg, extMgr, clusterStore, netMgr.MainAddresses)
	}
	// A deliberate stop of HAProxy gives the virtual IPs up and withdraws
	// the anycast routes at once (Changed wakes both checks), then waits
	// this long before closing the listeners: the traffic has moved to
	// another node by then, and none is refused meanwhile.
	if *manageHost && (vrrpMgr.Available() || bgpMgr.Available()) {
		haproxyMgr.DrainDelay = *haproxyDrain
	}
	// The exporters listen on the main interface by default - a node set
	// up before keeps them on every address (before the PKI: it tells).
	if *manageHost {
		if err := settleListenDefault(*configDir, pki.Bootstrapped(*pkiDir), extMgr.Has(nodeexporter.ServiceID)); err != nil {
			log.Printf("exporters: %v", err)
		}
	}
	// prometheus-node-exporter runs as its saved settings say.
	if extMgr.Has(nodeexporter.ServiceID) {
		cfg, _, err := nodeexporter.Load()
		if err != nil {
			log.Printf("node-exporter: %v - running the defaults", err)
		}
		if err := extMgr.Configure(nodeexporter.ServiceID, nodeexporter.Args(cfg, netMgr.MainAddresses()), cfg.Enabled); err != nil {
			log.Printf("node-exporter: %v", err)
		}
	}
	extMgr.Start()
	// What a reboot, a power-off, a reset or a failed boot's revert stops
	// before reboot(2), after HAProxy's soft stop (internal/api/
	// powerdown.go): Consul's services in maintenance while its agent
	// runs, then the extension services, keepalived and BIRD last - their
	// peers hear the node leave instead of waiting for a timer (#446).
	if len(extMgr.ServiceIDs()) > 0 {
		api.StopServices = func() {
			consulReg.GoingDown("the node is going down")
			extMgr.StopAll(vrrp.ServiceID, bgp.ServiceID)
		}
	}
	if *manageHost && acmeMgr.Available() {
		go acmeMgr.Run(nil)
	}

	// SIGTERM is rootfs/init asking janusd to stop before a power-off or
	// reboot (/sbin/shutdown, e.g. from the QEMU guest agent): HAProxy is
	// soft-stopped like the Shutdown RPC does - its drain has keepalived
	// and BIRD send the traffic elsewhere first, they still run -, then
	// the extension services stop, keepalived and BIRD last; then janusd
	// exits and init takes the machine down. Extensions first, keepalived
	// dropped the virtual IP before a peer had it (v2026.10.24-4's lab: 2
	// requests lost to a hypervisor's shutdown).
	stopSignals := make(chan os.Signal, 1)
	signal.Notify(stopSignals, syscall.SIGTERM)
	go func() {
		<-stopSignals
		// A power action asked of init (/sbin/shutdown, from the QEMU
		// guest agent) says so in the event log, published before the
		// shutdown hooks save it - as the power button and the
		// Shutdown/Reboot calls do (#866).
		action, err := shutdown.ReadRequest()
		if err != nil {
			log.Printf("janusd: SIGTERM: %v", err)
		}
		if action != "" {
			log.Printf("janusd: SIGTERM - init was asked for a %s (the guest agent) - stopping HAProxy and extension services", action)
			events.Publish(shutdown.RequestEvent(action))
		} else {
			log.Printf("janusd: SIGTERM - stopping HAProxy and extension services")
		}
		// Each step timed, as for a reboot janusd makes itself
		// (internal/api/powerdown.go).
		ms := func(d time.Duration) time.Duration { return d.Round(time.Millisecond) }
		consulReg.GoingDown("janusd is stopping") // before HAProxy stops answering
		t0 := time.Now()
		if err := haproxyMgr.Stop(5 * time.Second); err != nil {
			log.Printf("haproxy: stop: %v", err)
		}
		t1 := time.Now()
		extMgr.StopAll(vrrp.ServiceID, bgp.ServiceID)
		t2 := time.Now()
		shutdown.Run()
		t3 := time.Now()
		syscall.Sync()
		log.Printf("janusd: stopped - haproxy %s, extension services %s, shutdown hooks %s, sync %s; init takes the machine down",
			ms(t1.Sub(t0)), ms(t2.Sub(t1)), ms(t3.Sub(t2)), ms(time.Since(t3)))
		os.Exit(0)
	}()
	for _, m := range extManifests {
		log.Printf("extensions: %s %s", m.Name, m.Version)
	}
	// The hypervisor's shutdown without a guest agent is a press of the
	// power button: the node powers off as the Shutdown RPC has it (#828).
	if *manageHost {
		go watchPowerButton(haproxyMgr)
	}

	if *manageHost {
		go timeSvc.Run(context.Background())
		// No global address, no NTP server to reach (a board without a
		// network): nothing to wait for.
		if !pki.Bootstrapped(*pkiDir) && time.Now().Before(clockFloor) && hasGlobalAddress() {
			waitForClock(timeSvc)
		}
	}

	hostname, err := os.Hostname()
	if err != nil {
		hostname = "janus"
	}

	pkiBootstrap, err := pki.LoadOrBootstrap(*pkiDir, hostname, pki.LocalIPs())
	if err != nil {
		log.Fatalf("pki: %v", err)
	}
	// Its keys are never served by the file RPCs, wherever it is.
	if dir, err := filepath.Abs(*pkiDir); err == nil {
		api.SecretPaths = append(api.SecretPaths, dir)
	}
	// The fleet it trusts besides its own CA (AccessService): what can't
	// be read back leaves it trusting none - its own CA still lets in.
	fleet, err := pki.OpenFleet(*pkiDir)
	fleetErr := err
	if err != nil {
		log.Printf("pki: fleet trust: %v - the node trusts no fleet this boot", err)
	} else if root := fleet.Root(); root != nil {
		version := uint64(0)
		if b, _ := fleet.Bundle(); b != nil {
			version = b.Version
		}
		log.Printf("pki: trusts the fleet of root %q, bundle version %d", root.Subject.CommonName, version)
	}
	local := pki.NewLocal(pkiBootstrap.CA) // LocalCARotate replaces it
	// The Controller's relay knows the node by a certificate of its own
	// CA, made for each ACME request; no role in it - it opens nothing
	// on the node itself.
	acmeMgr.SetRelayIdentity(func() ([]byte, []byte, error) {
		return local.CA().Issue(pki.IssueOptions{CommonName: "acme-relay", ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, Validity: time.Hour})
	})
	// Every boot, the CA a client verifies this node with: what an
	// orchestrator reading the serial console pins (docs/private-cloud/
	// first-contact.md) - a stable line, unlike the banner's.
	log.Print(caConsoleLine(pkiBootstrap.CA.Cert.Raw))
	ship.SetNodeID(pki.Fingerprint(pkiBootstrap.CA.Cert.Raw))
	if pkiBootstrap.Generated {
		// No admin credential comes with it: the node pairs with a fleet
		// (its pairing window, below) or was provisioned with one. The
		// line's start is what tests count first boots by.
		log.Printf("pki: first boot - generated a new CA in %s", *pkiDir)
		// pkiDir is on STATE (rootfs/init's mountState): the CA must be on
		// the disk before anyone pins it, not after some later sync.
		syscall.Sync()
	}

	lis, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatalf("listen on %s: %v", *addr, err)
	}

	// If rootfs/init's checkBootCommit left a pending wait_for_health
	// marker for this boot, confirm it against HAProxy's *actual*
	// health - not just "this daemon process is still running", which
	// says nothing about whether haproxy itself ever came up - and
	// revert automatically if it never does. Runs in the background:
	// gRPC must start regardless, and a marker (the rare case) shouldn't
	// delay it.
	if marker, err := bootcommit.Read(); err != nil {
		log.Printf("bootcommit: read marker: %v", err)
	} else if marker != nil {
		go confirmBootHealth(marker, haproxyMgr)
	}

	// Point 2 suite, tranche 5: if this node was provisioned with a
	// Controller (LifecycleService.Install's controller_address/
	// controller_ca_cert, see internal/api/install.go), and hasn't
	// already announced itself, do so now - in the background, same
	// reasoning as bootcommit above: gRPC must start regardless, and
	// the overwhelming majority of boots have no Controller configured
	// at all.
	go selfRegisterIfConfigured(local.CA, fleet, hostname, *addr)

	// The server certificate follows the node's addresses and hostname
	// (reissued on a change - see netMgr's OnChange above) and is renewed
	// before it expires.
	serverCert = pki.NewServerCert(pkiBootstrap.CA, *pkiDir, pkiBootstrap.ServerCert)
	refreshServerCert(serverCert)
	go func() {
		for range time.Tick(12 * time.Hour) {
			refreshServerCert(serverCert)
		}
	}()

	// The node's own Prometheus exporter (internal/exporter). The kernel
	// log and STATE are only this node's to report when janusd runs it.
	metrics := &metricsSources{version: version, started: started, ca: local.CA, serverCert: serverCert, console: console,
		haproxy: haproxyMgr, ext: extMgr, net: netMgr, time: timeSvc, firewall: fwMgr, guard: secMgr, waf: wafMgr, vrrp: vrrpMgr, bgp: bgpMgr, acme: acmeMgr, cluster: clusterStore}
	if *manageHost {
		metrics.kmsg = &kmsgwatch.Counts{ToldFile: "/run/janus/kmsg-oom-told", OnOOMKill: func(pid int, process string) {
			log.Printf("kernel: out of memory - killed %s (%d)", process, pid)
			events.Publish("kernel.oom_kill", map[string]any{"pid": pid, "process": process})
		}}
		metrics.statePath = "/etc/.state"
		metrics.logVol = logVol
		metrics.ship = ship
		startSecurity(secMgr, haproxyMgr, metrics.kmsg)
		go kmsgwatch.Watch("/dev/kmsg", metrics.kmsg)
	}
	exp := exporter.New(metrics.collectors()...)
	exp.Main = netMgr.MainAddresses
	expCfg, _, err := exporter.Load()
	if err != nil {
		log.Printf("exporter: %v - using the defaults", err)
	}
	if err := exp.Apply(expCfg); err != nil {
		log.Printf("exporter: %v", err)
	}
	followMain = func() {
		if err := exp.Refresh(); err != nil {
			log.Printf("exporter: %v", err)
		}
		if extMgr.Has(nodeexporter.ServiceID) {
			if err := nodeexporter.Follow(extMgr, netMgr.MainAddresses()); err != nil {
				log.Printf("node-exporter: %v", err)
			}
		}
		if consulReg != nil {
			if err := consulMgr.Refresh(); err != nil {
				log.Printf("consul: %v", err)
			}
			consulReg.Poke()
		}
	}

	tlsConfig := pki.NodeTLSConfig(local.CA, serverCert, fleet, clusterStore)
	api.FleetRoot = fleet.Root
	api.LocalCA = func() *x509.Certificate { return local.CA().Cert }
	api.ClusterMember = clusterStore.AcceptMember
	api.ClusterLock = clusterStore.Lock
	// What StateExport and StateImport carry: STATE, on a node only.
	stateRoot := ""
	if *manageHost {
		stateRoot = nodeStateRoot
	}
	clients := api.NewClients()
	srv := grpc.NewServer(append(connectionOptions(keepaliveTime, keepaliveTimeout),
		grpc.Creds(credentials.NewTLS(tlsConfig)),
		grpc.StatsHandler(api.ConnStats{Clients: clients}),
		grpc.ChainUnaryInterceptor(api.UnaryRecoveryInterceptor, api.UnaryMetricsInterceptor, api.UnaryAuthInterceptor),
		grpc.ChainStreamInterceptor(api.StreamRecoveryInterceptor, api.StreamMetricsInterceptor, api.StreamAuthInterceptor),
	)...)
	apicompat.Register(srv, &janusv1beta1.SystemService_ServiceDesc, &api.System{BuildVersion: version, LocalCA: local.CA, Cluster: clusterStore, ServiceLogs: serviceLogs, LogVolume: logVol, LogDevice: logDev, LogShip: ship, LogShipDir: logshipDir, Clients: clients, HAProxy: haproxyMgr, Extensions: extMgr, Exporter: exp, Main: netMgr.MainAddresses, Sysctl: sysctlMgr, Console: console, StateRoot: stateRoot})
	apicompat.Register(srv, &janusv1beta1.LifecycleService_ServiceDesc, &api.Lifecycle{HAProxy: haproxyMgr, Version: version, CheckHardware: *manageHost})
	// Every accepted configuration, next to haproxy.cfg - on STATE on a
	// node, like the configuration itself.
	haproxyHistory := &haproxy.History{Dir: filepath.Join(filepath.Dir(*haproxyCfg), "history")}
	apicompat.Register(srv, &janusv1beta1.HAProxyService_ServiceDesc, &api.HAProxy{Manager: haproxyMgr, ACME: acmeMgr, History: haproxyHistory, WAF: wafMgr})
	access := &api.Access{Fleet: fleet, Local: local, ServerCert: serverCert}
	apicompat.Register(srv, &janusv1beta1.AccessService_ServiceDesc, access)
	apicompat.Register(srv, &janusv1beta1.NetworkService_ServiceDesc, &api.Network{Net: netMgr, Time: timeSvc, Firewall: fwMgr, VRRP: vrrpMgr, HAProxyHealthy: gateHealthy, BGP: bgpMgr, Consul: consulMgr, ConsulRegistrar: consulReg, Services: extMgr})
	clusterAPI := &api.Cluster{Store: clusterStore, PeersFile: peersFile, HAProxy: haproxyMgr, LocalIPs: pki.LocalIPs, VRRP: vrrpMgr, BGP: bgpMgr, ACME: acmeMgr, ACMECertDir: acme.CertDir}
	if *manageHost {
		// The connection handoff writes nftables tables: only on a node.
		clusterAPI.Handoff = api.NewHandoff(clusterAPI)
	}
	apicompat.Register(srv, &janusv1beta1.ClusterService_ServiceDesc, clusterAPI)
	apicompat.Register(srv, &janusv1beta1.SecurityService_ServiceDesc, &api.Security{Manager: secMgr})

	// A node that trusts nothing yet: its pairing window, the one way in
	// without a certificate (internal/pairing).
	var pw *pairingWindow
	if pkiBootstrap.Generated {
		markPairing(*pkiDir)
	}
	switch a := pairingListen(*pairingAddr, *manageHost); {
	case a == "":
		if rescue != nil {
			log.Printf("rescue: a rescue volume, but no pairing address (-pairing-addr) - no rescue window")
		}
	case rescue != nil:
		// When the rescue window closes, put the saved firewall ruleset
		// back if this boot skipped it (firewall: skip) - it must not
		// outlive the window (security review 2026-11-05 #18).
		onClose := func(string) {
			if *manageHost && rescue.Firewall == "skip" {
				if err := fwMgr.Boot(); err != nil {
					log.Printf("firewall: applying the saved ruleset after the rescue window closed: %v - the node runs without it", err)
				} else {
					log.Printf("firewall: the rescue window closed - the saved ruleset is applied now")
				}
				if secMgr != nil {
					if err := secMgr.Unskip(); err != nil {
						log.Printf("security: loading the rules after the rescue window closed: %v", err)
					}
				}
			}
		}
		pw = openPairing(a, local, access, fleet, hostname, rescueUntil, func() { markRescued(rescuePathV) }, onClose)
	case pairingWanted(fleet, fleetErr, *pkiDir):
		pw = openPairing(a, local, access, fleet, hostname, time.Time{}, nil, nil)
	}

	log.Printf("janusd %s listening on %s (mTLS required)", version, *addr)
	if *manageHost {
		metrics.boot = measureBoot(haproxyServingAt)
		logHardware()
	}
	kernelTrack, haproxyVersion := logImage(haproxyMgr)
	pairingCode := ""
	var rescueShown time.Time
	if pw != nil {
		pw.sayCode()
		_, code := pw.current()
		pairingCode, rescueShown = code.String(), pw.rescueUntil
	}
	printMOTD(motdInfo{
		Version:        version,
		KernelVersion:  api.KernelVersion(),
		KernelTrack:    kernelTrack,
		ActiveSlot:     api.CurrentActiveSlot(),
		APIAddresses:   apiAddresses(*addr, pki.LocalIPs()),
		HAProxyVersion: haproxyVersion,
		HAProxyRunning: haproxyRunning,
		CAFingerprint:  pki.Fingerprint(local.CA().Cert.Raw),
		PairingCode:    pairingCode,
		RescueUntil:    rescueShown,
	})
	if err := srv.Serve(clients.Listener(lis)); err != nil {
		fmt.Fprintln(os.Stderr, "serve:", err)
		os.Exit(1)
	}
}

// logImage logs what the image says it is built with (api.ImageInfo),
// and returns its kernel track and HAProxy version for the console
// banner - from the running HAProxy for an image that doesn't say.
func logImage(m *haproxy.Manager) (kernelTrack, haproxyVersion string) {
	info := api.ImageInfo()
	if info == nil {
		if hi, err := m.ShowInfo(); err == nil {
			haproxyVersion = api.HAProxyVersion(hi.Version)
		}
		return "", haproxyVersion
	}
	choice := func(c schematic.ImageComponent) string {
		switch {
		case c.Pinned:
			return "pinned"
		case c.Default:
			return "the release's default"
		}
		return "default"
	}
	log.Printf("image: schematic %s - HAProxy %s (branch %s, %s), kernel %s %s (%s)", info.SchematicID,
		info.HAProxy.Version, info.HAProxy.Variant, choice(info.HAProxy),
		info.Kernel.Variant, info.Kernel.Version, choice(info.Kernel))
	if running := api.KernelVersion(); running != "" && running != info.Kernel.Version {
		log.Printf("image: running kernel %s, but the image says its %s track is %s", running, info.Kernel.Variant, info.Kernel.Version)
	}
	return info.Kernel.Variant, info.HAProxy.Version
}

// refreshServerCert reissues the server certificate if the node's
// hostname or addresses changed, or it nears expiry.
func refreshServerCert(s *pki.ServerCert) {
	hostname, err := os.Hostname()
	if err != nil {
		return
	}
	reissued, err := s.Refresh(hostname, pki.LocalIPs())
	if err != nil {
		log.Printf("pki: reissue the server certificate: %v", err)
		return
	}
	if reissued {
		syscall.Sync()
		log.Printf("pki: server certificate reissued for %s and the node's current addresses", hostname)
		events.Publish("pki.server_cert_reissued", map[string]string{"hostname": hostname})
	}
}

// clockFloor: a clock before this can't be right - the node has no
// battery-backed clock (a Raspberry Pi boots in 1970) and hasn't
// synchronized yet.
var clockFloor = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// hasGlobalAddress reports whether the node has any global unicast
// address - some way to reach an NTP server at all.
func hasGlobalAddress() bool {
	for _, ip := range pki.LocalIPs() {
		if ip.IsGlobalUnicast() {
			return true
		}
	}
	return false
}

// waitForClock holds a first boot whose clock is obviously wrong until
// it's synchronized, since the certificates generated next are dated by
// it: a CA "valid" from 1970 to 1980 is expired for every client. A
// clock that's merely a little off (a battery-backed one) doesn't wait:
// certificates are backdated an hour anyway. Bounded: a node without NTP
// access still has to come up, with a warning.
func waitForClock(t *timesync.Service) {
	const wait = 2 * time.Minute
	log.Printf("timesync: first boot and the clock reads %s - waiting up to %s for NTP before generating certificates", time.Now().UTC().Format(time.RFC3339), wait)
	if !t.WaitSynced(wait) {
		log.Printf("timesync: WARNING: no NTP server answered - the certificates generated now carry the date %s and clients will refuse them; give the node NTP access, then reset it", time.Now().UTC().Format(time.DateOnly))
	}
}

// Connection limits for the gRPC server.
//
// Several RPCs stream until the client cancels: Events, Logs and Dmesg
// with follow, and PacketCapture without duration_seconds. A client that
// vanishes without closing its TCP connection (host powered off, network
// cut, NAT entry expired) never cancels, and without keepalive the
// server would only notice after the kernel's TCP timeouts - hours -
// with the stream, or the capture, running all that time. The server
// pings a connection it hasn't heard from for keepaliveTime and drops it
// if the ping isn't answered within keepaliveTimeout, cancelling its
// streams. gRPC clients (janusctl, the Controller) answer pings on their
// own; no client-side change is needed.
//
// maxConcurrentStreams bounds what one connection can hold open at
// once. The Controller multiplexes every open browser page for a node
// over one connection (a few followed streams per page), so this is
// sized well above that, as a guard against runaway clients rather than
// a limit legitimate use should meet.
const (
	keepaliveTime        = 2 * time.Minute
	keepaliveTimeout     = 20 * time.Second
	maxConcurrentStreams = 256
)

func connectionOptions(pingAfter, pingTimeout time.Duration) []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: pingAfter, Timeout: pingTimeout}),
		// A client may ping too: the Controller holds one long-lived
		// connection per node, which a reboot leaves dead on its side
		// until the next call. gRPC's default policy answers pings
		// closer than 5 minutes, or without a stream, with a GOAWAY -
		// so no client pings yet (nodes from before this would cut the
		// connection); once every node has this, the Controller can.
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 20 * time.Second, PermitWithoutStream: true}),
		grpc.MaxConcurrentStreams(maxConcurrentStreams),
	}
}

// healthPollInterval/healthStableChecks bound how quickly a genuinely
// healthy HAProxy gets confirmed: 3 consecutive successful checks,
// 500ms apart, is enough to rule out a single fluke (a check that
// raced startup, say) without adding a slow, arbitrary-feeling delay
// on top of an already-real signal.
const (
	healthPollInterval   = 500 * time.Millisecond
	healthStableChecks   = 3
	defaultHealthTimeout = 60 * time.Second // used if the marker's own HealthTimeoutSeconds is unset
)

// confirmBootHealth runs internal/bootcommit.Confirm against a real
// HAProxy health signal (ShowInfo succeeding means the stats socket is
// up and answering, which requires the haproxy process itself to
// actually be running - not just that this daemon, janusd, is)
// and, on failure, reverts back to marker.RevertTo the same way
// rootfs/init's own boot-time revert path does (internal/bootrevert),
// then reboots. Meant to run in its own goroutine - it blocks for up to
// the marker's own health-timeout.
func confirmBootHealth(marker *bootcommit.Marker, mgr *haproxy.Manager) {
	log.Printf("bootcommit: confirming health for slot %s (revert to %s if it never comes up)", marker.Slot, marker.RevertTo)

	confirmed, err := bootcommit.Confirm(marker,
		func() error {
			_, err := mgr.ShowInfo()
			return err
		},
		func() error {
			if err := bootrevert.To(marker); err != nil {
				return err
			}
			// Before the shutdown hooks: the event log is kept on STATE,
			// and its last flush is one of them - the next boot shows why
			// the node is back on its previous slot.
			events.Publish("bootcommit.reverted", map[string]string{"slot": marker.Slot, "revert_to": marker.RevertTo})
			// HAProxy never came up healthy: BIRD's gate kept the routes
			// down, but its sessions are up - closed now, not left to the
			// peers' hold timers (#446).
			if api.StopServices != nil {
				api.StopServices()
			}
			shutdown.Run()
			syscall.Sync()
			log.Printf("bootcommit: rebooting to complete the revert to slot %s", marker.RevertTo)
			consoledrain.Wait(os.Stderr, 2*time.Second)
			return syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART)
		},
		healthPollInterval, healthStableChecks, defaultHealthTimeout)

	if err != nil {
		// Either Clear() failed on the confirm path, or the revert
		// itself failed - either way, this node may now be stuck on an
		// unconfirmed slot with no automatic recovery left, worth
		// logging loudly rather than just silently returning.
		log.Printf("bootcommit: %v", err)
		return
	}
	if confirmed {
		log.Printf("bootcommit: confirmed healthy for slot %s", marker.Slot)
		events.Publish("bootcommit.confirmed", map[string]string{"slot": marker.Slot})
	}
	// !confirmed && err == nil: the revert (and reboot) succeeded -
	// nothing further to do, the machine is already on its way down.
}

// selfRegisterIfConfigured reads internal/selfregister.Dir (bind-mounted
// from STATE's controller/ subdirectory by rootfs/init's mountState),
// and if a Controller was provisioned for this node (NoCloud, Install's
// controller_address/controller_ca_cert, image seed-controller) and it
// hasn't announced itself yet, does so now - again and again until it
// succeeds, waiting longer each time (selfregister.RetryDelay): a node
// whose network comes up late, or whose route to the Controller is only
// fixed afterwards, registers without a reboot. Each failure is logged
// on the console, where a Controller that created the node reads it
// (dashboard/backend: the machine's warning).
func selfRegisterIfConfigured(ca func() *pki.CA, fleet *pki.Fleet, hostname, grpcAddr string) {
	cfg, err := selfregister.Read(selfregister.Dir)
	if err != nil {
		log.Printf("selfregister: read config: %v", err)
		return
	}
	if cfg == nil {
		return // no Controller was provisioned for this node - the overwhelming majority of boots
	}
	if selfregister.AlreadyRegistered(selfregister.Dir) {
		return
	}
	for attempt := 1; ; attempt++ {
		done, wait, err := enroll(cfg, ca(), fleet, hostname, grpcAddr)
		if done {
			return
		}
		if err != nil {
			delay := selfregister.RetryDelay(attempt)
			log.Printf("selfregister: %v - retrying in %s", err, delay)
			events.Publish("selfregister.failed", map[string]string{"controller": cfg.Address, "error": err.Error()})
			time.Sleep(delay)
			continue
		}
		attempt = 0
		time.Sleep(wait)
	}
}

// Waiting for approval, the node asks every pollEvery; a Controller that
// doesn't know its enrollment any more (rejected it, lost it) hears from
// it again after reannounceAfter.
const (
	pollEvery       = 15 * time.Second
	reannounceAfter = time.Hour
)

// enroll takes one step of the node's registration: it announces itself
// - with no key (protocol 2), or with a service credential to a
// Controller that can't take that - or asks whether the enrollment
// waiting was approved. done: registered; otherwise wait before the
// next step, or retry after err.
func enroll(cfg *selfregister.Config, ca *pki.CA, fleet *pki.Fleet, hostname, grpcAddr string) (done bool, wait time.Duration, err error) {
	e, err := selfregister.ReadEnrollment(selfregister.Dir)
	if err != nil {
		return false, 0, err
	}
	if e != nil {
		trust, err := selfregister.Poll(cfg, e.ID, e.Secret)
		switch {
		case errors.Is(err, selfregister.ErrPending):
			return false, pollEvery, nil
		case errors.Is(err, selfregister.ErrUnknown):
			if err := selfregister.RemoveEnrollment(selfregister.Dir); err != nil {
				return false, 0, err
			}
			log.Printf("selfregister: the Controller at %s doesn't know this node's enrollment any more (rejected, or lost) - announcing again in %s", cfg.Address, reannounceAfter)
			return false, reannounceAfter, nil
		case err != nil:
			return false, 0, fmt.Errorf("ask the Controller about the enrollment: %w", err)
		}
		if err := admitted(cfg, fleet, trust); err != nil {
			return false, 0, err
		}
		return true, 0, nil
	}

	advertiseAddr, err := selfregister.DetectAdvertiseAddress(cfg.Address, grpcAddr)
	if err != nil {
		return false, 0, fmt.Errorf("reach the Controller at %s: %w", cfg.Address, err)
	}
	secret, err := selfregister.NewSecret()
	if err != nil {
		return false, 0, err
	}
	fingerprint := pki.Fingerprint(ca.Cert.Raw)
	log.Printf("selfregister: announcing to Controller at %s as %s (%s) - the node's CA: SHA-256 %s", cfg.Address, hostname, advertiseAddr, fingerprint)
	a, err := selfregister.Announce(cfg, ca.CertPEM, hostname, advertiseAddr, secret)
	if errors.Is(err, selfregister.ErrFallback) {
		log.Printf("selfregister: %v - announcing with a service credential instead", err)
		if err := announce(cfg, ca, hostname, grpcAddr); err != nil {
			return false, 0, err
		}
		return true, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("registration failed: %w", err)
	}
	if cfg.Via == "fleet" {
		log.Printf("selfregister: the Controller at %s checked through its fleet's root", cfg.Address)
	}
	if a.Admitted && a.Trust != nil {
		if err := admitted(cfg, fleet, a.Trust); err != nil {
			return false, 0, err
		}
		return true, 0, nil
	}
	if err := selfregister.SaveEnrollment(selfregister.Dir, selfregister.Enrollment{ID: a.ID, Secret: secret}); err != nil {
		return false, 0, fmt.Errorf("keep the enrollment: %w", err)
	}
	if err := selfregister.RemoveToken(selfregister.Dir); err != nil {
		log.Printf("selfregister: remove the registration token: %v", err)
	}
	log.Printf("selfregister: announced to Controller at %s, awaiting approval - check it shows this node's CA as SHA-256 %s", cfg.Address, fingerprint)
	events.Publish("selfregister.announced", map[string]string{"controller": cfg.Address, "ca": fingerprint})
	return false, pollEvery, nil
}

// admitted applies the fleet trust the Controller admitted the node with,
// and records the node registered.
func admitted(cfg *selfregister.Config, fleet *pki.Fleet, trust *selfregister.Trust) error {
	if err := cfg.CheckTrust(trust); err != nil {
		return err
	}
	if err := fleet.Set([]byte(trust.RootCert), trust.Bundle); err != nil {
		return fmt.Errorf("apply the Controller's fleet trust: %w", err)
	}
	if err := selfregister.MarkRegistered(selfregister.Dir); err != nil {
		log.Printf("selfregister: mark registered: %v", err)
	}
	for _, rm := range []func(string) error{selfregister.RemoveEnrollment, selfregister.RemoveToken} {
		if err := rm(selfregister.Dir); err != nil {
			log.Printf("selfregister: %v", err)
		}
	}
	log.Printf("selfregister: admitted by Controller at %s - the node trusts its fleet", cfg.Address)
	events.Publish("selfregister.admitted", map[string]string{"controller": cfg.Address})
	return nil
}

func announce(cfg *selfregister.Config, ca *pki.CA, hostname, grpcAddr string) error {
	advertiseAddr, err := selfregister.DetectAdvertiseAddress(cfg.Address, grpcAddr)
	if err != nil {
		return fmt.Errorf("reach the Controller at %s: %w", cfg.Address, err)
	}
	log.Printf("selfregister: announcing to Controller at %s as %s (%s)", cfg.Address, hostname, advertiseAddr)
	admitted, err := selfregister.Register(cfg, ca, hostname, advertiseAddr)
	if err != nil {
		return fmt.Errorf("registration failed: %w", err)
	}
	if err := selfregister.MarkRegistered(selfregister.Dir); err != nil {
		log.Printf("selfregister: mark registered: %v", err)
		return nil
	}
	if err := selfregister.RemoveToken(selfregister.Dir); err != nil {
		log.Printf("selfregister: remove the used registration token: %v", err)
	}
	if admitted {
		log.Printf("selfregister: admitted by Controller at %s", cfg.Address)
		events.Publish("selfregister.admitted", map[string]string{"controller": cfg.Address})
		return nil
	}
	log.Printf("selfregister: successfully announced to Controller at %s, awaiting approval", cfg.Address)
	events.Publish("selfregister.announced", map[string]string{"controller": cfg.Address})
	return nil
}

// nodeEventsDir is where a node keeps its event log: on STATE, wiped
// only by a Reset.
const nodeEventsDir = "/etc/.state/events"

// nodeStateRoot is where rootfs/init mounts STATE.
const nodeStateRoot = "/etc/.state"

// bootID tells this boot from the others (the kernel's random boot_id):
// janusd.started carries it, so a reader sees where a reboot came, not
// only a janusd restart.
func bootID() string {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
