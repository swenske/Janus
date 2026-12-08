// What a machine's node lacks of the instruction sets Janus's code looks
// for, as the Controller's sync read it (the machine's cpu: the node's
// own flags, compared with its host's on Proxmox VE - #812). What its
// card says: HAProxy's TLS first, then what its CPU model hides.

import { AES_GCM } from './node/cpuFeatures.js'

export { CPU_MODEL_DOCS } from './node/cpuFeatures.js'

// cpuGap says it in parts: aesGcm (HAProxy's TLS has AES-GCM in
// hardware), hidden (the host has them, the CPU model doesn't pass them
// on), lacking (the rest: not on the host either when it was compared -
// hostChecked - else simply missing). null for a node too old to say.
export function cpuGap(cpu) {
  if (!cpu) return null
  const missing = cpu.missing || []
  return {
    aesGcm: !missing.some((f) => f.id === AES_GCM),
    hidden: missing.filter((f) => f.hidden).map((f) => f.name),
    lacking: missing.filter((f) => !f.hidden).map((f) => f.name),
    hostChecked: Boolean(cpu.host_checked),
  }
}
