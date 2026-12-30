package main

import (
	"context"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/swenske/Janus/internal/api"
	"github.com/swenske/Janus/internal/firewall"
	"github.com/swenske/Janus/internal/haproxy"
	"github.com/swenske/Janus/internal/kmsgwatch"
	"github.com/swenske/Janus/internal/pki"
	"github.com/swenske/Janus/internal/security"
	"github.com/swenske/Janus/internal/shutdown"
)

// The security extension (internal/security, docs/guide/security-extension.md) on
// a node: janusd writes its rules - a table of its own beside the
// firewall's ruleset -, keeps its decisions on STATE, gives HAProxy the
// stick table's file, and asks the extension's daemon for the lists.

// newSecurity makes the module's manager - nil on a janusd that doesn't
// manage its host, or whose image has no security extension. Its table
// is named to the firewall here, before any ruleset is applied: the
// firewall puts it back each time it replaces everything.
func newSecurity(manageHost bool, configDir, haproxyCfg string, ports []int, skip string) *security.Manager {
	if !manageHost || !security.Available() {
		return nil
	}
	security.Dir = configDir
	m := security.New()
	m.ApplyNFT = firewall.ApplyReserved
	m.ListNFT = func() ([]byte, error) { return firewall.ListReserved("inet", security.NFTTable) }
	m.Guard = security.NewGuard(filepath.Join(security.RunDir, security.SocketFile))
	m.HAProxyDir = filepath.Dir(haproxyCfg)
	m.HAProxyConfig = func() string {
		cfg, _ := os.ReadFile(haproxyCfg)
		return string(cfg)
	}
	m.Ports = ports
	m.LocalAddrs = func() []netip.Addr {
		var out []netip.Addr
		for _, ip := range pki.LocalIPs() {
			if a, ok := netip.AddrFromSlice(ip); ok {
				out = append(out, a.Unmap())
			}
		}
		return out
	}
	m.Skip = skip
	firewall.AddReserved(m.Reserved)
	return m
}

// startSecurity gives the module the node's HAProxy and keeps it going:
// decisions end at their time, the lists the daemon fetched reach the
// rules, what HAProxy counted is judged.
func startSecurity(m *security.Manager, hap *haproxy.Manager, counts *kmsgwatch.Counts) {
	if m == nil {
		return
	}
	m.HAProxy = hap
	m.HAProxyVersion = func() string {
		info, err := hap.ShowInfo()
		if err != nil {
			return ""
		}
		return info.Version
	}
	m.ReloadHAProxy = hap.Reload
	m.HAProxyPid = func() int {
		info, err := hap.ShowInfo()
		if err != nil {
			return 0
		}
		return info.Pid
	}
	// The kernel logs a sample of what the rules refuse: who, and by
	// which rule (internal/security.ParseHit). Its clock counts from the
	// boot.
	if counts != nil {
		booted := bootTime()
		counts.OnMessage = func(usec uint64, msg string) {
			if h, ok := security.ParseHit(msg); ok {
				h.At = booted.Add(time.Duration(usec) * time.Microsecond)
				m.AddHit(h)
			}
		}
	}
	// The node reports who misbehaves towards itself: a wrong pairing
	// code weighs five, so three of them are a block with the default
	// threshold - of HAProxy's ports; the pairing window keeps its own
	// pause.
	api.ReportHostile = func(addr, cause, note string) {
		if a, err := netip.ParseAddr(addr); err == nil {
			if _, _, err := m.Report(a, cause, 5, note, "janusd"); err != nil {
				log.Printf("security: %v", err)
			}
		}
	}
	shutdown.Before(m.Save)
	go m.Run(context.Background())
}

// bootTime is when the kernel started, as the kernel log dates its lines.
func bootTime() time.Time {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return time.Now()
	}
	up, err := strconv.ParseFloat(strings.Fields(string(data))[0], 64)
	if err != nil {
		return time.Now()
	}
	return time.Now().Add(-time.Duration(up * float64(time.Second)))
}

// apiPorts are the TCP ports the security rules never judge: janusd's
// own API and its pairing window - their callers prove who they are, and
// a wrong list must not cut a node from its operators.
func apiPorts(addrs ...string) []int {
	var out []int
	for _, a := range addrs {
		_, port, err := net.SplitHostPort(a)
		if err != nil {
			continue
		}
		if n, err := strconv.Atoi(port); err == nil && n > 0 {
			out = append(out, n)
		}
	}
	return out
}

// bootSecurity loads the saved policy and the rules.
func bootSecurity(m *security.Manager) {
	if m == nil {
		return
	}
	if err := m.Boot(); err != nil {
		log.Printf("security: %v - the node runs without its security rules", err)
	}
}
