// node --test (npm test)
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { CODES, EMPTY, byCountry, countryState, formOf, httpLines, matching, missing, nameOf, named, parsePorts, reach, ruleOf, rulesOf, tcpLines, withRule, withoutRule } from './countries.js'

const file = (name) => readFileSync(new URL(`../../../../examples/security/${name}`, import.meta.url), 'utf8')

test('every code has a name, once', () => {
  assert.equal(CODES.length, 249)
  assert.equal(new Set(CODES).size, CODES.length)
  for (const c of CODES) assert.notEqual(nameOf(c).toLowerCase(), c)
})

// What the page offers is what the guide shows and the QEMU test applies.
test('the lines are the example\'s', () => {
  const cfg = file('haproxy-countries.cfg')
    .split('\n')
    .map((l) => l.trim())
    .join('\n')
  assert.ok(cfg.includes(httpLines('files', 'files.example.net')))
  assert.ok(cfg.includes(tcpLines('files')))
  assert.ok(!httpLines('files').includes('req.hdr(host)'))
  assert.match(httpLines('my-shop'), /proc\.janus_country_my_shop\).*"?/)
  assert.match(tcpLines('files', 'session'), /^tcp-request session reject/m)
})

test('a form makes the rule, and a rule the form', () => {
  for (const rule of rulesOf(file('policy-countries.json'))) assert.deepEqual(ruleOf(formOf(rule)), rule)
  const nas = { name: 'nas', scope: 'node', only: ['be', 'fr'], ports: [6690], action: 'block' }
  assert.deepEqual(ruleOf({ ...EMPTY, name: ' nas ', only: true, countries: ['fr', 'be'], ports: '6690', every: true, block: true }), nas)
  assert.deepEqual(ruleOf({ ...EMPTY, name: 'all', only: true, countries: ['fr'], every: true }), { name: 'all', scope: 'node', only: ['fr'], every_port: true, action: 'observe' })
  // A service's rule has no port, whatever was typed before.
  assert.deepEqual(ruleOf({ ...EMPTY, name: 'a', scope: 'frontend', countries: ['fr'], ports: '1' }), { name: 'a', scope: 'frontend', refuse: ['fr'], action: 'observe' })
})

test('what a form lacks', () => {
  const ok = { ...EMPTY, name: 'a', countries: ['aq'] }
  assert.equal(missing(ok), '')
  assert.match(missing({ ...ok, name: 'A b' }), /a name/)
  assert.match(missing({ ...ok, countries: [] }), /one country/)
  assert.match(missing({ ...ok, ports: '443, web' }), /ports/)
  assert.match(missing({ ...ok, only: true }), /every port is meant/)
  assert.equal(missing({ ...ok, only: true, every: true }), '')
  assert.equal(missing({ ...ok, only: true, scope: 'frontend' }), '')
  assert.deepEqual(parsePorts('6690, 443;443'), [443, 6690])
  assert.equal(parsePorts('70000'), null)
})

test('the policy around the rules stays', () => {
  const text = file('policy-countries.json')
  const [first] = rulesOf(text)
  assert.equal(withRule(text, first.name, first), text)
  const renamed = withRule(text, 'files', { ...rulesOf(text)[1], name: 'docs' })
  assert.deepEqual(rulesOf(renamed).map((r) => r.name), ['everywhere', 'docs'])
  const added = withRule('{"mode": "block", "lists": [{"name": "a"}]}', '', first)
  assert.deepEqual(JSON.parse(added), { mode: 'block', lists: [{ name: 'a' }], countries: { rules: [first] } })
  assert.deepEqual(JSON.parse(withoutRule(added, first.name)), { mode: 'block', lists: [{ name: 'a' }] })
  assert.deepEqual(JSON.parse(withoutRule('{"countries": {"via": "pushed", "rules": [{"name": "a"}]}}', 'a')), { countries: { via: 'pushed', rules: [] } })
  assert.deepEqual(rulesOf('not json'), [])
})

test('the words', () => {
  assert.equal(named(['fr', 'be']), 'Belgium, France')
  assert.equal(named(['fr', 'be', 'aq'], 2), 'Antarctica, Belgium and 1 more')
  assert.deepEqual(matching('fr', []).slice(0, 1), ['fr'])
  assert.ok(matching('guinea', ['gn']).includes('gq') && !matching('guinea', ['gn']).includes('gn'))
  assert.equal(reach({ scope: 'node', ports: [] }), 'every service')
  assert.equal(reach({ scope: 'node', ports: [80, 443] }), 'ports 80, 443')
  assert.equal(reach({ scope: 'frontend', frontends: [] }), '')
  const rows = byCountry([
    { list: 'country.fr.4', country: 'fr', family: 4, entries: 9, fetched_at_unix: 5 },
    { list: 'country.fr.6', country: 'fr', family: 6, entries: 3, fetched_at_unix: 5 },
    { list: 'country.be.4', country: 'be', family: 4, error: 'timeout' },
  ])
  assert.deepEqual(rows.map((r) => r.code), ['be', 'fr'])
  assert.deepEqual(countryState(rows[0]), { text: 'IPv4: timeout', tone: 'danger', error: true })
  assert.equal(countryState(rows[1]).text, 'ok')
  assert.equal(countryState({ four: { wanted: true } }).text, 'waiting to be given it')
})
