import assert from 'node:assert/strict'
import test from 'node:test'
import { diffClass, newer, trialState, withProposal } from './proposal.js'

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
