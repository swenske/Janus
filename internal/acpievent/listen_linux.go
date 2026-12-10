package acpievent

import (
	"errors"
	"fmt"
	"os"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// Listener receives the ACPI events.
type Listener struct {
	fd     int
	family uint16
	buf    []byte
}

// Listen joins the ACPI events' multicast group. ErrNoACPI when the
// kernel has none.
func Listen() (*Listener, error) {
	f, err := netlink.GenlFamilyGet(familyName)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, ErrNoACPI
		}
		return nil, fmt.Errorf("the %s family: %w", familyName, err)
	}
	var group uint32
	for _, g := range f.Groups {
		if g.Name == groupName {
			group = g.ID
		}
	}
	if group == 0 {
		return nil, fmt.Errorf("the %s family has no %s group", familyName, groupName)
	}
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_GENERIC)
	if err != nil {
		return nil, os.NewSyscallError("socket", err)
	}
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		unix.Close(fd)
		return nil, os.NewSyscallError("bind", err)
	}
	// A group's ID is the kernel's to choose, often above the 32 bind's
	// bitmask can name: joined by its number.
	if err := unix.SetsockoptInt(fd, unix.SOL_NETLINK, unix.NETLINK_ADD_MEMBERSHIP, int(group)); err != nil {
		unix.Close(fd)
		return nil, os.NewSyscallError("join "+groupName, err)
	}
	return &Listener{fd: fd, family: f.ID, buf: make([]byte, os.Getpagesize())}, nil
}

// Read waits for the next events. A receive buffer that overflowed
// (ENOBUFS) lost events but the socket goes on: Read says so and the
// next call waits again.
func (l *Listener) Read() ([]Event, error) {
	for {
		n, _, err := unix.Recvfrom(l.fd, l.buf, 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return nil, os.NewSyscallError("recvfrom", err)
		}
		return parseMessages(l.buf[:n], l.family)
	}
}

// Close closes the socket.
func (l *Listener) Close() error { return unix.Close(l.fd) }
