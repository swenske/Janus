package main

import (
	"slices"
	"strings"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
	"github.com/swenske/Janus/dashboard/backend/internal/machines"
	"github.com/swenske/Janus/internal/cpufeatures"
)

// A machine's processor, as its node sees it (#812): the CPU model a
// Proxmox VE machine gets decides which instructions HAProxy, AWS-LC and
// janusd may use - x86-64-v2-AES, Proxmox's default, has AES-NI but no
// PCLMULQDQ, and HAProxy's TLS gets no AES-GCM in hardware. The card
// says what the node lacks, and what of it the host has: what the model
// hides, the guest's own flags compared with the host's - never the
// model's name judged.

// machineCPU is what a node lacks of statuses (cpufeatures.Check of its
// flags), each marked hidden when hostFlags - its host's processor's,
// nil when unknown - have every flag it needs.
func machineCPU(statuses []cpufeatures.Status, hostFlags []string) *machines.CPU {
	out := &machines.CPU{Missing: []machines.CPUFeature{}, HostChecked: len(hostFlags) > 0}
	for _, s := range statuses {
		if s.Present {
			continue
		}
		f := machines.CPUFeature{ID: s.ID, Name: s.Name}
		if out.HostChecked {
			f.Hidden = !slices.ContainsFunc(s.Missing, func(flag string) bool { return !slices.Contains(hostFlags, flag) })
		}
		out.Missing = append(out.Missing, f)
	}
	return out
}

// hostCPUFlags are the flags of the host a machine runs on, when its
// hypervisor says them (Proxmox VE) and it is the host the hypervisor
// reaches - a machine moved to another node of a Proxmox cluster has
// that node's processor, which isn't compared.
func hostCPUFlags(host *hypervisor.HostInfo, hw *hypervisor.MachineStatus) []string {
	if host == nil || len(host.CPUFlags) == 0 {
		return nil
	}
	if hw != nil && hw.HostID != "" && host.HostID != "" && hw.HostID != host.HostID {
		return nil
	}
	return host.CPUFlags
}

// cpuGapText says it in a machine's history: "lacks AES-GCM in hardware,
// BMI2 and ADX" or "lacks nothing".
func cpuGapText(c *machines.CPU) string {
	if len(c.Missing) == 0 {
		return "lacks nothing"
	}
	names := make([]string, len(c.Missing))
	for i, f := range c.Missing {
		names[i] = f.Name
	}
	return "lacks " + strings.Join(names, ", ")
}
