// node --test (npm test)
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { featureCount, missingNote, modelNote, tlsVerdict } from './cpuFeatures.js'

// What the relay sends for a Proxmox VE machine on x86-64-v2-AES (the
// shape of internal/cpufeatures.Status, trimmed).
const v2AES = {
  count: 2,
  virtual: true,
  features: [
    { id: 'ssse3-sse4', name: 'SSSE3 and SSE4.1', flags: ['ssse3', 'sse4_1'], present: true },
    { id: 'aes-gcm', name: 'AES-GCM in hardware', flags: ['aes', 'pclmulqdq'], present: false, missing: ['pclmulqdq'], without: 'AES-GCM in software' },
    { id: 'bmi2-adx', name: 'BMI2 and ADX', flags: ['bmi2', 'adx'], present: false, missing: ['bmi2', 'adx'], without: 'slower handshakes' },
  ],
}

test('the TLS verdict rests on AES-GCM', () => {
  assert.deepEqual(tlsVerdict(v2AES), { ok: false, text: 'TLS: no AES-GCM in hardware - HAProxy prefers ChaCha20-Poly1305' })
  const host = { features: v2AES.features.map((f) => ({ ...f, present: true, missing: undefined })) }
  assert.deepEqual(tlsVerdict(host), { ok: true, text: 'TLS: AES-GCM in hardware' })
})

test('a node that says nothing gets nothing said', () => {
  assert.equal(tlsVerdict({ count: 2 }), null) // before CPUInfoResponse.flags
  assert.equal(tlsVerdict(undefined), null)
  assert.equal(modelNote({ count: 2, virtual: true }), false)
})

test('counts, what is missing, and where it comes from', () => {
  assert.equal(featureCount(v2AES), '1 of 3')
  assert.equal(missingNote(v2AES.features[2]), 'Missing bmi2, adx: slower handshakes.')
  assert.equal(modelNote(v2AES), true)
  assert.equal(modelNote({ ...v2AES, virtual: false }), false) // bare metal: nothing to choose
})
