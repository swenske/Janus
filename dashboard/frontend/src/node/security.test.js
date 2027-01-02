// node --test (npm test)
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { DURATIONS, HTTP_LINES, POLL_MS, STARTER, TCP_FINGERPRINT_LINES, TCP_LINES, TLS_FINGERPRINT_GLOBAL, TLS_FINGERPRINT_LINES, actionLabel, actionTone, addressOf, byOf, durationLabel, isFingerprint, listState, needsForce, parseTargets, scoreText, sourceHints, syslogState, untilText, verdictLabel } from './security.js'

// securityBlocks are a frontend's blocks of lines marked "security" in
// a haproxy.cfg, without their indentation: a comment that starts with
// "# security" opens a block, the comment lines right after it go on
// with it, then its rules; it ends where the frontend sends to a
// backend, or at a comment that follows a rule and isn't the
// extension's - what the example has beside the extension's lines stays
// out.
function securityBlocks(cfg, frontend) {
  const blocks = []
  let inside = false
  let open = false
  let rules = false
  for (const line of cfg.split('\n')) {
    if (/^\S/.test(line)) {
      inside = line.trim() === `frontend ${frontend}`
      open = false
      continue
    }
    const text = line.trim()
    if (!inside || !text) continue
    if (text.startsWith('# security')) {
      blocks.push([text])
      open = true
      rules = false
    } else if (text.startsWith('#')) {
      if (open && !rules) blocks.at(-1).push(text)
      else open = false
    } else if (/^(default_backend|use_backend)\b/.test(text)) {
      open = false
    } else if (open) {
      blocks.at(-1).push(text)
      rules = true
    }
  }
  return blocks.map((b) => b.join('\n'))
}

const example = () => readFileSync(new URL('../../../../examples/security/haproxy.cfg', import.meta.url), 'utf8')

// The lines the page offers to copy are the ones the guide shows and
// qemu-security-test applies to a real node.
test('the lines to add are the example\'s', () => {
  const cfg = example()
  // An HTTP frontend: every block of the example's.
  assert.equal(HTTP_LINES, securityBlocks(cfg, 'web').join('\n'))
  assert.match(HTTP_LINES, /table janus_security/)
  // TCP passed through: its first block, the three basic lines - the
  // frontend that ends TLS starts with the same.
  const through = securityBlocks(cfg, 'passthrough')
  assert.equal(TCP_LINES, through[0])
  assert.equal(TCP_LINES.split('\n').length, 3)
  assert.equal(TCP_LINES, securityBlocks(cfg, 'secure')[0])
})

test('the fingerprint lines are the example\'s', () => {
  const cfg = example()
  const block = (frontend, start) => {
    const found = securityBlocks(cfg, frontend).filter((b) => b.startsWith(start))
    assert.equal(found.length, 1, `${frontend}: one block that starts with "${start}"`)
    return found[0]
  }
  assert.equal(TLS_FINGERPRINT_LINES, block('secure', '# security: count each TLS fingerprint'))
  assert.equal(TCP_FINGERPRINT_LINES, block('passthrough', '# security: the fingerprint of TLS passed through'))
  // Each block is whole: it tracks the table and refuses.
  for (const lines of [TLS_FINGERPRINT_LINES, TCP_FINGERPRINT_LINES]) {
    assert.match(lines, /table janus_security_fp/)
    assert.match(lines, /sc1_get_gpt0 eq 1/)
  }
  // What the example has beside the extension's lines isn't offered.
  assert.doesNotMatch(TCP_FINGERPRINT_LINES, /ssl_sni|Not the extension/)
  assert.equal(securityBlocks(cfg, 'passthrough').length, 2)
  // The global line the first needs is the example's.
  assert.match(cfg, new RegExp(`^    ${TLS_FINGERPRINT_GLOBAL}$`, 'm'))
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

test('durations: an hour, twelve, a week, until taken back - in each decision\'s words', () => {
  assert.deepEqual(DURATIONS.map((d) => d.seconds), [3600, 43200, 604800, 0])
  assert.deepEqual(DURATIONS.map((d) => durationLabel(d, 'block')), ['1 h', '12 h', '7 d', 'Until unblocked'])
  assert.equal(durationLabel(DURATIONS[3], 'allow'), 'Until removed')
  assert.equal(durationLabel(DURATIONS[3], 'refuse'), 'Until let in again')
  assert.equal(durationLabel(DURATIONS[0], 'refuse'), '1 h')
  assert.equal(POLL_MS, 5000)
})

test('isFingerprint', () => {
  assert.equal(isFingerprint('7587a1ac9a4f17b4e4e5fe226716f4df'), true)
  assert.equal(isFingerprint(' 7587A1AC9A4F17B4E4E5FE226716F4DF '), true)
  assert.equal(isFingerprint('7587a1ac9a4f17b4e4e5fe226716f4d'), false)
  assert.equal(isFingerprint('7587a1ac9a4f17b4e4e5fe226716f4dg'), false)
  assert.equal(isFingerprint(''), false)
  assert.equal(isFingerprint(undefined), false)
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
  assert.deepEqual(listState({ enabled: true, error: '', wanted: true, fetched_at_unix: 1 }), { text: 'waiting to be given it', tone: 'warn' })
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

test('where the node listens for the applications, or why not', () => {
  assert.deepEqual(syslogState({ listen: ':5514', error: '' }), { listening: true, text: ':5514' })
  assert.deepEqual(syslogState({ listen: ':5514', error: 'listen udp :5514: address already in use' }), { listening: false, text: 'listen udp :5514: address already in use' })
})

test("what an application's counts say there is to fix", () => {
  const src = (lines, matched, attributed, ambiguous, unattributed, dropped = 0) => ({ name: 'nas', lines, matched, attributed, ambiguous, unattributed, dropped })
  // Nothing heard, or everything held against a client: nothing to say.
  assert.deepEqual(sourceHints(src(0, 0, 0, 0, 0)), [])
  assert.deepEqual(sourceHints(src(5, 5, 4, 0, 1)), [])
  assert.deepEqual(sourceHints(src(9, 3, 0, 3, 0)), []) // several clients each time: nothing to fix
  // Lines read, none matched: a pattern to fix - or nobody refused yet.
  const none = sourceHints(src(40, 0, 0, 0, 0))
  assert.equal(none.length, 1)
  assert.match(none[0].text, /pattern to fix/)
  assert.equal(none[0].tone, '') // perhaps nobody was refused yet: said, not a warning
  // A line that names a stranger: matched, and no client.
  const stranger = sourceHints(src(1, 1, 0, 0, 1))
  assert.equal(stranger.length, 1)
  assert.match(stranger[0].text, /no server at the address its lines come from/)
  assert.match(stranger[0].text, /no frontend that counts its clients/)
  assert.match(stranger[0].text, /never saw/)
  assert.equal(stranger[0].tone, 'warn')
  // Some matches found their client: the rest is ordinary (an old connection, a stranger named).
  assert.deepEqual(sourceHints(src(9, 6, 2, 0, 4)), [])
  // Lines past the rate a source is read at.
  assert.match(sourceHints(src(5, 5, 5, 0, 0, 1))[0].text, /^1 line was left unread/)
  assert.match(sourceHints(src(5, 5, 5, 0, 0, 120))[0].text, /^120 lines were left unread/)
  assert.deepEqual(sourceHints(undefined), [])
})
