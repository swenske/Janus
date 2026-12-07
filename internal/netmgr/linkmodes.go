package netmgr

// An interface's link - speed, duplex, auto-negotiation - as its driver
// reports it, what `ethtool NAME` shows: ethtool's LINKMODES_GET over
// generic netlink (CONFIG_ETHTOOL_NETLINK). Read for NetworkStatus only;
// nothing is ever set (#790).

import (
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"

	janusv1alpha1 "github.com/swenske/Janus/gen/janus/v1alpha1"
)

// linkModes is what an interface's driver says of its link.
type linkModes struct {
	speedMbps   uint32 // 0: unknown
	duplex      janusv1alpha1.LinkDuplex
	negotiation janusv1alpha1.LinkNegotiation
}

// From include/uapi/linux/ethtool.h (x/sys/unix has no names for them).
const (
	linkModeAutonegBit = 6 // ETHTOOL_LINK_MODE_Autoneg_BIT
	autonegEnable      = 1 // AUTONEG_ENABLE
	duplexHalf         = 0 // DUPLEX_HALF
	duplexFull         = 1 // DUPLEX_FULL
	// NLA_TYPE_MASK (linux/netlink.h): an attribute's type without its
	// NLA_F_NESTED and NLA_F_NET_BYTEORDER flags.
	nlaTypeMask = 0x3fff
)

// ethtoolFamily is the ethtool generic netlink family's ID, looked up
// once: a kernel without it never gets one.
var ethtoolFamily = sync.OnceValues(func() (uint16, error) {
	f, err := netlink.GenlFamilyGet(unix.ETHTOOL_GENL_NAME)
	if err != nil {
		return 0, err
	}
	return f.ID, nil
})

// readLinkModes asks the kernel for the link of the interface at index.
// An error is a driver with nothing to say (EOPNOTSUPP: loopback, dummy)
// or a kernel that can't be asked.
func readLinkModes(index int) (linkModes, error) {
	family, err := ethtoolFamily()
	if err != nil {
		return linkModes{}, err
	}
	req := nl.NewNetlinkRequest(int(family), unix.NLM_F_REQUEST)
	req.AddData(&nl.Genlmsg{Command: unix.ETHTOOL_MSG_LINKMODES_GET, Version: unix.ETHTOOL_GENL_VERSION})
	// The kernel validates strictly: a nested attribute says it is one.
	header := nl.NewRtAttr(unix.ETHTOOL_A_LINKMODES_HEADER|unix.NLA_F_NESTED, nil)
	header.AddRtAttr(unix.ETHTOOL_A_HEADER_DEV_INDEX, nl.Uint32Attr(uint32(index))) //nolint:gosec // G115: an interface index is positive
	header.AddRtAttr(unix.ETHTOOL_A_HEADER_FLAGS, nl.Uint32Attr(unix.ETHTOOL_FLAG_COMPACT_BITSETS))
	req.AddData(header)
	msgs, err := req.Execute(unix.NETLINK_GENERIC, 0)
	if err != nil {
		return linkModes{}, err
	}
	if len(msgs) != 1 {
		return linkModes{}, fmt.Errorf("ethtool: %d answers to one LINKMODES_GET", len(msgs))
	}
	return parseLinkModes(msgs[0])
}

// parseLinkModes reads a LINKMODES_GET_REPLY: its generic netlink header,
// then its attributes - bitsets in their compact form.
func parseLinkModes(msg []byte) (linkModes, error) {
	if len(msg) < nl.SizeofGenlmsg {
		return linkModes{}, errors.New("ethtool: short LINKMODES_GET reply")
	}
	attrs, err := nl.ParseRouteAttr(msg[nl.SizeofGenlmsg:])
	if err != nil {
		return linkModes{}, fmt.Errorf("ethtool: LINKMODES_GET reply: %w", err)
	}
	var (
		m            linkModes
		autoneg      bool
		canNegotiate bool
		native       = nl.NativeEndian()
	)
	for _, a := range attrs {
		switch a.Attr.Type & nlaTypeMask {
		case unix.ETHTOOL_A_LINKMODES_SPEED:
			// SPEED_UNKNOWN is -1.
			if len(a.Value) >= 4 {
				if s := native.Uint32(a.Value); s != math.MaxUint32 {
					m.speedMbps = s
				}
			}
		case unix.ETHTOOL_A_LINKMODES_DUPLEX:
			if len(a.Value) >= 1 {
				switch a.Value[0] {
				case duplexFull:
					m.duplex = janusv1alpha1.LinkDuplex_LINK_DUPLEX_FULL
				case duplexHalf:
					m.duplex = janusv1alpha1.LinkDuplex_LINK_DUPLEX_HALF
				}
			}
		case unix.ETHTOOL_A_LINKMODES_AUTONEG:
			autoneg = len(a.Value) >= 1 && a.Value[0] == autonegEnable
		case unix.ETHTOOL_A_LINKMODES_OURS:
			// Its value is what this end advertises, its mask what the
			// device supports: auto-negotiation among them or not.
			canNegotiate = bitsetMasks(a.Value, linkModeAutonegBit)
		}
	}
	switch {
	case autoneg:
		m.negotiation = janusv1alpha1.LinkNegotiation_LINK_NEGOTIATION_NEGOTIATED
	case canNegotiate:
		m.negotiation = janusv1alpha1.LinkNegotiation_LINK_NEGOTIATION_FORCED
	default:
		m.negotiation = janusv1alpha1.LinkNegotiation_LINK_NEGOTIATION_FIXED
	}
	return m, nil
}

// bitsetMasks reports whether a compact ethtool bitset's mask has bit
// set: ETHTOOL_A_BITSET_MASK, an array of host-endian 32-bit words.
func bitsetMasks(b []byte, bit int) bool {
	attrs, err := nl.ParseRouteAttr(b)
	if err != nil {
		return false
	}
	word := bit / 32
	for _, a := range attrs {
		if a.Attr.Type&nlaTypeMask == unix.ETHTOOL_A_BITSET_MASK && len(a.Value) >= 4*(word+1) {
			return nl.NativeEndian().Uint32(a.Value[4*word:])&(1<<(bit%32)) != 0
		}
	}
	return false
}
