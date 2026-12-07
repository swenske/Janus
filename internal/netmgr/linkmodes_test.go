package netmgr

import (
	"testing"

	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"

	janusv1alpha1 "github.com/swenske/Janus/gen/janus/v1alpha1"
)

// reply builds a LINKMODES_GET_REPLY the way the kernel does
// (net/ethtool/linkmodes.c): the header, then autoneg, our compact
// bitset (value = advertised, mask = supported), speed and duplex.
func reply(autoneg uint8, supported []uint32, speed uint32, duplex uint8) []byte {
	msg := (&nl.Genlmsg{Command: unix.ETHTOOL_MSG_LINKMODES_GET_REPLY, Version: unix.ETHTOOL_GENL_VERSION}).Serialize()
	header := nl.NewRtAttr(unix.ETHTOOL_A_LINKMODES_HEADER|unix.NLA_F_NESTED, nil)
	header.AddRtAttr(unix.ETHTOOL_A_HEADER_DEV_INDEX, nl.Uint32Attr(2))
	header.AddRtAttr(unix.ETHTOOL_A_HEADER_DEV_NAME, nl.ZeroTerminated("eth0"))
	msg = append(msg, header.Serialize()...)
	msg = append(msg, nl.NewRtAttr(unix.ETHTOOL_A_LINKMODES_AUTONEG, nl.Uint8Attr(autoneg)).Serialize()...)
	ours := nl.NewRtAttr(unix.ETHTOOL_A_LINKMODES_OURS|unix.NLA_F_NESTED, nil)
	ours.AddRtAttr(unix.ETHTOOL_A_BITSET_SIZE, nl.Uint32Attr(uint32(32*len(supported))))
	words := func(ws []uint32) []byte {
		var b []byte
		for _, w := range ws {
			b = append(b, nl.Uint32Attr(w)...)
		}
		return b
	}
	ours.AddRtAttr(unix.ETHTOOL_A_BITSET_VALUE, words(supported))
	ours.AddRtAttr(unix.ETHTOOL_A_BITSET_MASK, words(supported))
	msg = append(msg, ours.Serialize()...)
	msg = append(msg, nl.NewRtAttr(unix.ETHTOOL_A_LINKMODES_SPEED, nl.Uint32Attr(speed)).Serialize()...)
	msg = append(msg, nl.NewRtAttr(unix.ETHTOOL_A_LINKMODES_DUPLEX, nl.Uint8Attr(duplex)).Serialize()...)
	return msg
}

func TestParseLinkModes(t *testing.T) {
	const (
		unknownSpeed  = 0xffffffff // SPEED_UNKNOWN
		unknownDuplex = 0xff       // DUPLEX_UNKNOWN
		// e1000's copper modes: 10/100 half+full (bits 0-3), 1000 full
		// (5), Autoneg (6), TP (7).
		e1000 = 0b1110_1111
	)
	for _, c := range []struct {
		name string
		msg  []byte
		want linkModes
	}{
		{"e1000, negotiated", reply(1, []uint32{e1000, 0, 0}, 1000, 1),
			linkModes{1000, janusv1alpha1.LinkDuplex_LINK_DUPLEX_FULL, janusv1alpha1.LinkNegotiation_LINK_NEGOTIATION_NEGOTIATED}},
		{"e1000 without carrier: still negotiating", reply(1, []uint32{e1000}, unknownSpeed, unknownDuplex),
			linkModes{0, janusv1alpha1.LinkDuplex_LINK_DUPLEX_UNSPECIFIED, janusv1alpha1.LinkNegotiation_LINK_NEGOTIATION_NEGOTIATED}},
		{"forced 100 half", reply(0, []uint32{e1000}, 100, 0),
			linkModes{100, janusv1alpha1.LinkDuplex_LINK_DUPLEX_HALF, janusv1alpha1.LinkNegotiation_LINK_NEGOTIATION_FORCED}},
		{"virtio given a speed: fixed", reply(0, nil, 10000, 1),
			linkModes{10000, janusv1alpha1.LinkDuplex_LINK_DUPLEX_FULL, janusv1alpha1.LinkNegotiation_LINK_NEGOTIATION_FIXED}},
		{"virtio given none", reply(0, nil, unknownSpeed, unknownDuplex),
			linkModes{0, janusv1alpha1.LinkDuplex_LINK_DUPLEX_UNSPECIFIED, janusv1alpha1.LinkNegotiation_LINK_NEGOTIATION_FIXED}},
		{"autoneg supported only above the first word", reply(0, []uint32{0b1000_0000, 1}, 10000, 1),
			linkModes{10000, janusv1alpha1.LinkDuplex_LINK_DUPLEX_FULL, janusv1alpha1.LinkNegotiation_LINK_NEGOTIATION_FIXED}},
	} {
		got, err := parseLinkModes(c.msg)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
	if _, err := parseLinkModes([]byte{4, 1}); err == nil {
		t.Error("a short reply: no error")
	}
}
