package haproxy

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/swenske/Janus/internal/sysctl"
)

// Warnings says what `haproxy -c` can't see in cfg - it doesn't bind -
// and may keep HAProxy from starting with it: a bind on ports the kernel
// gives outgoing connections as source ports. One of them holding the
// port when HAProxy binds it, HAProxy refuses to start - at a reload, or
// at the next boot (#971).
func (m *Manager) Warnings(cfg []byte) []string {
	ports, within := sysctl.SourcePortsAmong(ProcRoot, boundPorts(cfg))
	if ports == "" {
		return nil
	}
	return []string{fmt.Sprintf("bind on %s, inside the source port range (net.ipv4.ip_local_port_range, %s): an outgoing connection can hold a port when HAProxy binds it, and HAProxy then refuses to start - add %s to net.ipv4.ip_local_reserved_ports, or bind below the range", ports, within, ports)}
}

// boundPorts are the ports cfg's bind lines take, whatever the address.
func boundPorts(cfg []byte) []sysctl.PortRange {
	var out []sysctl.PortRange
	for _, raw := range strings.Split(string(cfg), "\n") {
		if f := parseLine(raw); len(f) > 1 && f[0] == "bind" {
			out = append(out, portsOf(f[1])...)
		}
	}
	return out
}

// portsOf reads the ports of a bind line's addresses: comma-separated,
// each "address:port" or "address:first-last"; none for a UNIX socket,
// an abstract one, a port from the environment.
func portsOf(addrs string) []sysctl.PortRange {
	var out []sysctl.PortRange
	for _, a := range strings.Split(addrs, ",") {
		i := strings.LastIndexByte(a, ':')
		if i < 0 {
			continue
		}
		first, last, ok := strings.Cut(a[i+1:], "-")
		if !ok {
			last = first
		}
		lo, err := strconv.ParseUint(first, 10, 16)
		if err != nil {
			continue
		}
		hi, err := strconv.ParseUint(last, 10, 16)
		if err != nil {
			continue
		}
		out = append(out, sysctl.PortRange{Lo: int64(lo), Hi: int64(hi)})
	}
	return out
}
