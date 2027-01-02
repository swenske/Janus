import assert from 'node:assert/strict'
import test from 'node:test'
import { countryName, operatorName, summary } from './places.js'

test('a country has a name, an unknown code stays itself', () => {
  assert.equal(countryName('FR'), 'France')
  assert.equal(countryName(''), '')
  assert.equal(countryName('not a code'), 'not a code')
})

test('an operator without a name is its number', () => {
  assert.equal(operatorName({ asn: 64500, org: 'Example Net' }), 'Example Net')
  assert.equal(operatorName({ asn: 64500 }), 'AS64500')
  assert.equal(operatorName(null), '')
})

test('the summary counts matches and addresses, the most first', () => {
  const places = {
    '198.51.100.1': { country: 'FR', asn: 64500, org: 'Example Net' },
    '198.51.100.2': { country: 'FR', asn: 64501, org: 'Other Net' },
    '203.0.113.9': { country: 'US', asn: 64500, org: 'Example Net' },
  }
  const hits = ['198.51.100.1', '198.51.100.1', '198.51.100.2', '203.0.113.9', '192.0.2.1'].map((address) => ({ address }))
  const s = summary(hits, (a) => places[a])
  assert.deepEqual(s.countries, [
    { key: 'FR', name: 'France', matches: 3, addresses: 2 },
    { key: '', name: '', matches: 1, addresses: 1 },
    { key: 'US', name: 'United States', matches: 1, addresses: 1 },
  ])
  assert.deepEqual(s.operators[0], { key: '64500', name: 'Example Net', matches: 3, addresses: 2 })
  assert.equal(s.operators.length, 3)
})
