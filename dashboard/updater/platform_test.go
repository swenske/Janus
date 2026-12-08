package main

import (
	"reflect"
	"testing"
)

// /proc/self/status as a container sees it: only the lines around CapEff
// matter.
func procStatus(capEff string) string {
	return "Name:\tjanus-controller-updater\nUid:\t0\t0\t0\t0\nCapInh:\t0000000000000000\nCapPrm:\t" + capEff + "\nCapEff:\t" + capEff + "\nCapBnd:\t" + capEff + "\nNoNewPrivs:\t1\n"
}

func TestMissingCapabilities(t *testing.T) {
	for _, c := range []struct {
		name, capEff string
		want         []string
	}{
		// Docker's default set: CHOWN DAC_OVERRIDE FOWNER FSETID KILL
		// SETGID SETUID SETPCAP NET_BIND_SERVICE NET_RAW SYS_CHROOT MKNOD
		// AUDIT_WRITE SETFCAP - what the lab and CI ran.
		{"Docker's default", "00000000a80425fb", nil},
		// cap_drop: [ALL] alone, the docs' service before #818.
		{"cap_drop ALL", "0000000000000000", []string{"CHOWN", "DAC_OVERRIDE", "FOWNER"}},
		// cap_drop: [ALL] + cap_add: [CHOWN, DAC_OVERRIDE, FOWNER].
		{"the three added back", "000000000000000b", nil},
		{"FOWNER forgotten", "0000000000000003", []string{"FOWNER"}},
		{"a privileged container", "000001ffffffffff", nil},
	} {
		if got := missingCapabilities(procStatus(c.capEff)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s (%s): %v, want %v", c.name, c.capEff, got, c.want)
		}
	}
	// Nothing to read, nothing to say.
	for _, status := range []string{"", "Name:\tx\n", "CapEff:\tnot hex\n"} {
		if got := missingCapabilities(status); got != nil {
			t.Errorf("%q: %v", status, got)
		}
	}
}
