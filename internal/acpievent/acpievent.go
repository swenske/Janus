// Package acpievent reads the kernel's ACPI events - a power button's
// press above all - the way acpid does: from the generic netlink family
// the ACPI core multicasts them on (drivers/acpi/event.c, "acpi_event",
// group "acpi_mc_group"). The button driver sends one for every press
// (acpi_button_notify), the fixed-hardware button QEMU's machines have
// (LNXPWRBN) as well as a PNP0C0C device, so this needs no kernel option
// beyond CONFIG_ACPI_BUTTON - no evdev, no input device to find.
//
// The hypervisor's "shutdown" without a guest agent is that press:
// virsh shutdown, libvirt-guests at the host's shutdown, Proxmox VE's
// Shutdown, QEMU's system_powerdown (#828).
package acpievent

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"

	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

// The family and its group, as drivers/acpi/event.c names them.
const (
	familyName = "acpi_event"
	groupName  = "acpi_mc_group"
	cmdEvent   = 1 // ACPI_GENL_CMD_EVENT
	attrEvent  = 1 // ACPI_GENL_ATTR_EVENT
)

// PowerButtonClass is a power button's device class (ACPI_BUTTON_CLASS
// "button" + "/power").
const PowerButtonClass = "button/power"

// Event is one ACPI event: struct acpi_genl_event.
type Event struct {
	// DeviceClass is what sent it: "button/power", "button/sleep",
	// "button/lid", "ac_adapter", "battery"...
	DeviceClass string
	// BusID is the device: "LNXPWRBN:00" for the fixed-hardware power
	// button, "PNP0C0C:00" for a power button device.
	BusID string
	// Type is the ACPI notification: 0x80 (status change) for a press.
	Type uint32
	// Data is the device's own: a button counts its presses.
	Data uint32
}

// PowerButton says whether e is a power button's press.
func (e Event) PowerButton() bool { return e.DeviceClass == PowerButtonClass }

func (e Event) String() string {
	return fmt.Sprintf("%s %s %#x %d", e.DeviceClass, e.BusID, e.Type, e.Data)
}

// struct acpi_genl_event: char device_class[20], char bus_id[15], then
// two u32 aligned on 4 - 44 bytes.
const (
	classLen  = 20
	busIDLen  = 15
	typeOff   = 36
	eventSize = 44
)

// parseEvent reads struct acpi_genl_event, in the host's byte order.
func parseEvent(b []byte) (Event, error) {
	if len(b) < eventSize {
		return Event{}, fmt.Errorf("an ACPI event of %d bytes, %d expected", len(b), eventSize)
	}
	return Event{
		DeviceClass: cstring(b[:classLen]),
		BusID:       cstring(b[classLen : classLen+busIDLen]),
		Type:        binary.NativeEndian.Uint32(b[typeOff:]),
		Data:        binary.NativeEndian.Uint32(b[typeOff+4:]),
	}, nil
}

func cstring(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

// nlaTypeMask leaves an attribute's flags out of its type.
const nlaTypeMask = ^uint16(unix.NLA_F_NESTED | unix.NLA_F_NET_BYTEORDER)

// parseMessages reads the events a receive returned: netlink messages of
// family, each a genetlink header and its attributes. Other messages -
// another family's, another command - are skipped.
func parseMessages(b []byte, family uint16) ([]Event, error) {
	msgs, err := syscall.ParseNetlinkMessage(b)
	if err != nil {
		return nil, err
	}
	var out []Event
	for _, m := range msgs {
		if m.Header.Type != family || len(m.Data) < nl.SizeofGenlmsg {
			continue
		}
		if g := nl.DeserializeGenlmsg(m.Data); g.Command != cmdEvent {
			continue
		}
		attrs, err := nl.ParseRouteAttr(m.Data[nl.SizeofGenlmsg:])
		if err != nil {
			return out, err
		}
		for _, a := range attrs {
			if a.Attr.Type&nlaTypeMask != attrEvent {
				continue
			}
			e, err := parseEvent(a.Value)
			if err != nil {
				return out, err
			}
			out = append(out, e)
		}
	}
	return out, nil
}

// ErrNoACPI: the kernel has no ACPI event family - no ACPI (a Raspberry
// Pi's device tree), or a kernel built without it.
var ErrNoACPI = errors.New("the kernel sends no ACPI events (no acpi_event netlink family)")
