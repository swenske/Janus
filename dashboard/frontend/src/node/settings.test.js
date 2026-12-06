// node --test (npm test)
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { knows, needs, since } from './settings.js'

test('knows', () => {
  const older = { network: ['interfaces', 'interfaces.name', 'interfaces.mode=ADDRESSING_MODE_STATIC'] }
  assert.equal(knows(older, 'network', 'interfaces.dummy'), false)
  assert.equal(knows(older, 'network', 'interfaces.name'), true)
  // A document it says nothing of, a node that can't tell, nothing loaded yet.
  assert.equal(knows(older, 'metrics', 'address'), true)
  assert.equal(knows(null, 'network', 'interfaces.dummy'), true)
  assert.equal(knows(undefined, 'network', 'interfaces.dummy'), true)
})

test('needs', () => {
  assert.equal(needs('network', 'interfaces.dummy', 'v2026.12.01-3'), 'Janus v2026.12.02-2 or newer - this node runs v2026.12.01-3')
  assert.equal(needs('network', 'interfaces.dummy', ''), 'Janus v2026.12.02-2 or newer')
  assert.equal(needs('network', 'interfaces.unheard', 'v2026.12.01-3'), 'a newer release - this node runs v2026.12.01-3')
})

// Each release named is the one the history says brought the option.
test('since is the history', () => {
  const history = JSON.parse(readFileSync(new URL('../../../../internal/settingscompat/history.json', import.meta.url)))
  for (const [k, v] of Object.entries(since)) {
    const [doc, key] = k.split(':')
    assert.equal(history.documents[doc]?.[key]?.since, v, k)
  }
})
