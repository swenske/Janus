package proxmox

import (
	"context"
	"errors"
	"testing"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
)

// A machine's Shut down is Proxmox VE's own (status/shutdown: the guest
// agent when the VM has it, else the ACPI power button), asked without
// waiting for its task - which gives up after shutdownTimeout and
// leaves the machine running, never forcing it off. A stopped machine
// is left alone.
func TestShutdownThroughTheAPI(t *testing.T) {
	ctx := context.Background()
	pve := &efiPVE{status: "running", cfg: map[string]any{
		"name":        "janus-lb1",
		"description": "Janus node lb1, created by a Janus Controller - change it there, not here.\n\njanus-controller=ctl1 janus-machine=m1"}}
	d := efiDriver(t, pve)
	ref := hypervisor.MachineRef{MachineID: "m1", UUID: "101", Name: "janus-lb1"}

	if err := d.Power(ctx, ref, hypervisor.PowerShutdown); err != nil {
		t.Fatal(err)
	}
	pve.mu.Lock()
	if len(pve.shutdowns) != 1 {
		t.Fatalf("status/shutdown called %d times, want once", len(pve.shutdowns))
	}
	got := pve.shutdowns[0]
	if got.Get("timeout") != "180" || got.Has("forceStop") {
		t.Errorf("shutdown parameters %v: want timeout=180 and no forceStop", got)
	}
	pve.status = "stopped"
	pve.mu.Unlock()

	if err := d.Power(ctx, ref, hypervisor.PowerShutdown); err != nil {
		t.Fatalf("a stopped machine: %v", err)
	}
	pve.mu.Lock()
	if len(pve.shutdowns) != 1 {
		t.Errorf("a stopped machine was asked to shut down again")
	}
	pve.status = "running"
	pve.mu.Unlock()

	// Another Controller's machine is refused before anything.
	other := hypervisor.MachineRef{MachineID: "m2", UUID: "101", Name: "janus-lb1"}
	if err := d.Power(ctx, other, hypervisor.PowerShutdown); !errors.Is(err, hypervisor.ErrNotOwned) {
		t.Errorf("another machine's shutdown: %v, want ErrNotOwned", err)
	}
	pve.mu.Lock()
	defer pve.mu.Unlock()
	if len(pve.shutdowns) != 1 {
		t.Errorf("another machine was asked to shut down")
	}
}
