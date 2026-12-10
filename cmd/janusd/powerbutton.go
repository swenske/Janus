package main

import (
	"errors"
	"log"
	"time"

	"github.com/swenske/Janus/internal/acpievent"
	"github.com/swenske/Janus/internal/api"
	"github.com/swenske/Janus/internal/haproxy"
)

// watchPowerButton powers the node off when its power button is pressed:
// the ACPI event a hypervisor's shutdown sends a guest without an agent
// (virsh shutdown, libvirt-guests, Proxmox VE's Shutdown, QEMU's
// system_powerdown), through the same steps as the Shutdown RPC
// (api.PowerButton, #828). Before, nothing listened: the hypervisor
// waited for its timeout, then killed the node. -manage-host only - a
// janusd running natively must never power its host off.
func watchPowerButton(h *haproxy.Manager) {
	l, err := acpievent.Listen()
	if errors.Is(err, acpievent.ErrNoACPI) {
		log.Printf("power button: not watched - %v", err)
		return
	}
	if err != nil {
		log.Printf("power button: not watched: %v", err)
		return
	}
	log.Printf("power button: watched (ACPI events)")
	failures := 0
	for {
		evs, err := l.Read()
		if err != nil {
			// ENOBUFS (events lost to a full buffer) or a message that
			// didn't parse: the socket goes on. Anything else repeating
			// would spin: give up after a few.
			log.Printf("power button: %v", err)
			if failures++; failures >= 10 {
				log.Printf("power button: no longer watched")
				_ = l.Close()
				return
			}
			time.Sleep(time.Second)
			continue
		}
		failures = 0
		for _, e := range evs {
			if e.PowerButton() {
				go api.PowerButton(h, e.BusID)
			}
		}
	}
}
