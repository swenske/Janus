// node --test (npm test)
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { mitigationsOn, mitigationsSummary, mitigationsValue, offersMitigations } from './mitigations.js'

test('a release offers the choice when its catalog lists off', () => {
  assert.equal(offersMitigations({ cpu_mitigations: ['on', 'off'] }), true)
  assert.equal(offersMitigations({ cpu_mitigations: [] }), false)
  assert.equal(offersMitigations({}), false)
  assert.equal(offersMitigations(null), false)
})

test('the box keeps what the schematic named', () => {
  assert.equal(mitigationsOn('off'), false)
  assert.equal(mitigationsOn(''), true)
  assert.equal(mitigationsOn('on'), true)
  assert.equal(mitigationsOn(undefined), true)
  assert.equal(mitigationsValue(false, ''), 'off')
  assert.equal(mitigationsValue(false, 'on'), 'off')
  assert.equal(mitigationsValue(true, 'off'), '')
  assert.equal(mitigationsValue(true, ''), '')
  // Named "on": kept, or the schematic's ID would change for nothing.
  assert.equal(mitigationsValue(true, 'on'), 'on')
})

test('the summary says what the kernel does', () => {
  assert.deepEqual(mitigationsSummary({ choice: 'on', counts: { mitigated: 6, not_affected: 11 } }), {
    ok: true,
    text: 'CPU mitigations on: 6 mitigated, 11 not affected',
  })
  assert.deepEqual(mitigationsSummary({ choice: 'off', counts: { vulnerable: 6, not_affected: 11 } }), {
    ok: false,
    text: "CPU mitigations off (the image's schematic): 6 unmitigated, 11 not affected",
  })
  assert.equal(mitigationsSummary(null), null)
  assert.equal(mitigationsSummary({ choice: '' }), null)
})
