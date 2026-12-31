// node --test (npm test)
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { DEFAULTS, counts, dirty, draftOf, lendChoices, perHourError, settingsOf, whatIsShared } from './securitySharing.js'

test('settings never saved read as their defaults', () => {
  const d = draftOf({ enabled: false })
  assert.deepEqual(d, { enabled: false, scope: 'fleet', lend: '15m', per_node_per_hour: '100', manual: true, detected: true })
  assert.equal(dirty(d, { enabled: false }), false)
  assert.equal(dirty(draftOf(undefined), {}), false)
  assert.deepEqual(DEFAULTS, { scope: 'fleet', lend: '15m', per_node_per_hour: 100 })
})

test('the saved settings round-trip unchanged', () => {
  const saved = { enabled: true, scope: 'cluster', lend: '1h', per_node_per_hour: 20, manual: false }
  const d = draftOf(saved)
  assert.equal(d.manual, false)
  assert.equal(d.detected, true)
  assert.equal(dirty(d, saved), false)
  assert.deepEqual(settingsOf(d), { enabled: true, scope: 'cluster', lend: '1h', per_node_per_hour: 20, manual: false, detected: true })
})

test('a change is dirty, and sent as shown', () => {
  const saved = { enabled: false }
  const d = { ...draftOf(saved), enabled: true, lend: '30m', per_node_per_hour: ' 250 ', detected: false }
  assert.equal(dirty(d, saved), true)
  // Only the fields the Controller knows: it refuses any other.
  assert.deepEqual(settingsOf(d), { enabled: true, scope: 'fleet', lend: '30m', per_node_per_hour: 250, manual: true, detected: false })
})

test('the hourly bound', () => {
  assert.equal(perHourError('100'), '')
  assert.equal(perHourError(' 1 '), '')
  assert.equal(perHourError('10000'), '')
  for (const bad of ['', '0', '10001', '1.5', '-3', 'many']) assert.match(perHourError(bad), /from 1 to 10,000/, bad)
})

test('lend choices keep a time set through the API', () => {
  assert.equal(lendChoices('15m').length, 6)
  assert.equal(lendChoices(undefined).length, 6)
  const withMine = lendChoices('45m')
  assert.deepEqual(withMine[0], ['45m', '45m'])
  assert.equal(withMine.length, 7)
})

test('counts', () => {
  const c = counts([
    { name: 'lb-1', extension: true, gives: 2, receives: 0, checked: '2026-12-31T10:00:15Z' },
    { name: 'lb-2', extension: true, gives: 0, receives: 2, held_back: 3, error: '198.51.100.7 from lb-1: allowed by the policy', checked: '2026-12-31T10:00:15Z' },
    { name: 'plain', extension: false, gives: 0, receives: 0, checked: '2026-12-31T10:00:15Z' },
  ])
  assert.deepEqual(c, { nodes: 3, extension: 2, gives: 2, receives: 2, held_back: 3, errors: 1, checked: '2026-12-31T10:00:15Z' })
  assert.deepEqual(counts(undefined), { nodes: 0, extension: 0, gives: 0, receives: 0, held_back: 0, errors: 0, checked: '' })
})

test('whatIsShared', () => {
  assert.equal(whatIsShared({}), "the operators' blocks and the nodes' own")
  assert.equal(whatIsShared({ detected: false }), "the operators' blocks")
  assert.equal(whatIsShared({ manual: false }), "the nodes' own blocks")
  assert.equal(whatIsShared({ manual: false, detected: false }), 'no block')
})
