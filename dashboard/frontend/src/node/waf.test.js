// node --test (npm test)
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import {
  MATCH_LIMIT,
  MODES,
  MODE_ORDER,
  POLL_MS,
  STARTER,
  VERDICTS,
  canExclude,
  engineState,
  excludedOf,
  filterRequests,
  formatPolicy,
  groupRequests,
  inspectsEverything,
  isEverythingWarning,
  judgedBefore,
  kindOf,
  modeOf,
  onErrorText,
  parsePolicy,
  pathOf,
  plural,
  rankRules,
  reachedState,
  scoreOf,
  severityScore,
  shortList,
  summarize,
  thresholdOf,
  verdictText,
  withExcluded,
  withMode,
  withoutExcluded,
} from './waf.js'

const root = new URL('../../../../', import.meta.url)

test('the page asks every 5 s, and for as many matches as the relay gives', () => {
  assert.equal(POLL_MS, 5000)
  assert.equal(MATCH_LIMIT, 500)
  const relay = readFileSync(new URL('dashboard/backend/internal/nodeproxy/waf.go', root), 'utf8')
  assert.match(relay, new RegExp(`wafMatchLimit\\s*=\\s*${MATCH_LIMIT}\\b`), "the relay's most")
})

test('the modes are the policy\'s, in the order of the switch', () => {
  assert.deepEqual(MODE_ORDER, ['off', 'detect', 'block'])
  for (const id of MODE_ORDER) assert.ok(MODES[id].label && MODES[id].pill && MODES[id].text)
  assert.match(MODES.detect.text, /None is refused/)
  assert.match(MODES.block.text, /403/)
})

test('the starter detects on a couple of paths, written as the node saves a policy', () => {
  const { policy } = parsePolicy(STARTER)
  assert.equal(policy.mode, 'detect')
  assert.ok(policy.inspect.paths.length >= 2)
  assert.deepEqual([...policy.inspect.paths].sort(), policy.inspect.paths, 'the node keeps the paths in order')
  assert.equal(formatPolicy(policy), STARTER)
  assert.equal(inspectsEverything(STARTER), false)
})

test("the guide's example reads back as it is written: a change made here changes only its line", () => {
  const example = readFileSync(new URL('examples/waf/policy.json', root), 'utf8')
  assert.equal(formatPolicy(parsePolicy(example).policy), example)
  assert.deepEqual(excludedOf(example), [920350])
  const { text } = withExcluded(example, 913100)
  assert.deepEqual(excludedOf(text), [913100, 920350])
  // The lines that differ: the one number added.
  const before = example.split('\n')
  const added = text.split('\n').filter((l) => !before.includes(l))
  assert.deepEqual(added, ['    913100,'])
})

test('parsePolicy says why a document cannot be changed here', () => {
  assert.match(parsePolicy('{"mode": ').error, /isn't JSON/)
  assert.match(parsePolicy('[1]').error, /isn't a JSON object/)
  assert.match(parsePolicy('null').error, /isn't a JSON object/)
  assert.deepEqual(parsePolicy('{"mode":"off"}'), { policy: { mode: 'off' } })
})

test('formatPolicy keeps the node\'s order, a key it does not know after them', () => {
  const text = formatPolicy({ exclude: [1], later: true, on_error: 'deny', mode: 'block', inspect: { paths: ['/a'] } })
  assert.deepEqual(Object.keys(JSON.parse(text)), ['mode', 'inspect', 'on_error', 'exclude', 'later'])
  assert.ok(text.endsWith('}\n'))
  assert.match(text, /^{\n  "mode": "block",\n  "inspect": {\n    "paths": \[\n      "\/a"\n    \]\n  },/)
})

test('modeOf reads a mode as the node does', () => {
  assert.equal(modeOf('{"mode": "block"}'), 'block')
  assert.equal(modeOf('{}'), 'detect', 'left out: detect')
  assert.equal(modeOf('nope'), '')
})

test('withMode changes the mode and nothing else', () => {
  const from = formatPolicy({ mode: 'detect', inspect: { paths: ['/login'] }, exclude: [920350] })
  const { text } = withMode(from, 'block')
  assert.deepEqual(JSON.parse(text), { mode: 'block', inspect: { paths: ['/login'] }, exclude: [920350] })
  assert.equal(withMode(text, 'detect').text, from)
  // A policy that names no mode gets the key first.
  assert.deepEqual(Object.keys(JSON.parse(withMode('{"paranoia": 2}', 'off').text)), ['mode', 'paranoia'])
  assert.ok(withMode('{', 'off').error)
})

test('withExcluded adds a rule once, in order; withoutExcluded puts it back', () => {
  const from = formatPolicy({ mode: 'detect', inspect: { paths: ['/login'] } })
  const one = withExcluded(from, 942100).text
  assert.deepEqual(JSON.parse(one).exclude, [942100])
  const two = withExcluded(one, 913100).text
  assert.deepEqual(JSON.parse(two).exclude, [913100, 942100])
  assert.equal(withExcluded(two, 913100).text, two, 'already out: the same document')
  assert.deepEqual(excludedOf(two), [913100, 942100])
  assert.equal(withoutExcluded(two, 913100).text, one)
  assert.equal(withoutExcluded(one, 942100).text, from, 'the last one: no exclude left')
  assert.equal(withoutExcluded(from, 5).text, from)
  assert.ok(withExcluded(from, 0).error)
  assert.ok(withExcluded(from, 'x').error)
  assert.ok(withExcluded('not json', 913100).error)
  assert.deepEqual(excludedOf('not json'), [])
  assert.deepEqual(excludedOf('{"exclude": "all"}'), [])
})

test('inspectsEverything: no path and no method, unless off', () => {
  assert.equal(inspectsEverything('{"mode": "block"}'), true)
  assert.equal(inspectsEverything('{"mode": "detect", "inspect": {}}'), true)
  assert.equal(inspectsEverything('{"mode": "detect", "inspect": {"paths": []}}'), true)
  assert.equal(inspectsEverything('{"mode": "detect", "inspect": {"methods": ["POST"]}}'), false)
  assert.equal(inspectsEverything('{"mode": "detect", "inspect": {"paths": ["/"]}}'), false)
  assert.equal(inspectsEverything('{"mode": "off"}'), false)
  assert.equal(inspectsEverything(''), false)
})

test("the node's warning for such a policy is known by its first words", () => {
  const node = readFileSync(new URL('internal/waf/waf.go', root), 'utf8')
  const said = /out = append\(out, "(every request[^"]+)"\)/.exec(node)
  assert.ok(said, 'the warning in internal/waf/waf.go')
  assert.equal(isEverythingWarning(said[1]), true)
  assert.equal(isEverythingWarning("no frontend of haproxy.cfg has the waf's lines: nothing is inspected until one does"), false)
  assert.equal(isEverythingWarning(undefined), false)
})

test('the engine and whether HAProxy reaches it, as the status says', () => {
  assert.deepEqual(engineState(null), { label: '…', tone: '' })
  assert.equal(engineState({ state: 'running' }).tone, 'ok')
  const down = engineState({ state: 'error', error: 'the engine is stopped', on_error: 'pass' })
  assert.equal(down.down, true)
  assert.equal(down.said, 'the engine is stopped')
  assert.equal(down.text, 'stopped')
  assert.equal(engineState({ state: 'error', error: 'the engine is stopped: exited' }).text, 'stopped: exited')
  assert.equal(engineState({ state: 'error' }).said, 'the engine is down')
  assert.match(down.then, /go on, uninspected/)
  assert.match(engineState({ state: 'error', error: 'x', on_error: 'deny' }).then, /503/)
  assert.match(engineState({ state: 'stopped', configured: true }).text, /the mode is off/)
  assert.match(engineState({ state: 'stopped', configured: false }).text, /waits for a policy/)

  assert.deepEqual(reachedState({ reached: 'up', mode: 'detect' }), { text: 'yes', tone: 'ok' })
  assert.equal(reachedState({ reached: 'down', mode: 'block' }).down, true)
  assert.equal(reachedState({ reached: '', mode: 'block' }).text, 'not known yet')
  assert.equal(reachedState({ reached: '', mode: 'off' }).text, 'nothing is sent')
  assert.match(onErrorText('deny'), /503/)
  assert.match(onErrorText('pass'), /uninspected/)
  assert.match(onErrorText(''), /uninspected/)
})

// What a real node's relay answered (coraza-spoa 0.9.2, Core Rule Set
// 4.32.0), newest first: a scanner in detect mode, an injection refused
// in block mode, a request under the threshold, one of the policy's own
// rules, a check of the engine's own.
const REPORT = (n, cats) => `Anomaly Scores: (Inbound Scores: blocking=${n}, detection=${n}, per_pl=${n}-0-0-0, threshold=5) - (Outbound Scores: blocking=0, detection=0, per_pl=0-0-0-0, threshold=4) - (${cats}, COMBINED_SCORE=${n})`
const MATCHES = [
  { at_unix: 1798726040, client: '10.0.2.2', uri: '/login', rule: 200002, message: 'Failed to parse request body.', data: '', request: 'EEEE', severity: 'critical', from: 'engine', blocking: true },
  { at_unix: 1798726030, client: '10.0.2.2', uri: '/login/private/x', rule: 1000001, message: 'ours', data: '', request: 'DDDD', severity: '', from: 'policy', blocking: true },
  { at_unix: 1798726020, client: '10.0.2.2', uri: '/login', rule: 980170, message: REPORT(3, 'SQLI=0, XSS=0'), data: '', request: 'CCCC', severity: '', from: 'rule_set', blocking: true },
  { at_unix: 1798726020, client: '10.0.2.2', uri: '/login', rule: 920350, message: 'Host header is a numeric IP address', data: '127.0.0.1:19701', request: 'CCCC', severity: 'warning', from: 'rule_set', blocking: true },
  { at_unix: 1798726010, client: '198.51.100.7', uri: '/login?id=1+UNION+SELECT+username,password+FROM+users', rule: 980170, message: REPORT(20, 'SQLI=20, XSS=0'), data: '', request: 'BBBB', severity: '', from: 'rule_set', blocking: true },
  { at_unix: 1798726010, client: '198.51.100.7', uri: '/login?id=1+UNION+SELECT+username,password+FROM+users', rule: 949110, message: 'Inbound Anomaly Score Exceeded (Total Score: 20)', data: '', request: 'BBBB', severity: '', from: 'rule_set', blocking: true },
  { at_unix: 1798726010, client: '198.51.100.7', uri: '/login?id=1+UNION+SELECT+username,password+FROM+users', rule: 942360, message: 'Detects concatenated basic SQL injection and SQLLFI attempts', data: 'Matched Data: 1 UNION SELECT found within ARGS:id', request: 'BBBB', severity: 'critical', from: 'rule_set', blocking: true },
  { at_unix: 1798726010, client: '198.51.100.7', uri: '/login?id=1+UNION+SELECT+username,password+FROM+users', rule: 942100, message: 'SQL Injection Attack Detected via libinjection', data: 'Matched Data: 1UEnk found within ARGS:id', request: 'BBBB', severity: 'critical', from: 'rule_set', blocking: true },
  { at_unix: 1798725957, client: '10.0.2.2', uri: '/login', rule: 980170, message: REPORT(5, 'SQLI=0, XSS=0'), data: '', request: 'AAAA', severity: '', from: 'rule_set', blocking: false },
  { at_unix: 1798725957, client: '10.0.2.2', uri: '/login', rule: 949110, message: 'Inbound Anomaly Score Exceeded (Total Score: 5)', data: '', request: 'AAAA', severity: '', from: 'rule_set', blocking: false },
  { at_unix: 1798725957, client: '10.0.2.2', uri: '/login', rule: 913100, message: 'Found User-Agent associated with security scanner', data: 'Matched Data: sqlmap found within REQUEST_HEADERS:user-agent: sqlmap/1.8.2#stable (https://sqlmap.org)', request: 'AAAA', severity: 'critical', from: 'rule_set', blocking: false },
  { at_unix: 1798725950, client: '10.0.2.2', uri: '/admin', rule: 942100, message: 'SQL Injection Attack Detected via libinjection', data: 'Matched Data: s&1 found within ARGS:q', request: 'ZZZZ', severity: 'critical', from: 'rule_set', blocking: false },
  { at_unix: 1798725950, client: '10.0.2.2', uri: '/admin', rule: 949110, message: 'Inbound Anomaly Score Exceeded (Total Score: 5)', data: '', request: 'ZZZZ', severity: '', from: 'rule_set', blocking: false },
]

test('kindOf tells the rules that found something from the rule set\'s verdict and report', () => {
  assert.equal(kindOf({ rule: 942100, from: 'rule_set' }), 'rule')
  assert.equal(kindOf({ rule: 949110, from: 'rule_set' }), 'evaluation')
  assert.equal(kindOf({ rule: 949111, from: 'rule_set' }), 'evaluation', 'early blocking')
  assert.equal(kindOf({ rule: 980170, from: 'rule_set' }), 'report')
  assert.equal(kindOf({ rule: 1000001, from: 'policy' }), 'own')
  assert.equal(kindOf({ rule: 949110, from: 'policy' }), 'own', "a rule of the policy's own, whatever its number")
  assert.equal(kindOf({ rule: 200002, from: 'engine' }), 'engine')
})

test('a score and its threshold are read from the rule set\'s own lines', () => {
  assert.equal(scoreOf('Inbound Anomaly Score Exceeded (Total Score: 20)'), 20)
  assert.equal(scoreOf(REPORT(3, 'SQLI=0')), 3)
  assert.equal(scoreOf('ours'), null)
  assert.equal(thresholdOf(REPORT(3, 'SQLI=0')), 5, "the inbound one, not the responses'")
  assert.equal(thresholdOf('ours'), null)
  assert.equal(severityScore('critical'), 5)
  assert.equal(severityScore('warning'), 3)
  assert.equal(severityScore(''), 0)
})

test('pathOf splits a URI at its query', () => {
  assert.deepEqual(pathOf('/login?id=1+UNION'), { path: '/login', query: 'id=1+UNION' })
  assert.deepEqual(pathOf('/login'), { path: '/login', query: '' })
  assert.deepEqual(pathOf(undefined), { path: '', query: '' })
})

test('groupRequests gathers the matches by request, newest first, with what became of each', () => {
  const requests = groupRequests(MATCHES)
  assert.deepEqual(
    requests.map((r) => [r.id, r.verdict, r.score]),
    [
      ['EEEE', 'other', null],
      ['DDDD', 'other', null],
      ['CCCC', 'under', 3],
      ['BBBB', 'refused', 20],
      ['AAAA', 'would', 5],
      ['ZZZZ', 'would', 5],
    ],
  )
  const refused = requests[3]
  assert.equal(refused.client, '198.51.100.7')
  assert.equal(refused.path, '/login')
  assert.equal(refused.query, 'id=1+UNION+SELECT+username,password+FROM+users')
  // The rules that found something, in the order they matched - neither
  // the evaluation nor the report.
  assert.deepEqual(refused.rules.map((x) => x.rule), [942100, 942360])
  assert.equal(refused.rules[0].severity, 'critical')
  assert.equal(refused.threshold, 5)
  // Under the threshold in block mode: every match of it says blocking,
  // and it wasn't refused.
  const under = requests[2]
  assert.equal(under.blocking, true)
  assert.equal(under.verdict, 'under')
  assert.equal(under.threshold, 5)
  assert.equal(requests[1].rules[0].kind, 'own')
  assert.equal(requests[0].rules[0].kind, 'engine')
  // Whatever order a request's rows come in.
  assert.deepEqual(groupRequests([...MATCHES].reverse()).find((r) => r.id === 'BBBB').verdict, 'refused')
  assert.deepEqual(groupRequests(undefined), [])
})

test('a match without a request\'s identifier is a request by itself', () => {
  const rows = [
    { at_unix: 2, client: 'a', uri: '/x', rule: 942100, message: 'm', data: '', request: '', from: 'rule_set', blocking: false },
    { at_unix: 1, client: 'b', uri: '/y', rule: 942100, message: 'm', data: '', request: '', from: 'rule_set', blocking: false },
  ]
  assert.deepEqual(groupRequests(rows).map((r) => r.client), ['a', 'b'])
})

test('verdictText says the outcome, and the score when there is one', () => {
  const [engine, , under, refused, would] = groupRequests(MATCHES)
  assert.equal(verdictText(refused), 'refused · score 20')
  assert.equal(verdictText(would), 'would be refused · score 5')
  assert.equal(verdictText(under), 'under the threshold · score 3')
  assert.equal(verdictText(engine), 'no score')
  for (const v of Object.values(VERDICTS)) assert.ok(v.label && v.title)
  assert.equal(VERDICTS.refused.tone, 'danger')
  assert.equal(VERDICTS.would.tone, 'warn')
})

test('rankRules ranks the rules that found something, the one that matched most first', () => {
  const rules = rankRules(MATCHES)
  assert.deepEqual(
    rules.map((r) => [r.rule, r.matches, r.requests, r.over]),
    [
      [942100, 2, 2, 2],
      [200002, 1, 1, 0],
      [913100, 1, 1, 1],
      [920350, 1, 1, 0],
      [942360, 1, 1, 1],
      [1000001, 1, 1, 0],
    ],
  )
  assert.equal(rules[0].message, 'SQL Injection Attack Detected via libinjection')
  assert.equal(rules[0].last_unix, 1798726010)
  assert.ok(!rules.some((r) => r.rule === 949110 || r.rule === 980170), "the rule set's verdict and report aren't rules to tune")
  // The same rule twice on one request: two matches, one request.
  const twice = rankRules([
    { at_unix: 1, client: 'a', uri: '/', rule: 941100, message: 'xss', data: 'ARGS:a', request: 'R', severity: 'critical', from: 'rule_set', blocking: false },
    { at_unix: 1, client: 'a', uri: '/', rule: 941100, message: 'xss', data: 'ARGS:b', request: 'R', severity: 'critical', from: 'rule_set', blocking: false },
  ])
  assert.deepEqual([twice[0].matches, twice[0].requests], [2, 1])
  assert.deepEqual(rankRules([]), [])
})

test("exclude takes out the rule set's rules and the engine's, not the policy's own", () => {
  const byRule = Object.fromEntries(rankRules(MATCHES).map((r) => [r.rule, r]))
  assert.equal(canExclude(byRule[942100]), true)
  assert.equal(canExclude(byRule[200002]), true)
  assert.equal(canExclude(byRule[1000001]), false)
  // internal/waf writes the rules taken out before the policy's own.
  const render = readFileSync(new URL('internal/waf/render.go', root), 'utf8')
  assert.ok(render.indexOf('SecRuleRemoveById') > 0 && render.indexOf('SecRuleRemoveById') < render.indexOf('range p.Directives'), 'exclude is written before the directives')
})

test('filterRequests finds a request by its client, its URI, a rule or the outcome', () => {
  const requests = groupRequests(MATCHES)
  const ids = (text) => filterRequests(requests, text).map((r) => r.id)
  assert.equal(filterRequests(requests, '  ').length, requests.length)
  assert.deepEqual(ids('198.51.100.7'), ['BBBB'])
  assert.deepEqual(ids('union'), ['BBBB'])
  assert.deepEqual(ids('942100'), ['BBBB', 'ZZZZ'])
  assert.deepEqual(ids('SQLMAP'), ['AAAA'])
  assert.deepEqual(ids('scanner'), ['AAAA'])
  assert.deepEqual(ids('would be'), ['AAAA', 'ZZZZ'])
  assert.deepEqual(ids('/login/private'), ['DDDD'])
  assert.deepEqual(ids('949110'), [], "the verdict's own number isn't a rule that found something")
  assert.deepEqual(ids('nothing like it'), [])
})

test('summarize counts the requests by outcome', () => {
  assert.deepEqual(summarize(groupRequests(MATCHES)), { requests: 6, refused: 1, would: 2, under: 1, other: 2 })
  assert.deepEqual(summarize([]), { requests: 0, refused: 0, would: 0, under: 0, other: 0 })
})

test('shortList cuts a long list of rules, and says how many are left', () => {
  assert.equal(shortList([913100, 920350]), '913100, 920350')
  assert.equal(shortList([]), '')
  const many = Array.from({ length: 500 }, (_, i) => 100001 + i)
  assert.equal(shortList(many), '100001, 100002, 100003, 100004, 100005, 100006, 100007, 100008, 100009, 100010, 100011, 100012 … and 488 more')
  assert.equal(shortList([1, 2, 3], 2), '1, 2 … and 1 more')
})

test('plural', () => {
  assert.equal(plural(1, 'request'), '1 request')
  assert.equal(plural(3, 'request'), '3 requests')
  assert.equal(plural(2, 'match', 'matches'), '2 matches')
})

test('judgedBefore names the requests matched before the policy last changed', () => {
  const requests = [{ id: 'new', at_unix: 200 }, { id: 'same', at_unix: 150 }, { id: 'old', at_unix: 100 }, { id: 'undated' }]
  assert.deepEqual(
    judgedBefore(requests, 150).map((r) => r.id),
    ['old', 'undated'],
  )
  // The policy didn't change since the node's daemon started: none.
  assert.deepEqual(judgedBefore(requests, 0), [])
  assert.deepEqual(judgedBefore(requests, undefined), [])
  assert.deepEqual(judgedBefore(null, 150), [])
})
