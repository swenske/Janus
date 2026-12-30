package haproxy

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/swenske/Janus/internal/events"
	"github.com/swenske/Janus/internal/sockdiag"
)

// A start refused once HAProxy is binding - a port another socket holds,
// which `haproxy -c` can't see: it doesn't bind - isn't harmless to the
// process it was to replace (#971). For the new one to bind, the previous
// one paused its listeners; told to resume, it gets its TCP ones back,
// not always the others: an abns@ name is unbound by the pause and may
// still be the exiting process's at that instant, and a UNIX socket's
// path now leads to the socket the new process bound there. HAProxy tries
// once, and says nothing of the latter. So janusd compares: what the
// previous process listened on before the start, and after it.

// resumeTimeout bounds how long a refused start waits for the previous
// process to listen again: it resumes within milliseconds, or never - and
// serves less meanwhile. One slower than that is only replaced for
// nothing.
const resumeTimeout = 300 * time.Millisecond

// listeners is what a process listens on: how many sockets by address -
// "10.0.0.1:443", "abns@name", "unix@/path". HAProxy opens several on one
// address (shards).
type listeners map[string]int

// boundName is the name HAProxy binds a UNIX socket under before it
// renames it into place - what the kernel goes on showing.
var boundName = regexp.MustCompile(`\.[0-9]+\.tmp$`)

// listenersOfPID lists what process pid listens on, nil if it can't be
// told.
func listenersOfPID(pid int) listeners {
	inodes := socketInodes(pid)
	if len(inodes) == 0 {
		return nil
	}
	out := listeners{}
	add := func(inode, addr string) {
		if inodes["socket:["+inode+"]"] {
			out[addr]++
		}
	}
	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		if err := sockdiag.TCP(family, sockdiag.States(sockdiag.Listen), func(s sockdiag.Socket) {
			add(strconv.FormatUint(uint64(s.Inode), 10), s.Src.String())
		}); err != nil {
			return nil
		}
	}
	data, err := os.ReadFile(filepath.Join(ProcRoot, "net/unix"))
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(string(data), "\n") {
		if inode, addr, ok := unixListener(line); ok {
			add(inode, addr)
		}
	}
	return out
}

// unixListener reads one line of /proc/net/unix: "Num RefCount Protocol
// Flags Type St Inode Path", a named socket that listens.
func unixListener(line string) (inode, addr string, ok bool) {
	f := strings.Fields(line)
	if len(f) < 8 {
		return "", "", false
	}
	const acceptcon = 1 << 16 // __SO_ACCEPTCON
	if flags, err := strconv.ParseUint(f[3], 16, 32); err != nil || flags&acceptcon == 0 {
		return "", "", false
	}
	// The path is the rest of the line, spaces included.
	_, path, _ := strings.Cut(line, " "+f[6]+" ")
	if name, abstract := strings.CutPrefix(path, "@"); abstract {
		// HAProxy's abns@ names fill the address with NULs, shown as @.
		return f[6], "abns@" + strings.TrimRight(name, "@"), true
	}
	return f[6], "unix@" + boundName.ReplaceAllString(path, ""), true
}

// lostListeners is what had says and pid no longer listens on, sorted -
// with a UNIX socket's path no process answers behind. Nil had (it
// couldn't be told) loses nothing.
func lostListeners(had listeners, pid int) []string {
	if len(had) == 0 {
		return nil
	}
	has := listenersOfPID(pid)
	var lost []string
	for addr, n := range had {
		path, isPath := strings.CutPrefix(addr, "unix@")
		if has[addr] < n || isPath && !answers(path) {
			lost = append(lost, addr)
		}
	}
	slices.Sort(lost)
	return lost
}

// answers reports whether a process accepts connections at path: only a
// path that leads to no listening socket says no.
func answers(path string) bool {
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return !errors.Is(err, unix.ECONNREFUSED) && !errors.Is(err, unix.ENOENT)
	}
	_ = conn.Close()
	return true
}

// waitResumed waits for HAProxy pid, whose replacement was refused, to
// listen on all it had again, and returns what it hasn't after
// resumeTimeout. Called with mu held.
func waitResumed(had listeners, pid int) []string {
	for deadline := time.Now().Add(resumeTimeout); ; {
		lost := lostListeners(had, pid)
		if len(lost) == 0 || !time.Now().Before(deadline) {
			return lost
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// startAgain starts HAProxy again after a refused start (se) that cost
// the running process listeners, with the configuration on disk - the
// one it ran, put back by then -, and tells it in se's output.
func (m *Manager) startAgain(se *StartError) {
	lost := strings.Join(se.Lost, ", ")
	if err := m.startOrReload(true); err != nil {
		// startLocked planned the next try (restart.go).
		log.Printf("haproxy: the refused start cost the running process its listeners on %s, and starting HAProxy again failed: %v", lost, err)
		se.Output = append(se.Output, fmt.Sprintf("janusd: the previous HAProxy lost its listeners on %s, and starting it again with the previous configuration failed: %v - janusd keeps trying", lost, err))
		return
	}
	pid := m.Pid()
	log.Printf("haproxy: the refused start cost the running process its listeners on %s: started again with the previous configuration (pid %d)", lost, pid)
	events.Publish("haproxy.restarted", map[string]any{"pid": pid, "lost_listeners": se.Lost})
	se.Output = append(se.Output, fmt.Sprintf("janusd: the previous HAProxy lost its listeners on %s: started again with the previous configuration", lost))
	se.Lost = nil
}
