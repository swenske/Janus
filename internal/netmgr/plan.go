package netmgr

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	janusv1alpha1 "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/netconfig"
)

// Link kinds, as NetworkInterfaceStatus.kind reports them.
const (
	kindPhysical = "physical"
	kindVLAN     = "vlan"
	kindDummy    = "dummy"
	kindLoopback = "loopback"
	kindOther    = "other"
)

// linkInfo is what planning needs to know about an existing link.
type linkInfo struct {
	name   string
	index  int
	mac    string
	kind   string
	parent int // VLAN parent's index
	vlanID int
	up     bool
	mtu    int
}

// ifPlan is one interface's desired state.
type ifPlan struct {
	name       string
	mode       janusv1alpha1.AddressingMode
	existing   *linkInfo // nil: a VLAN or a dummy to create
	vlanParent string
	vlanID     int
	dummy      bool
	addrs      []netip.Prefix // managed addresses: static, or the boot lease's
	gw4, gw6   netip.Addr
	metric     int
	mtu        int
}

type rename struct{ from, to string }

// plan is what applying a configuration takes, computed from the links
// that exist - pure, so it's tested without a kernel.
type plan struct {
	renames     []rename
	deleteLinks []linkInfo // VLANs and dummies
	down        []linkInfo
	ifaces      []ifPlan // physical interfaces first, then VLANs, then dummies
	// dhcp is the interface in DHCP mode whose lease, once there, gives
	// the node its DNS, domain, NTP and hostname. Empty with the default
	// configuration until an interface got a lease.
	dhcp string
	// lease is the kernel's boot DHCP address (ip=dhcp), whatever the
	// mode: the kernel added it, and it goes like netmgr's own once no
	// longer wanted.
	lease netip.Prefix
}

// leaseSet is what planning knows of DHCP: the lease in hand on each
// interface, by MAC - janusd's client's, else the kernel's boot lease -
// and the kernel's boot address.
type leaseSet struct {
	byMAC  map[string]*Lease
	kernel netip.Prefix
}

// autoMetric is the default-route metric of the interface at position i.
func autoMetric(i int) int { return 1024 + i }

func buildPlan(cfg *janusv1alpha1.NetworkConfig, links []linkInfo, leases leaseSet) (*plan, error) {
	if err := netconfig.Validate(cfg); err != nil {
		return nil, err
	}
	byName := map[string]*linkInfo{}
	byMAC := map[string]*linkInfo{}
	byIndex := map[int]*linkInfo{}
	var physical []*linkInfo
	for i := range links {
		l := &links[i]
		byName[l.name] = l
		byIndex[l.index] = l
		if l.kind == kindPhysical {
			physical = append(physical, l)
			if l.mac != "" {
				byMAC[l.mac] = l
			}
		}
	}
	sort.Slice(physical, func(i, j int) bool { return physical[i].index < physical[j].index })

	p := &plan{lease: leases.kernel}

	// Nothing configured: DHCP, as the kernel's ip=dhcp did it - every
	// physical interface asks, the first to get a lease keeps it, and
	// the others go down. Nothing else is touched but VLANs and dummies
	// (none exist unless a trial made them, or a kernel booted without
	// the UKI's dummy.numdummies=0 its dummy0).
	if len(cfg.GetInterfaces()) == 0 {
		for _, l := range links {
			if l.kind == kindVLAN || l.kind == kindDummy {
				p.deleteLinks = append(p.deleteLinks, l)
			}
		}
		var winner *linkInfo
		for _, l := range physical {
			if leases.byMAC[l.mac] != nil {
				winner = l
				break
			}
		}
		if winner == nil {
			for i, l := range physical {
				p.ifaces = append(p.ifaces, ifPlan{name: l.name, mode: janusv1alpha1.AddressingMode_ADDRESSING_MODE_DHCP, existing: l, metric: autoMetric(i)})
			}
			return p, nil
		}
		ip, err := leasePlan(leases.byMAC[winner.mac], winner, winner.name, autoMetric(0), 0)
		if err != nil {
			return nil, err
		}
		p.ifaces = append(p.ifaces, ip)
		p.dhcp = winner.name
		for _, l := range physical {
			if l != winner {
				p.down = append(p.down, *l)
			}
		}
		return p, nil
	}

	// Physical interfaces, matched by MAC or name.
	final := map[string]*linkInfo{} // final name -> link
	claimed := map[int]string{}     // link index -> final name
	for i, ifc := range cfg.GetInterfaces() {
		if ifc.GetVlan() != nil || ifc.GetDummy() {
			continue
		}
		var l *linkInfo
		if m := ifc.GetMac(); m != "" {
			l = byMAC[normMAC(m)]
			if l == nil {
				return nil, fmt.Errorf("interface %s: no physical interface has MAC %s (%s)", ifc.GetName(), m, describe(physical))
			}
		} else {
			l = byName[ifc.GetName()]
			if l == nil || l.kind != kindPhysical {
				return nil, fmt.Errorf("interface %s: no such physical interface (%s)", ifc.GetName(), describe(physical))
			}
		}
		if other, ok := claimed[l.index]; ok {
			return nil, fmt.Errorf("interface %s: %s is already configured as %s", ifc.GetName(), l.name, other)
		}
		claimed[l.index] = ifc.GetName()
		final[ifc.GetName()] = l
		if l.name != ifc.GetName() {
			p.renames = append(p.renames, rename{from: l.name, to: ifc.GetName()})
		}

		metric := int(ifc.GetRouteMetric())
		if metric == 0 {
			metric = autoMetric(i)
		}
		switch ifc.GetMode() {
		case janusv1alpha1.AddressingMode_ADDRESSING_MODE_DHCP:
			// Up at once; its address, gateway and options come with its
			// lease - now if one is in hand, else when the client gets it.
			ip := ifPlan{name: ifc.GetName(), mode: ifc.GetMode(), existing: l, metric: metric, mtu: int(ifc.GetMtu())}
			if lease := leases.byMAC[l.mac]; lease != nil {
				var err error
				if ip, err = leasePlan(lease, l, ifc.GetName(), metric, int(ifc.GetMtu())); err != nil {
					return nil, err
				}
			}
			p.ifaces = append(p.ifaces, ip)
			p.dhcp = ifc.GetName()
		default:
			ip, err := specPlan(ifc, metric)
			if err != nil {
				return nil, err
			}
			ip.existing = l
			p.ifaces = append(p.ifaces, ip)
		}
	}
	// A rename's target name may be held only by a link that's renamed
	// away too (renames go through temporary names), or by a VLAN or a
	// dummy (deleted before renaming: the name is listed as physical).
	for _, r := range p.renames {
		l := byName[r.to]
		if l == nil || l.kind == kindVLAN || l.kind == kindDummy {
			continue
		}
		if _, renamedAway := claimed[l.index]; renamedAway {
			continue
		}
		return nil, fmt.Errorf("interface %s: the name is taken by %s, which the configuration doesn't list", r.to, l.name)
	}

	// VLANs.
	wantVLAN := map[string]bool{}
	parentsUp := map[int]bool{}
	for i, ifc := range cfg.GetInterfaces() {
		v := ifc.GetVlan()
		if v == nil {
			continue
		}
		parent := final[v.GetParent()]
		if parent == nil {
			// Not listed itself: an existing physical interface, kept up
			// without an address to carry the VLAN.
			parent = byName[v.GetParent()]
			if parent == nil || parent.kind != kindPhysical || claimed[parent.index] != "" {
				return nil, fmt.Errorf("interface %s: VLAN parent %s isn't a physical interface of this node (%s)", ifc.GetName(), v.GetParent(), describe(physical))
			}
			parentsUp[parent.index] = true
		}
		metric := int(ifc.GetRouteMetric())
		if metric == 0 {
			metric = autoMetric(i)
		}
		ip, err := specPlan(ifc, metric)
		if err != nil {
			return nil, err
		}
		ip.vlanParent, ip.vlanID = v.GetParent(), int(v.GetId())
		if l := byName[ifc.GetName()]; l != nil {
			switch {
			case l.kind == kindVLAN && l.parent == parent.index && l.vlanID == ip.vlanID:
				ip.existing = l
			case l.kind == kindVLAN:
				p.deleteLinks = append(p.deleteLinks, *l) // recreated below
			case l.kind == kindDummy:
				// Not listed as a dummy: deleted below, before the VLAN is
				// created.
			default:
				return nil, fmt.Errorf("interface %s: the name is taken by a %s interface", ifc.GetName(), l.kind)
			}
		}
		wantVLAN[ifc.GetName()] = true
		p.ifaces = append(p.ifaces, ip)
	}
	for _, l := range links {
		if l.kind == kindVLAN && !wantVLAN[l.name] {
			p.deleteLinks = append(p.deleteLinks, l)
		}
	}

	// Dummies: no parent, no link to match - created by name, kept while
	// listed (their addresses stay put across applies).
	wantDummy := map[string]bool{}
	for i, ifc := range cfg.GetInterfaces() {
		if !ifc.GetDummy() {
			continue
		}
		ip, err := specPlan(ifc, autoMetric(i))
		if err != nil {
			return nil, err
		}
		ip.dummy = true
		if l := byName[ifc.GetName()]; l != nil {
			switch l.kind {
			case kindDummy:
				ip.existing = l
			case kindVLAN:
				// Not listed as a VLAN: deleted above, before the dummy is
				// created.
			default:
				return nil, fmt.Errorf("interface %s: the name is taken by a %s interface", ifc.GetName(), l.kind)
			}
		}
		wantDummy[ifc.GetName()] = true
		p.ifaces = append(p.ifaces, ip)
	}
	for _, l := range links {
		if l.kind == kindDummy && !wantDummy[l.name] {
			p.deleteLinks = append(p.deleteLinks, l)
		}
	}

	// Parents kept up for their VLANs, and every other unlisted physical
	// interface down.
	for _, l := range physical {
		if _, ok := claimed[l.index]; ok {
			continue
		}
		if parentsUp[l.index] {
			p.ifaces = append([]ifPlan{{name: l.name, mode: janusv1alpha1.AddressingMode_ADDRESSING_MODE_NONE, existing: l}}, p.ifaces...)
			continue
		}
		p.down = append(p.down, *l)
	}
	return p, nil
}

// mainAddresses picks the node's main interface in p - the one its IPv4
// default route leaves by (the lowest metric among those with a
// gateway), else the DHCP lease's, else the one with an IPv6 gateway -
// and its addresses, one per family (primary). They come from the plan,
// not the live interface: keepalived's virtual addresses are never in
// it. None: the exporters listen on every address.
func mainAddresses(p *plan) []netip.Addr {
	var main *ifPlan
	lowest := func(ok func(*ifPlan) bool) {
		for i := range p.ifaces {
			if f := &p.ifaces[i]; ok(f) && (main == nil || f.metric < main.metric) {
				main = f
			}
		}
	}
	lowest(func(f *ifPlan) bool { return f.gw4.IsValid() })
	if main == nil && p.dhcp != "" {
		lowest(func(f *ifPlan) bool { return f.name == p.dhcp })
	}
	if main == nil {
		lowest(func(f *ifPlan) bool { return f.gw6.IsValid() })
	}
	if main == nil {
		return nil
	}
	var out []netip.Addr
	if a, ok := primary(main.addrs, main.gw4, false); ok {
		out = append(out, a)
	}
	if a, ok := primary(main.addrs, main.gw6, true); ok {
		out = append(out, a)
	}
	return out
}

// primary is an interface's address of one family (IPv6: a global one,
// not its link's): the one whose prefix holds the gateway - the address
// the kernel answers from -, else the first that isn't a single host's
// (a /32 or /128 is an anycast or service address, BGP's), else the
// first.
func primary(addrs []netip.Prefix, gw netip.Addr, v6 bool) (netip.Addr, bool) {
	var family []netip.Prefix
	for _, p := range addrs {
		if a := p.Addr(); a.Is6() == v6 && (!v6 || a.IsGlobalUnicast()) {
			family = append(family, p)
		}
	}
	if len(family) == 0 {
		return netip.Addr{}, false
	}
	if gw.IsValid() {
		for _, p := range family {
			if p.Contains(gw) {
				return p.Addr(), true
			}
		}
	}
	for _, p := range family {
		if !p.IsSingleIP() {
			return p.Addr(), true
		}
	}
	return family[0].Addr(), true
}

// leasePlan is interface l in DHCP mode under lease. The lease's MTU
// applies when the configuration sets none (mtu 0).
func leasePlan(lease *Lease, l *linkInfo, name string, metric, mtu int) (ifPlan, error) {
	addr, err := netip.ParsePrefix(lease.Address)
	if err != nil {
		return ifPlan{}, fmt.Errorf("DHCP lease: address %q: %w", lease.Address, err)
	}
	if mtu == 0 {
		mtu = lease.MTU
	}
	ip := ifPlan{name: name, mode: janusv1alpha1.AddressingMode_ADDRESSING_MODE_DHCP, existing: l, addrs: []netip.Prefix{addr}, metric: metric, mtu: mtu}
	if lease.Router != "" {
		if ip.gw4, err = netip.ParseAddr(lease.Router); err != nil {
			return ifPlan{}, fmt.Errorf("DHCP lease: router %q: %w", lease.Router, err)
		}
	}
	return ip, nil
}

func specPlan(ifc *janusv1alpha1.NetworkInterface, metric int) (ifPlan, error) {
	ip := ifPlan{name: ifc.GetName(), mode: ifc.GetMode(), metric: metric, mtu: int(ifc.GetMtu())}
	for _, a := range ifc.GetAddresses() {
		p, err := netip.ParsePrefix(a)
		if err != nil {
			return ifPlan{}, err // Validate already refuses this
		}
		ip.addrs = append(ip.addrs, p)
	}
	if g := ifc.GetGateway(); g != "" {
		ip.gw4, _ = netip.ParseAddr(g)
	}
	if g := ifc.GetGateway6(); g != "" {
		ip.gw6, _ = netip.ParseAddr(g)
	}
	return ip, nil
}

func normMAC(m string) string { return strings.ToLower(m) }

// describe lists the physical interfaces, for an error message that says
// what does exist.
func describe(physical []*linkInfo) string {
	if len(physical) == 0 {
		return "this node has no physical Ethernet interface"
	}
	var parts []string
	for _, l := range physical {
		parts = append(parts, fmt.Sprintf("%s %s", l.name, l.mac))
	}
	return "physical interfaces: " + strings.Join(parts, ", ")
}
