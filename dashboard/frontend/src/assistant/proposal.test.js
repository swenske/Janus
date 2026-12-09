import assert from 'node:assert/strict'
import test from 'node:test'
import { diffClass, newer, withProposal } from './proposal.js'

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
