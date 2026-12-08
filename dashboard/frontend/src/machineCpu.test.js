import assert from 'node:assert/strict'
import { test } from 'node:test'
import { cpuGap } from './machineCpu.js'

const f = (id, name, hidden) => ({ id, name, ...(hidden ? { hidden } : {}) })

test("x86-64-v2-AES on a Zen 2 host: no AES-GCM, what the model hides apart", () => {
  const cpu = {
    missing: [f('aes-gcm', 'AES-GCM in hardware', true), f('aes-gcm-avx512', 'AES-GCM with VAES and AVX-512'), f('bmi2-adx', 'BMI2 and ADX', true)],
    host_checked: true,
  }
  assert.deepEqual(cpuGap(cpu), {
    aesGcm: false,
    hidden: ['AES-GCM in hardware', 'BMI2 and ADX'],
    lacking: ['AES-GCM with VAES and AVX-512'],
    hostChecked: true,
  })
})

test('a libvirt machine: its host unknown, nothing hidden', () => {
  assert.deepEqual(cpuGap({ missing: [f('sha-ni', 'SHA extensions')] }), { aesGcm: true, hidden: [], lacking: ['SHA extensions'], hostChecked: false })
})

test('nothing missing, or a node too old to say', () => {
  assert.deepEqual(cpuGap({ missing: [], host_checked: true }), { aesGcm: true, hidden: [], lacking: [], hostChecked: true })
  assert.equal(cpuGap(undefined), null)
  assert.equal(cpuGap(null), null)
})
