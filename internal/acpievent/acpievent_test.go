package acpievent

import (
	"encoding/binary"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// message builds what drivers/acpi/event.c multicasts: a netlink header
// of family, a genetlink header (cmd, version 1) and one attribute
// holding struct acpi_genl_event.
func message(family uint16, cmd uint8, class, busID string, typ, data uint32) []byte {
	ev := make([]byte, eventSize)
	copy(ev[:classLen], class)
	copy(ev[classLen:classLen+busIDLen], busID)
	binary.NativeEndian.PutUint32(ev[typeOff:], typ)
	binary.NativeEndian.PutUint32(ev[typeOff+4:], data)
	attr := make([]byte, 4, 4+len(ev))
	binary.NativeEndian.PutUint16(attr[0:], uint16(4+len(ev)))
	binary.NativeEndian.PutUint16(attr[2:], attrEvent)
	attr = append(attr, ev...)
	payload := append([]byte{cmd, 1, 0, 0}, attr...)
	hdr := make([]byte, unix.SizeofNlMsghdr)
	binary.NativeEndian.PutUint32(hdr[0:], uint32(unix.SizeofNlMsghdr+len(payload)))
	binary.NativeEndian.PutUint16(hdr[4:], family)
	binary.NativeEndian.PutUint32(hdr[8:], 7) // seq
	return append(hdr, payload...)
}

func TestParseMessages(t *testing.T) {
	const family = 0x1a
	b := message(family, cmdEvent, "button/power", "LNXPWRBN:00", 0x80, 1)
	// Two in one receive: the second a power button device's.
	b = append(b, message(family, cmdEvent, "button/power", "PNP0C0C:00", 0x80, 3)...)
	// Another family's message, another command: skipped.
	b = append(b, message(family+1, cmdEvent, "button/power", "X", 0x80, 1)...)
	b = append(b, message(family, 2, "button/power", "Y", 0x80, 1)...)
	b = append(b, message(family, cmdEvent, "ac_adapter", "ACPI0003:00", 0x80, 0)...)
	evs, err := parseMessages(b, family)
	if err != nil {
		t.Fatal(err)
	}
	want := []Event{
		{"button/power", "LNXPWRBN:00", 0x80, 1},
		{"button/power", "PNP0C0C:00", 0x80, 3},
		{"ac_adapter", "ACPI0003:00", 0x80, 0},
	}
	if len(evs) != len(want) {
		t.Fatalf("got %v, want %v", evs, want)
	}
	for i := range want {
		if evs[i] != want[i] {
			t.Errorf("event %d: %v, want %v", i, evs[i], want[i])
		}
	}
	if !evs[0].PowerButton() || !evs[1].PowerButton() || evs[2].PowerButton() {
		t.Error("PowerButton")
	}
	if got := evs[0].String(); got != "button/power LNXPWRBN:00 0x80 1" {
		t.Errorf("String: %q", got)
	}
}

// TestParseEventFull: names filling their arrays (no NUL) stay whole and
// don't run into the next field.
func TestParseEventFull(t *testing.T) {
	class := strings.Repeat("c", classLen)
	bus := strings.Repeat("b", busIDLen)
	evs, err := parseMessages(message(9, cmdEvent, class, bus, 1, 2), 9)
	if err != nil || len(evs) != 1 || evs[0].DeviceClass != class || evs[0].BusID != bus || evs[0].Type != 1 || evs[0].Data != 2 {
		t.Fatalf("%v %v", evs, err)
	}
}

func TestParseShortEvent(t *testing.T) {
	b := message(9, cmdEvent, "button/power", "LNXPWRBN:00", 0x80, 1)
	// Cut the event's last field: the attribute and message lengths say so.
	b = b[:len(b)-4]
	binary.NativeEndian.PutUint32(b[0:], uint32(len(b)))
	binary.NativeEndian.PutUint16(b[unix.SizeofNlMsghdr+4:], uint16(4+eventSize-4))
	if _, err := parseMessages(b, 9); err == nil {
		t.Fatal("a short event parsed")
	}
}
