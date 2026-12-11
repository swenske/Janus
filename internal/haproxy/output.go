package haproxy

import (
	"io"
	"log"
	"os"

	"golang.org/x/sys/unix"
)

// outputPipeBytes is the capacity of the pipe HAProxy prints into (its
// stdout and stderr): 1 MiB, the most Linux lets a process ask for
// without CAP_SYS_RESOURCE (fs.pipe-max-size). HAProxy never waits for a
// full pipe - it drops the line (src/fd.c, fd_write_frag_line) - so this
// is what holds its access logs while janusd is held back a moment:
// about 7 000 lines of 150 bytes, where the kernel's default 64 KiB held
// 440. The kernel takes the memory only for the lines that wait.
//
// It does nothing for the other way HAProxy drops lines: two of its
// threads writing at once, the one that can't take the pipe's lock gives
// up after a few tries.
const outputPipeBytes = 1 << 20

// startOutput opens the pipe HAProxy's stdout and stderr go to - sized
// outputPipeBytes when the kernel allows it - and copies what comes out
// of it to out. start starts HAProxy with the pipe's writing end; the
// returned channel then gets the copy's error once HAProxy and every
// process it left behind have closed their end: what it printed last is
// in out by then. HAProxy not started, the channel is nil.
func (m *Manager) startOutput(out io.Writer, start func(w *os.File) error) (<-chan error, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	if _, err := unix.FcntlInt(w.Fd(), unix.F_SETPIPE_SZ, outputPipeBytes); err != nil {
		m.pipeWarn.Do(func() {
			log.Printf("haproxy: its output pipe stays at the kernel's default size (%v): it drops more log lines whenever janusd is held back", err)
		})
	}
	err = start(w)
	_ = w.Close() // HAProxy holds its own copy: its exit ends the copy
	if err != nil {
		_ = r.Close()
		return nil, err
	}
	copied := make(chan error, 1)
	go func() {
		_, err := io.Copy(out, r)
		// A writer that failed stops the copy: HAProxy's next lines fail
		// at once (EPIPE) rather than fill the pipe - as with os/exec's
		// own pipe.
		_ = r.Close()
		copied <- err
	}()
	return copied, nil
}
