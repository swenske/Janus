// The CPU mitigations of a node's image: its schematic's
// "cpu_mitigations" - "off" turns its kernel's mitigations off, "on" or
// unset (the release's default) leaves them on - and what its kernel says
// of the processor's vulnerabilities (CPUInfoResponse.vulnerabilities,
// /api/system/overview's cpu.mitigations). A catalog that offers the
// choice lists ["on", "off"]; one from before the choice lists none.

export const CPU_MITIGATIONS_DOCS = 'https://janus.sw-servers.net/docs/architecture.md#cpu-mitigations'

// What a form says before turning them off.
export const MITIGATIONS_OFF_NOTE =
  "Without them the kernel leaves the processor's speculative-execution flaws (Spectre, Meltdown, MDS, Retbleed...) open: code that took over a process on the node - HAProxy, say - could read the rest of the node's memory, other frontends' TLS keys included. Up to a fifth more requests a second on older processors."

// offersMitigations: the catalog's release takes the choice.
export function offersMitigations(catalog) {
  return Array.isArray(catalog?.cpu_mitigations) && catalog.cpu_mitigations.includes('off')
}

// mitigationsOn: a schematic's value leaves them on.
export function mitigationsOn(value) {
  return value !== 'off'
}

// mitigationsValue is what a schematic names for the box's state: "off"
// unticked; ticked, what it named before unless that was "off" - "on"
// stays "on" (another schematic ID otherwise), anything else the
// release's default.
export function mitigationsValue(on, before = '') {
  if (!on) return 'off'
  return before === 'on' ? 'on' : ''
}

// mitigationsSummary is what Overview › Node says of a node's kernel,
// from the relay's cpu.mitigations: null from a node that doesn't say.
// Counted as janusctl system info and the exporter count them - an
// unknown flaw (the kernel can't tell, "Unknown: Dependent on hypervisor
// status") included.
export function mitigationsSummary(m) {
  if (!m || (m.choice !== 'on' && m.choice !== 'off')) return null
  const n = m.counts || {}
  const parts = []
  if (n.vulnerable) parts.push(`${n.vulnerable} unmitigated`)
  if (n.mitigated) parts.push(`${n.mitigated} mitigated`)
  if (n.not_affected) parts.push(`${n.not_affected} not affected`)
  if (n.unknown) parts.push(`${n.unknown} unknown`)
  const head = m.choice === 'off' ? "CPU mitigations off (the image's schematic)" : 'CPU mitigations on'
  return { ok: !n.vulnerable, text: parts.length ? `${head}: ${parts.join(', ')}` : head }
}

// flawMark is how Overview's list marks a flaw the processor has, by its
// kind (the relay's "vulnerable", "mitigated" or "unknown").
export function flawMark(kind) {
  if (kind === 'vulnerable') return { mark: '✗', label: 'unmitigated' }
  if (kind === 'mitigated') return { mark: '✓', label: 'mitigated' }
  return { mark: '?', label: 'unknown to the kernel' }
}
