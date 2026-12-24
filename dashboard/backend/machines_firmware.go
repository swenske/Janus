package main

import (
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// What a machine's firmware says while the Controller waits for its node
// (#954). A firmware that can't load or start what it boots says so
// once, on the serial console, two or three seconds after the machine
// starts - with Secure Boot on and an image it doesn't trust: "BdsDxe:
// failed to load Boot0001 … : Access Denied" - then waits at its boot
// menu without another word. A console gives only what is printed while
// someone reads it, and the hypervisor keeps no history of it: so the
// Controller reads it itself from the start on, and the failure of what
// it was doing carries those words - whether a page had the console open
// or not.

// firmwareFailedRe is how OVMF's boot manager says it (edk2's
// PlatformBmPrintScLib), for each boot option it gives up on.
var firmwareFailedRe = regexp.MustCompile(`BdsDxe: failed to (?:load|start) .+`)

// firmwareRetry is the wait before a console that closed, or couldn't be
// opened yet, is opened again: a machine being started has none for a
// moment ("domain is not running", then "PTY device is not yet
// assigned"), and the firmware spoke as little as 1.7 s after that
// (measured on libvirt, controller-secureboot-test).
var firmwareRetry = 250 * time.Millisecond

const (
	maxFirmwareLines = 3
	maxFirmwareLine  = 300
)

// firmwareEar keeps what a firmware said of the boot options it couldn't
// load or start.
type firmwareEar struct {
	mu   sync.Mutex
	said []string
}

// hear takes in one line of the console.
func (f *firmwareEar) hear(line string) {
	s := strings.TrimSpace(firmwareFailedRe.FindString(line))
	if s == "" {
		return
	}
	if len(s) > maxFirmwareLine {
		s = strings.ToValidUTF8(s[:maxFirmwareLine], "") + "…"
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.said) < maxFirmwareLines && !slices.Contains(f.said, s) {
		f.said = append(f.said, s)
	}
}

// words is what was heard, to end a failure's sentence with: "" when the
// firmware said nothing of the kind, else " - its firmware said: …" and,
// with Secure Boot on, what a refusal means there.
func (f *firmwareEar) words(secureBoot bool) string {
	f.mu.Lock()
	said := slices.Clone(f.said)
	f.mu.Unlock()
	if len(said) == 0 {
		return ""
	}
	out := " - its firmware said: " + strings.Join(said, "; ")
	if secureBoot && slices.ContainsFunc(said, firmwareRefused) {
		out += " (with Secure Boot on, an image that isn't signed by a certificate its variables trust)"
	}
	return out
}

// firmwareRefused: the firmware didn't fail to find or read the image,
// it refused it - what UEFI answers for an image Secure Boot rejects.
func firmwareRefused(line string) bool {
	return strings.HasSuffix(line, ": Access Denied") || strings.HasSuffix(line, ": Security Violation")
}

// hearFirmware reads the machine id's console - opened again whenever it
// closes or can't be opened yet - until stop is called; the console is
// shared with every other reader (consoleHub).
func (r *machineRunner) hearFirmware(id string) (ear *firmwareEar, stop func()) {
	ear = &firmwareEar{}
	lines := &consoleLines{line: ear.hear}
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			m, ok := r.a.machines.Get(id)
			if !ok {
				return
			}
			open, err := r.a.machineConsole(m)
			if err != nil {
				return
			}
			sub := r.a.consoles.subscribe(id, open, lines)
			select {
			case err := <-sub.done:
				_ = err // closed, or not there yet: opened again below, whatever why
			case <-quit:
				r.a.consoles.unsubscribe(sub)
				return
			case <-r.quit:
				r.a.consoles.unsubscribe(sub)
				return
			}
			select {
			case <-time.After(firmwareRetry):
			case <-quit:
				return
			case <-r.quit:
				return
			}
		}
	}()
	var once sync.Once
	return ear, func() {
		once.Do(func() { close(quit) })
		<-done
	}
}
