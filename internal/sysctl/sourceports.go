package sysctl

import "path/filepath"

// PortRange is a range of ports, both ends in it.
type PortRange struct{ Lo, Hi int64 }

// SourcePortsAmong returns the ports of ranges an outgoing connection can
// take as its source port - in net.ipv4.ip_local_port_range and not in
// net.ipv4.ip_local_reserved_ports, as proc has them -, in
// ip_local_reserved_ports' own form ("55536-55899,60000"), "" for none;
// and the range, "10240-65023". checkPortRange is the other direction: a
// range over the ports the node listens on.
func SourcePortsAmong(proc string, ranges []PortRange) (ports, within string) {
	live, err := readValue(filepath.Join(proc, "sys/net/ipv4/ip_local_port_range"))
	v := ints(live)
	if err != nil || len(v) != 2 {
		return "", "" // nothing to compare with
	}
	reserved, _ := readValue(filepath.Join(proc, "sys/net/ipv4/ip_local_reserved_ports"))
	held := portSet(reserved)
	wanted := map[int64]bool{}
	for _, r := range ranges {
		for p := max(r.Lo, v[0]); p <= min(r.Hi, v[1]); p++ {
			if !held[p] {
				wanted[p] = true
			}
		}
	}
	var out []portRange
	for p := v[0]; p <= v[1]; p++ {
		if !wanted[p] {
			continue
		}
		if n := len(out); n > 0 && out[n-1].hi == p-1 {
			out[n-1].hi = p
		} else {
			out = append(out, portRange{p, p})
		}
	}
	return formatPorts(out), formatPorts([]portRange{{v[0], v[1]}})
}
