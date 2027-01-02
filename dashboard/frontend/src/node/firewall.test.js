import assert from 'node:assert/strict'
import { test } from 'node:test'
import { firewallState, securityRules } from './firewall.js'

const TABLE = 'table inet janus_security {\n\tcounter observed {\n\t}\n}\n'
const MINE = 'table inet filter {\n\t# not table inet janus_security\n}\n'

test("the security extension's rules count only when they are loaded", () => {
  assert.equal(securityRules({ ruleset: TABLE }, { mode: 'observe' }), 'observe')
  assert.equal(securityRules({ ruleset: MINE + TABLE }, { mode: 'block' }), 'block')
  assert.equal(securityRules({ ruleset: MINE }, { mode: 'block' }), '')
  assert.equal(securityRules({ ruleset: '' }, { mode: 'block' }), '')
  assert.equal(securityRules({ ruleset: TABLE }, { mode: 'off' }), '')
  assert.equal(securityRules({ ruleset: TABLE }, undefined), '')
  assert.equal(securityRules(undefined, undefined), '')
})

test('the badge tells the saved ruleset from the security rules', () => {
  const label = (fw, sec) => {
    const s = firewallState(fw, sec)
    return [s.label, s.tone, s.dot, s.security !== '']
  }
  assert.deepEqual(label({ configured: false, ruleset: '' }, { mode: 'off' }), ['No ruleset', '', false, false])
  assert.deepEqual(label({ configured: false, ruleset: TABLE }, { mode: 'observe' }), ['Security only · observing', 'info', true, true])
  assert.deepEqual(label({ configured: false, ruleset: TABLE }, { mode: 'block' }), ['Security only · blocking', 'ok', true, true])
  assert.deepEqual(label({ configured: true, ruleset: MINE }, undefined), ['Active', 'ok', true, false])
  assert.deepEqual(label({ configured: true, ruleset: MINE + TABLE }, { mode: 'observe' }), ['Active', 'ok', true, true])
})
