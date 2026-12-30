package sysctl

import (
	"path/filepath"
	"testing"
)

func TestSourcePortsAmong(t *testing.T) {
	proc := t.TempDir()
	mustWrite(t, filepath.Join(proc, "sys/net/ipv4/ip_local_port_range"), "10240\t65023\n")
	reserved := filepath.Join(proc, "sys/net/ipv4/ip_local_reserved_ports")
	for _, c := range []struct {
		reserved string
		ranges   []PortRange
		want     string
	}{
		{"", nil, ""},
		{"", []PortRange{{80, 80}, {443, 443}, {10239, 10239}, {65024, 65535}}, ""},
		{"", []PortRange{{55536, 55899}}, "55536-55899"},
		{"", []PortRange{{20000, 20000}, {10000, 10241}, {20001, 20001}}, "10240-10241,20000-20001"},
		{"55536-55899", []PortRange{{55536, 55899}}, ""},
		{"55540,55600-55899", []PortRange{{55536, 55899}}, "55536-55539,55541-55599"},
	} {
		mustWrite(t, reserved, c.reserved+"\n")
		if got, within := SourcePortsAmong(proc, c.ranges); got != c.want || within != "10240-65023" {
			t.Errorf("%v with %q reserved: %q in %q, want %q", c.ranges, c.reserved, got, within, c.want)
		}
	}
	if got, within := SourcePortsAmong(t.TempDir(), []PortRange{{20000, 20000}}); got != "" || within != "" {
		t.Errorf("no range to compare with: %q in %q", got, within)
	}
}
