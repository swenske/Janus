// node --test (npm test)
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { knows } from './settings.js'

test('knows', () => {
  const older = { network: ['interfaces', 'interfaces.name', 'interfaces.mode=ADDRESSING_MODE_STATIC'] }
  assert.equal(knows(older, 'network', 'interfaces.dummy'), false)
  assert.equal(knows(older, 'network', 'interfaces.name'), true)
  // A document it says nothing of, a node that can't tell, nothing loaded yet.
  assert.equal(knows(older, 'metrics', 'address'), true)
  assert.equal(knows(null, 'network', 'interfaces.dummy'), true)
  assert.equal(knows(undefined, 'network', 'interfaces.dummy'), true)
})
