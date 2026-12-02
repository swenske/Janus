package netmgr

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	janusv1alpha1 "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/netconfig"
)

func testLinks() []linkInfo {
	return []linkInfo{
		{name: "lo", index: 1, kind: kindLoopback},
		{name: "eth0", index: 2, mac: "52:54:00:00:00:01", kind: kindPhysical, up: true},
		{name: "eth1", index: 3, mac: "52:54:00:00:00:02", kind: kindPhysical},
		{name: "eth2", index: 4, mac: "52:54:00:00:00:03", kind: kindPhysical},
	}
}

var testLease = &Lease{Interface: "eth0", MAC: "52:54:00:00:00:01", Address: "10.0.2.15/24", Router: "10.0.2.2", DNS: []string{"10.0.2.3"}}

// leasesOf is a lease set holding these leases.
func leasesOf(leases ...*Lease) leaseSet {
	ls := leaseSet{byMAC: map[string]*Lease{}}
	for _, l := range leases {
		if l != nil {
			ls.byMAC[l.MAC] = l
		}
	}
	return ls
}

func mustCfg(t *testing.T, doc string) *janusv1alpha1.NetworkConfig {
	t.Helper()
	cfg, err := netconfig.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func names(ifs []ifPlan) string {
	var n []string
	for _, i := range ifs {
		n = append(n, i.name+":"+strings.TrimPrefix(i.mode.String(), "ADDRESSING_MODE_"))
	}
	return strings.Join(n, ",")
}

func TestPlanDefault(t *testing.T) {
	links := append(testLinks(), linkInfo{name: "old.10", index: 9, kind: kindVLAN, parent: 2, vlanID: 10})
	p, err := buildPlan(&janusv1alpha1.NetworkConfig{}, links, leasesOf(testLease))
	if err != nil {
		t.Fatal(err)
	}
	// The interface with a lease keeps it, the others go down - as the
	// kernel's ip=dhcp left them.
	if names(p.ifaces) != "eth0:DHCP" || p.dhcp != "eth0" || len(p.down) != 2 || len(p.renames) != 0 {
		t.Fatalf("plan: %s dhcp=%s down=%v renames=%v", names(p.ifaces), p.dhcp, p.down, p.renames)
	}
	eth0 := p.ifaces[0]
	if eth0.addrs[0].String() != "10.0.2.15/24" || eth0.gw4.String() != "10.0.2.2" || eth0.metric != 1024 {
		t.Errorf("eth0: %+v", eth0)
	}
	if len(p.deleteLinks) != 1 || p.deleteLinks[0].name != "old.10" {
		t.Errorf("VLANs left from a trial should go: %v", p.deleteLinks)
	}

	// No lease yet: every physical interface asks.
	p, err = buildPlan(&janusv1alpha1.NetworkConfig{}, testLinks(), leasesOf())
	if err != nil || names(p.ifaces) != "eth0:DHCP,eth1:DHCP,eth2:DHCP" || p.dhcp != "" || len(p.down) != 0 {
		t.Fatalf("no lease: %v %v", p, err)
	}
	for _, ip := range p.ifaces {
		if len(ip.addrs) != 0 || ip.gw4.IsValid() {
			t.Errorf("%s has no lease: %+v", ip.name, ip)
		}
	}

	// The first to get one wins, whichever it is.
	eth2 := &Lease{Interface: "eth2", MAC: "52:54:00:00:00:03", Address: "10.9.0.5/24", MTU: 1400}
	p, err = buildPlan(&janusv1alpha1.NetworkConfig{}, testLinks(), leasesOf(eth2))
	if err != nil || names(p.ifaces) != "eth2:DHCP" || p.dhcp != "eth2" || len(p.down) != 2 || p.ifaces[0].mtu != 1400 {
		t.Fatalf("eth2's lease: %v %v", p, err)
	}
}

func TestPlanDHCPAnywhere(t *testing.T) {
	// DHCP on an interface without a lease yet: up, no address, until
	// the client has one.
	cfg := mustCfg(t, `{"interfaces": [{"name": "eth1", "mtu": 9000}, {"name": "eth0", "mode": "ADDRESSING_MODE_STATIC", "addresses": ["192.0.2.10/24"]}]}`)
	p, err := buildPlan(cfg, testLinks(), leasesOf(testLease))
	if err != nil {
		t.Fatal(err)
	}
	if names(p.ifaces) != "eth1:DHCP,eth0:STATIC" || p.dhcp != "eth1" || len(p.ifaces[0].addrs) != 0 || p.ifaces[0].mtu != 9000 {
		t.Fatalf("plan: %s dhcp=%s %+v", names(p.ifaces), p.dhcp, p.ifaces[0])
	}
	// Then with its lease; the configured MTU wins over the lease's.
	eth1 := &Lease{Interface: "eth1", MAC: "52:54:00:00:00:02", Address: "10.1.0.7/16", Router: "10.1.0.1", MTU: 1500}
	p, err = buildPlan(cfg, testLinks(), leasesOf(testLease, eth1))
	if err != nil {
		t.Fatal(err)
	}
	if ip := p.ifaces[0]; ip.addrs[0].String() != "10.1.0.7/16" || ip.gw4.String() != "10.1.0.1" || ip.mtu != 9000 || ip.metric != 1024 {
		t.Fatalf("eth1 with its lease: %+v", ip)
	}
}

func TestPlanStaticAndVLAN(t *testing.T) {
	cfg := mustCfg(t, `{"interfaces": [
		{"name": "eth0", "mode": "ADDRESSING_MODE_STATIC", "addresses": ["192.0.2.10/24"], "gateway": "192.0.2.1"},
		{"name": "eth1.100", "vlan": {"parent": "eth1", "id": 100}, "mode": "ADDRESSING_MODE_STATIC", "addresses": ["10.100.0.5/24"], "route_metric": 50}
	]}`)
	links := append(testLinks(),
		linkInfo{name: "eth1.100", index: 10, kind: kindVLAN, parent: 3, vlanID: 100},
		linkInfo{name: "eth1.200", index: 11, kind: kindVLAN, parent: 3, vlanID: 200})
	p, err := buildPlan(cfg, links, leasesOf(testLease))
	if err != nil {
		t.Fatal(err)
	}
	// eth1 carries the VLAN: up, no address; eth2 isn't listed: down.
	if names(p.ifaces) != "eth1:NONE,eth0:STATIC,eth1.100:STATIC" {
		t.Errorf("ifaces: %s", names(p.ifaces))
	}
	if len(p.down) != 1 || p.down[0].name != "eth2" {
		t.Errorf("down: %v", p.down)
	}
	if p.dhcp != "" {
		t.Errorf("no DHCP interface in effect, got %s", p.dhcp)
	}
	vlan := p.ifaces[2]
	if vlan.existing == nil || vlan.existing.index != 10 || vlan.metric != 50 || vlan.vlanParent != "eth1" || vlan.vlanID != 100 {
		t.Errorf("existing matching VLAN should be kept: %+v", vlan)
	}
	if p.ifaces[1].metric != 1024 || p.ifaces[1].gw4.String() != "192.0.2.1" {
		t.Errorf("eth0: %+v", p.ifaces[1])
	}
	if len(p.deleteLinks) != 1 || p.deleteLinks[0].name != "eth1.200" {
		t.Errorf("unlisted VLAN should go: %v", p.deleteLinks)
	}
}

func TestPlanRecreatesChangedVLAN(t *testing.T) {
	cfg := mustCfg(t, `{"interfaces": [{"name": "v", "vlan": {"parent": "eth0", "id": 30}, "mode": "ADDRESSING_MODE_NONE"}]}`)
	links := append(testLinks(), linkInfo{name: "v", index: 12, kind: kindVLAN, parent: 2, vlanID: 20})
	p, err := buildPlan(cfg, links, leasesOf())
	if err != nil {
		t.Fatal(err)
	}
	last := p.ifaces[len(p.ifaces)-1]
	if last.name != "v" || last.existing != nil || len(p.deleteLinks) != 1 || p.deleteLinks[0].name != "v" {
		t.Errorf("a VLAN whose id changed must be deleted and recreated: %+v %v", last, p.deleteLinks)
	}
}

// The case dummies are for: the physical interface in DHCP mode, the
// anycast addresses on dummies. The kernel's own dummy0, unlisted, goes.
func TestPlanDHCPWithDummies(t *testing.T) {
	cfg := mustCfg(t, `{"interfaces": [
		{"name": "eth0"},
		{"name": "vip0", "dummy": true, "mode": "ADDRESSING_MODE_STATIC", "addresses": ["192.0.2.100/32", "2001:db8::100/128"]},
		{"name": "vip1", "dummy": true, "mode": "ADDRESSING_MODE_STATIC", "addresses": ["192.0.2.101/32"]}
	]}`)
	links := append(testLinks(),
		linkInfo{name: "dummy0", index: 5, kind: kindDummy},
		linkInfo{name: "vip0", index: 6, kind: kindDummy, up: true})
	p, err := buildPlan(cfg, links, leasesOf(testLease))
	if err != nil {
		t.Fatal(err)
	}
	if names(p.ifaces) != "eth0:DHCP,vip0:STATIC,vip1:STATIC" || p.dhcp != "eth0" {
		t.Fatalf("plan: %s dhcp=%s", names(p.ifaces), p.dhcp)
	}
	vip0, vip1 := p.ifaces[1], p.ifaces[2]
	if !vip0.dummy || vip0.existing == nil || vip0.existing.index != 6 || len(vip0.addrs) != 2 {
		t.Errorf("existing dummy should be kept: %+v", vip0)
	}
	if !vip1.dummy || vip1.existing != nil || vip1.gw4.IsValid() {
		t.Errorf("missing dummy should be created: %+v", vip1)
	}
	if len(p.deleteLinks) != 1 || p.deleteLinks[0].name != "dummy0" {
		t.Errorf("unlisted dummy should go: %v", p.deleteLinks)
	}
	if len(p.down) != 2 {
		t.Errorf("down: %v", p.down)
	}
	// The node's main address is the lease's, never a VIP.
	if m := mainAddresses(p); len(m) != 1 || m[0].String() != "10.0.2.15" {
		t.Errorf("main addresses: %v", m)
	}
}

func TestPlanDummyNames(t *testing.T) {
	// A VLAN becoming a dummy of the same name: deleted, then created.
	cfg := mustCfg(t, `{"interfaces": [{"name": "x", "dummy": true, "mode": "ADDRESSING_MODE_NONE"}]}`)
	links := append(testLinks(), linkInfo{name: "x", index: 12, kind: kindVLAN, parent: 2, vlanID: 20})
	p, err := buildPlan(cfg, links, leasesOf())
	if err != nil {
		t.Fatal(err)
	}
	last := p.ifaces[len(p.ifaces)-1]
	if last.name != "x" || !last.dummy || last.existing != nil || len(p.deleteLinks) != 1 || p.deleteLinks[0].name != "x" {
		t.Errorf("a VLAN turned dummy must be deleted and created again: %+v %v", last, p.deleteLinks)
	}

	// And the other way round.
	cfg = mustCfg(t, `{"interfaces": [{"name": "x", "vlan": {"parent": "eth0", "id": 20}, "mode": "ADDRESSING_MODE_NONE"}]}`)
	links = append(testLinks(), linkInfo{name: "x", index: 12, kind: kindDummy})
	if p, err = buildPlan(cfg, links, leasesOf()); err != nil {
		t.Fatal(err)
	}
	last = p.ifaces[len(p.ifaces)-1]
	if last.name != "x" || last.dummy || last.existing != nil || len(p.deleteLinks) != 1 || p.deleteLinks[0].name != "x" {
		t.Errorf("a dummy turned VLAN must be deleted and created again: %+v %v", last, p.deleteLinks)
	}

	// A physical interface's name isn't a dummy's to take.
	cfg = mustCfg(t, `{"interfaces": [{"name": "eth2", "dummy": true, "mode": "ADDRESSING_MODE_NONE"}]}`)
	if _, err := buildPlan(cfg, testLinks(), leasesOf()); err == nil || !strings.Contains(err.Error(), "taken by a physical") {
		t.Errorf("a dummy named as a physical interface: %v", err)
	}
}

func TestPlanRenameByMAC(t *testing.T) {
	cfg := mustCfg(t, `{"interfaces": [
		{"name": "wan", "mac": "52:54:00:00:00:01"},
		{"name": "eth0", "mac": "52:54:00:00:00:02", "mode": "ADDRESSING_MODE_STATIC", "addresses": ["192.0.2.10/24"]}
	]}`)
	p, err := buildPlan(cfg, testLinks(), leasesOf(testLease))
	if err != nil {
		t.Fatal(err)
	}
	// eth0 -> wan and eth1 -> eth0: a swap, done through temporary names.
	if len(p.renames) != 2 || p.renames[0] != (rename{"eth0", "wan"}) || p.renames[1] != (rename{"eth1", "eth0"}) {
		t.Fatalf("renames: %v", p.renames)
	}
	if p.dhcp != "wan" {
		t.Errorf("the lease follows its MAC through the rename: dhcp=%s", p.dhcp)
	}
}

func TestPlanRefuses(t *testing.T) {
	cases := map[string]struct {
		doc   string
		lease *Lease
		want  string
	}{
		"missing":         {`{"interfaces": [{"name": "eth9", "mode": "ADDRESSING_MODE_NONE"}]}`, testLease, "no such physical interface (physical interfaces: eth0 52:54:00:00:00:01"},
		"unknown MAC":     {`{"interfaces": [{"name": "x", "mac": "52:54:00:00:00:99", "mode": "ADDRESSING_MODE_NONE"}]}`, testLease, "no physical interface has MAC"},
		"name collision":  {`{"interfaces": [{"name": "eth2", "mac": "52:54:00:00:00:02", "mode": "ADDRESSING_MODE_NONE"}]}`, testLease, "taken by eth2, which the configuration doesn't list"},
		"bad VLAN parent": {`{"interfaces": [{"name": "v", "vlan": {"parent": "lo", "id": 5}, "mode": "ADDRESSING_MODE_NONE"}]}`, testLease, "isn't a physical interface"},
		"same link twice": {`{"interfaces": [{"name": "eth0", "mode": "ADDRESSING_MODE_NONE"}, {"name": "x", "mac": "52:54:00:00:00:01", "mode": "ADDRESSING_MODE_NONE"}]}`, testLease, "already configured as eth0"},
		"invalid":         {`{"interfaces": [{"name": "eth0", "mode": "ADDRESSING_MODE_STATIC"}]}`, testLease, "static mode needs at least one address"},
	}
	for name, c := range cases {
		cfg := &janusv1alpha1.NetworkConfig{}
		if err := protojsonUnmarshal(c.doc, cfg); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_, err := buildPlan(cfg, testLinks(), leasesOf(c.lease))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", name, err, c.want)
		}
	}
}

// protojsonUnmarshal decodes without validating, so buildPlan's own
// validation is what's exercised.
func protojsonUnmarshal(doc string, cfg *janusv1alpha1.NetworkConfig) error {
	return protojson.Unmarshal([]byte(doc), cfg)
}

func TestMainAddresses(t *testing.T) {
	main := func(cfg *janusv1alpha1.NetworkConfig, lease *Lease) string {
		t.Helper()
		p, err := buildPlan(cfg, testLinks(), leasesOf(lease))
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range mainAddresses(p) {
			out = append(out, a.String())
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		name  string
		cfg   string
		lease *Lease
		want  string
	}{
		{"the boot lease", `{}`, testLease, "10.0.2.15"},
		{"a lease without a router", `{}`, &Lease{Interface: "eth0", MAC: "52:54:00:00:00:01", Address: "10.0.2.15/24"}, "10.0.2.15"},
		{"an on-link /32 lease", `{}`, &Lease{Interface: "eth0", MAC: "52:54:00:00:00:01", Address: "10.0.0.5/32", Router: "10.0.0.1"}, "10.0.0.5"},
		{"nothing", `{}`, nil, ""},
		// The gateway's prefix decides; an anycast /32 and a service /128
		// aren't the node's address; a link-local IPv6 gateway holds none.
		{"static, anycast beside", `{"interfaces": [{"name": "eth0", "mode": "ADDRESSING_MODE_STATIC",
			"addresses": ["203.0.113.7/32", "192.0.2.10/24", "2001:db8::53/128", "2001:db8::10/64"], "gateway": "192.0.2.1", "gateway6": "fe80::1"}]}`, testLease, "192.0.2.10 2001:db8::10"},
		// The default route leaves by the lowest metric.
		{"two gateways", `{"interfaces": [
			{"name": "eth0", "mode": "ADDRESSING_MODE_STATIC", "addresses": ["192.0.2.10/24"], "gateway": "192.0.2.1", "route_metric": 200},
			{"name": "eth1", "mode": "ADDRESSING_MODE_STATIC", "addresses": ["198.51.100.10/24"], "gateway": "198.51.100.1", "route_metric": 100}]}`, testLease, "198.51.100.10"},
		// Management without a gateway, the front with it: the front's
		// (docs/metrics.md says to set the management address then).
		{"management and front", `{"interfaces": [
			{"name": "eth0", "mode": "ADDRESSING_MODE_STATIC", "addresses": ["10.1.0.5/24"]},
			{"name": "eth1", "mode": "ADDRESSING_MODE_STATIC", "addresses": ["203.0.113.10/24"], "gateway": "203.0.113.1"}]}`, testLease, "203.0.113.10"},
		{"a VLAN's gateway", `{"interfaces": [
			{"name": "eth0", "mode": "ADDRESSING_MODE_DHCP"},
			{"name": "eth1.20", "vlan": {"parent": "eth1", "id": 20}, "mode": "ADDRESSING_MODE_STATIC", "addresses": ["10.20.0.5/24"], "gateway": "10.20.0.1", "route_metric": 10}]}`, testLease, "10.20.0.5"},
		{"IPv6 only", `{"interfaces": [{"name": "eth0", "mode": "ADDRESSING_MODE_STATIC", "addresses": ["2001:db8::10/64"], "gateway6": "2001:db8::1"}]}`, testLease, "2001:db8::10"},
	} {
		if got := main(mustCfg(t, c.cfg), c.lease); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
