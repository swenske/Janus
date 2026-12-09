import assert from 'node:assert/strict'
import test from 'node:test'
import { diffClass, downloadState, newer, sizeText, trialState, withProposal } from './proposal.js'

test('a decision never goes back', () => {
  const pending = { id: 'p1', state: 'pending' }
  const applied = { id: 'p1', state: 'applied' }
  assert.equal(newer(pending, applied), applied)
  assert.equal(newer(applied, pending), applied)
  assert.equal(newer(pending, { id: 'p2', state: 'applied' }), pending)
  assert.equal(newer(pending, null), pending)
})

test('a proposal event updates its card', () => {
  const entries = [{ kind: 'user', text: 'q' }, { kind: 'proposal', proposal: { id: 'p1', state: 'pending' } }]
  const out = withProposal(entries, { id: 'p1', state: 'running' })
  assert.equal(out.length, 2)
  assert.equal(out[1].proposal.state, 'running')
  assert.equal(withProposal(entries, { id: 'p9', state: 'pending' }).length, 3)
})

test('diff lines', () => {
  assert.equal(diffClass('@@ line 3 @@'), 'hunk')
  assert.equal(diffClass('+    bind :80'), 'add')
  assert.equal(diffClass('-    bind :81'), 'del')
  assert.equal(diffClass('     mode http'), '')
})

test('a trial: waiting, over, settled - and settled comes after applied', () => {
  const at = '2026-12-09T17:10:00Z'
  const applied = { id: 'p1', state: 'applied', trial: { revert_at: at } }
  const now = Date.parse('2026-12-09T17:00:00Z')
  assert.equal(trialState(applied, now), 'waiting')
  assert.equal(trialState(applied, Date.parse(at)), 'over')
  const confirmed = { ...applied, trial: { revert_at: at, settled: 'confirmed' } }
  assert.equal(trialState(confirmed, Date.parse(at) + 1), 'confirmed')
  assert.equal(trialState({ id: 'p2', state: 'applied' }, now), 'none')
  assert.equal(trialState({ ...applied, state: 'failed' }, now), 'none')
  assert.equal(newer(applied, confirmed), confirmed)
  assert.equal(newer(confirmed, applied), confirmed)
})

test('a capture to download: ready for 24 hours, then gone', () => {
  const p = { id: 'p1', state: 'applied', download: { id: 'c1', name: 'janus-edge-1-eth0.pcap', size: 2048, expires: '2026-12-10T20:00:00Z' } }
  assert.equal(downloadState(p, Date.parse('2026-12-10T19:59:00Z')), 'ready')
  assert.equal(downloadState(p, Date.parse('2026-12-10T20:00:00Z')), 'gone')
  assert.equal(downloadState({ id: 'p2', state: 'applied' }, 0), 'none')
  assert.equal(sizeText(2048), '2.0 KiB')
  assert.equal(sizeText(3 << 20), '3.0 MiB')
  assert.equal(sizeText(12), '12 bytes')
})
