// node --test (npm test)
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { DURATIONS, HTTP_LINES, STARTER, TCP_LINES, actionLabel, actionTone, addressOf, byOf, listState, needsForce, parseTargets, scoreText, untilText, verdictLabel } from './security.js'

// securityLines are a frontend's lines marked "security" in a
// haproxy.cfg: from its first "# security" comment to the line that
// sends to a backend, without their indentation.
function securityLines(cfg, frontend) {
  const out = []
  let inside = false
  let marked = false
  for (const line of cfg.split('\n')) {
    if (/^\S/.test(line)) {
      inside = line.trim() === `frontend ${frontend}`
      marked = false
      continue
    }
    if (!inside) continue
    const text = line.trim()
    if (text.startsWith('# security')) marked = true
    else if (/^(default_backend|use_backend)\b/.test(text)) marked = false
    if (marked && text) out.push(text)
  }
  return out.join('\n')
}

// The lines the page offers to copy are the ones the guide shows and
// qemu-security-test applies to a real node.
test('the lines to add are the example\'s', () => {
  const cfg = readFileSync(new URL('../../../../examples/security/haproxy.cfg', import.meta.url), 'utf8')
  assert.equal(HTTP_LINES, securityLines(cfg, 'web'))
  assert.equal(TCP_LINES, securityLines(cfg, 'passthrough'))
  assert.match(HTTP_LINES, /table janus_security/)
  assert.equal(TCP_LINES.split('\n').length, 3)
})

test('the starting policy observes', () => {
  assert.deepEqual(JSON.parse(STARTER), { mode: 'observe', allow: [], detection: {} })
})

test('parseTargets', () => {
  assert.deepEqual(parseTargets(' 198.51.100.7, 198.51.100.0/24\n2001:db8:bad::/48  198.51.100.7 ; 203.0.113.9\n'), ['198.51.100.7', '198.51.100.0/24', '2001:db8:bad::/48', '203.0.113.9'])
  assert.deepEqual(parseTargets(''), [])
  assert.deepEqual(parseTargets(undefined), [])
})

test('addressOf', () => {
  assert.equal(addressOf('198.51.100.7'), '198.51.100.7')
  assert.equal(addressOf('198.51.100.0/24'), '198.51.100.0')
  assert.equal(addressOf('2001:db8:bad::/48'), '2001:db8:bad::')
})

test('durations: an hour, twelve, a week, until unblocked', () => {
  assert.deepEqual(DURATIONS.map((d) => d.seconds), [3600, 43200, 604800, 0])
})

test('actions and verdicts', () => {
  assert.equal(actionTone('block'), 'danger')
  assert.equal(actionTone('allow'), 'ok')
  assert.equal(actionTone(''), '')
  assert.equal(actionLabel('observe'), 'observe')
  assert.equal(actionLabel(''), '–')
  assert.equal(verdictLabel('block'), 'refused')
  assert.equal(verdictLabel(''), 'nothing held against it')
})

test('listState', () => {
  assert.deepEqual(listState({ enabled: false, error: 'x' }), { text: 'disabled', tone: '' })
  assert.deepEqual(listState({ enabled: true, error: '404 Not Found', fetched_at_unix: 1 }), { text: '404 Not Found', tone: 'danger', error: true })
  assert.deepEqual(listState({ enabled: true, error: '', fetched_at_unix: 0 }), { text: 'not fetched yet', tone: 'warn' })
  assert.deepEqual(listState({ enabled: true, error: '', fetched_at_unix: 1700000000 }), { text: 'ok', tone: 'ok' })
})

test('who and until when', () => {
  assert.equal(byOf({ by: 'rita', origin: 'operator' }), 'rita')
  assert.equal(byOf({ by: '', origin: 'engine' }), 'engine')
  assert.equal(byOf({}), '–')
  const fmt = (ms) => `t${ms}`
  assert.equal(untilText({ until_unix: 0, action: 'block' }, fmt), 'until unblocked')
  assert.equal(untilText({ until_unix: 0, action: 'allow' }, fmt), 'until removed')
  assert.equal(untilText({ until_unix: 1700000000 }, fmt), 't1700000000000')
})

test('scoreText', () => {
  assert.equal(scoreText({ probe: 15, auth: 2, errors: 0 }), 'auth 2, probe 15')
  assert.equal(scoreText({}), '')
  assert.equal(scoreText(undefined), '')
})

test('needsForce is the relay\'s 409', () => {
  assert.equal(needsForce({ status: 409 }), true)
  assert.equal(needsForce({ status: 400 }), false)
  assert.equal(needsForce(undefined), false)
})
