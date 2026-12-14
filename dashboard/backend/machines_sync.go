package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/swenske/Janus/internal/schematic"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
	"github.com/swenske/Janus/dashboard/backend/internal/machines"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
)

// A machine's spec says what it is, not only what it was asked to be: a
// change made on its node's page (network, update), with janusctl, or on
// the hypervisor shows up in its record - and, for a machine managed as
// code, in the next plan, as a change to undo or adopt. The record is
// read again:
//
//   - after every change the Controller makes or relays,
//   - when asked (GET /api/machines/{id}?refresh=true - what the
//     Terraform provider reads before a plan),
//   - every syncEvery in the background.
//
// The name isn't read back: it's the machine's (its virtual machine is
// named after it); a hostname changed on the node is shown beside it.

const syncEvery = time.Minute

// syncFresh: a record read this recently isn't read again on request - a
// variable for tests.
var syncFresh = 10 * time.Second

// syncLoop keeps every ready machine's record current until ctx ends.
func (r *machineRunner) syncLoop(ctx context.Context) {
	t := time.NewTicker(syncEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		for _, m := range r.a.machines.List() {
			if m.Phase != machines.PhaseReady || m.NodeID == "" {
				continue
			}
			sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			_ = r.sync(sctx, m.ID)
			cancel()
		}
	}
}

// syncNode reads a node's machine again after a change made from its
// page - at once, and again a little later, once an update has rebooted
// it.
func (r *machineRunner) syncNode(node *store.Node) {
	if node.MachineID == "" {
		return
	}
	go func() {
		for _, after := range []time.Duration{2 * time.Second, 90 * time.Second} {
			time.Sleep(after)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			_ = r.sync(ctx, node.MachineID)
			cancel()
		}
	}()
}

// sync reads a ready machine's version, extensions, network and hardware
// from its node and its hypervisor into its record.
func (r *machineRunner) sync(ctx context.Context, id string) error {
	return r.syncAs(ctx, id, outsideChange)
}

// outsideChange is how a sync labels what it finds changed.
const outsideChange = "changed outside the Controller"

// syncAs is sync, its findings logged as label.
func (r *machineRunner) syncAs(ctx context.Context, id, label string) error {
	a := r.a
	m, ok := a.machines.Get(id)
	if !ok || m.Phase != machines.PhaseReady || m.NodeID == "" {
		return nil
	}
	node, ok := a.store.Get(m.NodeID)
	if !ok {
		return nil
	}
	var errs []string
	info, err := nodes.Info(ctx, node)
	if err != nil {
		errs = append(errs, "node: "+err.Error())
	}
	cfg, err := nodes.Network(ctx, node)
	if err != nil && info != nil {
		errs = append(errs, "network: "+err.Error())
	}
	var hw *hypervisor.MachineStatus
	var host *hypervisor.HostInfo
	if h, ok := a.hypervisors.Get(m.Spec.HypervisorID); ok && m.Ref != nil && m.Ref.UUID != "" {
		st := a.hypervisorStatus(ctx, h)
		hw, host = st.Machines[id], st.Host
		if hw == nil && st.Error != "" {
			errs = append(errs, "hypervisor: "+st.Error)
		}
	}

	_, err = a.machines.Update(id, func(m *machines.Machine) error {
		if m.Phase != machines.PhaseReady {
			return errSkip // a change started meanwhile: its own sync follows
		}
		var seen []string
		note := func(format string, args ...any) { seen = append(seen, fmt.Sprintf(format, args...)) }
		if info != nil {
			updated := m.Version != info.Version || m.Schematic != info.Schematic
			// A spec that names its version follows the one the node runs,
			// as its extensions, HAProxy branch and kernel track do below
			// (#784): updated from its page or janusctl, it would say the
			// version it was created with - which a recycle or a scale-out
			// would clone. An empty one (the newest release when it was
			// made) stays so; a build that isn't a release isn't one to
			// ask for.
			follow := m.Spec.Version != "" && m.Spec.Image == nil && m.Spec.Version != info.Version && versionRe.MatchString(info.Version)
			if m.Version != info.Version {
				note("version %s → %s", or(m.Version, "?"), info.Version)
				m.Version = info.Version
			} else if follow {
				note("its version %s → %s, the one it runs", m.Spec.Version, info.Version)
			}
			if follow {
				m.Spec.Version = info.Version
			}
			if m.Schematic != info.Schematic {
				m.Schematic = info.Schematic
			}
			// Secure Boot changes only with the firmware's variables, the
			// machine off: worth its history - not a node that starts
			// saying it.
			if m.SecureBoot != info.SecureBoot {
				if m.SecureBoot != "" && info.SecureBoot != "" {
					note("Secure Boot %s → %s", m.SecureBoot, info.SecureBoot)
				}
				m.SecureBoot = info.SecureBoot
			}
			// A failed update is behind it once the node was updated
			// another way - from its page, a bundle the Controller pushed:
			// its error no longer says what the machine runs.
			if updated && label == outsideChange && strings.HasPrefix(m.Error, "update failed: ") {
				note("the update that failed before is superseded")
				m.Error = ""
			}
			sc := &schematic.Schematic{Customization: schematic.Customization{Extensions: append([]string(nil), info.Extensions...)}}
			if sc.Normalize() == nil && !slices.Equal(sc.Customization.Extensions, m.Spec.Extensions) {
				note("extensions [%s] → [%s]", strings.Join(m.Spec.Extensions, " "), strings.Join(sc.Customization.Extensions, " "))
				m.Spec.Extensions = sc.Customization.Extensions
			}
			if info.HAProxy != m.Spec.HAProxy {
				note("HAProxy branch %s → %s", or(m.Spec.HAProxy, "default"), or(info.HAProxy, "default"))
				m.Spec.HAProxy = info.HAProxy
			}
			if info.Kernel != m.Spec.Kernel {
				note("kernel track %s → %s", or(m.Spec.Kernel, "default"), or(info.Kernel, "default"))
				m.Spec.Kernel = info.Kernel
			}
			if info.CPUMitigations != m.Spec.CPUMitigations {
				note("CPU mitigations %s → %s", or(m.Spec.CPUMitigations, "default"), or(info.CPUMitigations, "default"))
				m.Spec.CPUMitigations = info.CPUMitigations
			}
			// What its processor gives Janus's code: a change - another
			// CPU model, another host - goes in its history. A node that
			// didn't say (too old, CPUInfo failed) leaves it as it was.
			if info.CPU != nil {
				cpu := machineCPU(info.CPU, hostCPUFlags(host, hw))
				if m.CPU != nil && cpuGapText(m.CPU) != cpuGapText(cpu) {
					note("CPU %s → %s", cpuGapText(m.CPU), cpuGapText(cpu))
				}
				m.CPU = cpu
			}
		}
		if cfg != nil {
			m.NodeHostname = cfg.GetHostname()
			for i := range m.Spec.NICs {
				n := &m.Spec.NICs[i]
				for _, iface := range cfg.GetInterfaces() {
					if !strings.EqualFold(iface.GetMac(), n.MAC) {
						continue
					}
					was := *n
					n.Name, n.Mode, n.Addresses, n.Gateway = iface.GetName(), modeName(iface.GetMode()), nilIfEmpty(iface.GetAddresses()), iface.GetGateway()
					if !nicsConfigEqual([]machines.NIC{was}, []machines.NIC{*n}) {
						note("interface %s: %s %s → %s %s", was.Name, was.Mode, strings.Join(was.Addresses, " "), n.Mode, strings.Join(n.Addresses, " "))
					}
				}
			}
			if dns := nilIfEmpty(cfg.GetDns().GetServers()); !slices.Equal(dns, m.Spec.DNS) {
				note("DNS [%s] → [%s]", strings.Join(m.Spec.DNS, " "), strings.Join(dns, " "))
				m.Spec.DNS = dns
			}
			if ntp := nilIfEmpty(cfg.GetNtp().GetServers()); !slices.Equal(ntp, m.Spec.NTP) {
				note("NTP [%s] → [%s]", strings.Join(m.Spec.NTP, " "), strings.Join(ntp, " "))
				m.Spec.NTP = ntp
			}
		}
		if hw != nil && hw.Power == hypervisor.PowerRunning {
			syncHardware(m, hw, note, a.autoscaler.resizing(id))
		}
		if hw != nil {
			// Reported, never adopted (machines_settings.go).
			syncDrift(m, hw)
		}
		if hw != nil && hw.HostID != "" && hw.HostID != m.HostID {
			// A move, when the host's name changed too - not the same host
			// named another way (a Controller whose identities changed form).
			if m.HostID != "" && m.HostName != hw.HostName {
				note("host %s → %s", or(m.HostName, m.HostID), or(hw.HostName, hw.HostID))
			}
			m.HostID, m.HostName = hw.HostID, hw.HostName
		}
		if len(seen) > 0 {
			m.Log("%s: %s", label, strings.Join(seen, "; "))
		}
		m.SyncedAt = time.Now().UTC()
		m.SyncError = strings.Join(errs, "; ")
		return nil
	})
	if errors.Is(err, errSkip) {
		return nil
	}
	if err != nil {
		log.Printf("machine %s: sync: %v", id, err)
	}
	return err
}

// syncHardware reads the virtual machine's size into m. A fixed machine's
// is its spec: a change made on the hypervisor is adopted. A scalable
// machine's spec is its nominal size, auto-scaling's own business to
// leave: what it has is m.Size, and a size auto-scaling didn't give it
// is noted - once, and not while auto-scaling resizes it.
func syncHardware(m *machines.Machine, hw *hypervisor.MachineStatus, note func(string, ...any), resizing bool) {
	prev := m.Size
	m.Size = &machines.Size{VCPUs: hw.VCPUs, MemoryMiB: hw.MemoryMiB, MaxVCPUs: hw.MaxVCPUs, MaxMemoryMiB: hw.MaxMemoryMiB, MemoryStepMiB: hw.MemoryStepMiB}
	if m.Spec.Autoscale == nil {
		if hw.VCPUs != m.Spec.VCPUs || hw.MemoryMiB != m.Spec.MemoryMiB {
			note("hardware %d vCPU %d MiB → %d vCPU %d MiB", m.Spec.VCPUs, m.Spec.MemoryMiB, hw.VCPUs, hw.MemoryMiB)
			m.Spec.VCPUs, m.Spec.MemoryMiB = hw.VCPUs, hw.MemoryMiB
		}
		return
	}
	pol := m.Spec.Autoscale
	if hw.MaxVCPUs != pol.MaxVCPUs || hw.MaxMemoryMiB != 0 && hw.MaxMemoryMiB != pol.MaxMemoryMiB {
		if prev == nil || prev.MaxVCPUs != hw.MaxVCPUs || prev.MaxMemoryMiB != hw.MaxMemoryMiB {
			note("room to grow %d vCPU %d MiB, not the %d vCPU %d MiB of its auto-scaling - its next hardware change starts it with them", hw.MaxVCPUs, hw.MaxMemoryMiB, pol.MaxVCPUs, pol.MaxMemoryMiB)
		}
	}
	want := machines.Size{VCPUs: m.Spec.VCPUs, MemoryMiB: m.Spec.MemoryMiB}
	if st := m.AutoscaleState; st != nil && st.Mode == machines.AutoscaleOn {
		want.VCPUs, want.MemoryMiB = st.Size.VCPUs, st.Size.MemoryMiB
	}
	if resizing || hw.VCPUs == want.VCPUs && hw.MemoryMiB == want.MemoryMiB {
		return // auto-scaling's step under way, or what it gave
	}
	if prev == nil || prev.VCPUs != hw.VCPUs || prev.MemoryMiB != hw.MemoryMiB {
		note("resized to %d vCPU %d MiB - not by its auto-scaling (%d vCPU %d MiB)", hw.VCPUs, hw.MemoryMiB, want.VCPUs, want.MemoryMiB)
	}
}

var errSkip = errors.New("skipped")

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return append([]string(nil), s...)
}

func or(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
