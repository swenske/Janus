// The instruction sets the code on a node looks for, as the relay reports
// them (/api/system/overview's cpu.features, internal/cpufeatures): what
// Overview › Node says under the processor. A node from before
// CPUInfoResponse.flags reports none: nothing is said.

export const AES_GCM = 'aes-gcm'

export const CPU_FEATURES_DOCS = 'https://janus.sw-servers.net/docs/guide/cpu-features.md'
export const CPU_MODEL_DOCS = 'https://janus.sw-servers.net/docs/hypervisors.md#the-cpu-model-of-proxmox-ve-machines'

// tlsVerdict is what HAProxy's TLS gets from the processor: AES-GCM in
// hardware or not - without it, AWS-LC prefers ChaCha20-Poly1305.
export function tlsVerdict(cpu) {
  const f = (cpu?.features || []).find((x) => x.id === AES_GCM)
  if (!f) return null
  return f.present
    ? { ok: true, text: 'TLS: AES-GCM in hardware' }
    : { ok: false, text: 'TLS: no AES-GCM in hardware - HAProxy prefers ChaCha20-Poly1305' }
}

// featureCount is "6 of 8": how many of the features the processor has.
export function featureCount(cpu) {
  const all = cpu?.features || []
  return `${all.filter((f) => f.present).length} of ${all.length}`
}

// missingNote is what a missing feature costs: which flags it lacks and
// what runs instead.
export function missingNote(f) {
  return `Missing ${(f.missing || []).join(', ')}: ${f.without}.`
}

// modelNote says, on a virtual machine that lacks something, where it
// comes from: the CPU model its hypervisor gives.
export function modelNote(cpu) {
  return Boolean(cpu?.virtual && (cpu.features || []).some((f) => !f.present))
}
