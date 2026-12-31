// The waf extension's page (views/Waf.jsx, docs/guide/waf-extension.md):
// what a mode means, a policy's document changed without retyping it -
// its mode, a rule taken out -, the engine's matches gathered by request
// and its rules ranked - pure, held by npm test (waf.test.js).

// POLL_MS is how often the page asks the node for its status and for what
// the engine matched, whatever the refresh interval: a status has the
// node ask HAProxy whether it reaches the engine.
export const POLL_MS = 5000

// MATCH_LIMIT is how many matches the page asks for: the relay's most.
export const MATCH_LIMIT = 500

// MODES: what the engine does with the requests the policy names, as the
// header's pill, the switch and their line say it.
export const MODES = {
  off: { label: 'Off', pill: 'Off', tone: '', text: 'Nothing is sent to the engine, which is stopped. The policy is kept.' },
  detect: {
    label: 'Detect',
    pill: 'Detecting',
    tone: 'info',
    text: 'The requests the policy names are judged, and what the engine finds is logged. None is refused.',
  },
  block: { label: 'Block', pill: 'Blocking', tone: 'ok', text: 'The requests the policy names are judged, and one the engine refuses gets a 403.' },
}

export const MODE_ORDER = ['off', 'detect', 'block']

// A starting point for a node with no policy yet, as the node would save
// it: it detects - nothing is refused - on two paths worth it.
export const STARTER = `{
  "mode": "detect",
  "inspect": {
    "paths": [
      "/admin",
      "/login"
    ]
  }
}
`

// The policy's keys in the order the node saves them (internal/waf
// Policy): a document changed here reads like the saved one.
const KEYS = ['mode', 'inspect', 'paranoia', 'threshold', 'on_error', 'exclude', 'directives']

// parsePolicy reads a policy's document: { policy } or { error } - why it
// can't be changed here. The node alone says whether it is a good one.
export function parsePolicy(text) {
  let p
  try {
    p = JSON.parse(text)
  } catch (err) {
    return { error: `it isn't JSON (${err.message})` }
  }
  if (!p || typeof p !== 'object' || Array.isArray(p)) return { error: "it isn't a JSON object" }
  return { policy: p }
}

// formatPolicy writes a policy as the node saves it: two spaces, its keys
// in the node's order, one it doesn't know after them.
export function formatPolicy(policy) {
  const out = {}
  for (const k of KEYS) if (k in policy) out[k] = policy[k]
  for (const k of Object.keys(policy)) if (!(k in out)) out[k] = policy[k]
  return JSON.stringify(out, null, 2) + '\n'
}

// modeOf is a document's mode: detect when it names none, as the node
// reads it; "" for one that can't be read.
export function modeOf(text) {
  const { policy } = parsePolicy(text)
  if (!policy) return ''
  return policy.mode || 'detect'
}

// withMode is the document with another mode: { text } or { error }.
export function withMode(text, mode) {
  const { policy, error } = parsePolicy(text)
  if (error) return { error }
  return { text: formatPolicy({ ...policy, mode }) }
}

// excludedOf are the rules a document takes out, in order; none for one
// that can't be read.
export function excludedOf(text) {
  const { policy } = parsePolicy(text || '')
  if (!policy || !Array.isArray(policy.exclude)) return []
  return policy.exclude.filter((n) => Number.isInteger(n)).sort((a, b) => a - b)
}

// withExcluded is the document with one more rule taken out - once, the
// numbers in order, as the node keeps them: { text } or { error }.
export function withExcluded(text, rule) {
  const { policy, error } = parsePolicy(text)
  if (error) return { error }
  if (!Number.isInteger(rule) || rule < 1) return { error: `${rule} isn't a rule's number` }
  const exclude = [...new Set([...(Array.isArray(policy.exclude) ? policy.exclude : []), rule])].sort((a, b) => a - b)
  return { text: formatPolicy({ ...policy, exclude }) }
}

// withoutExcluded puts a rule back: the document without it in exclude,
// and without the key when it was the last.
export function withoutExcluded(text, rule) {
  const { policy, error } = parsePolicy(text)
  if (error) return { error }
  const exclude = (Array.isArray(policy.exclude) ? policy.exclude : []).filter((n) => n !== rule)
  const next = { ...policy, exclude }
  if (!exclude.length) delete next.exclude
  return { text: formatPolicy(next) }
}

// inspectsEverything: the document names no path and no method - every
// request of the protected frontends goes to the engine, unless the mode
// is off.
export function inspectsEverything(text) {
  const { policy } = parsePolicy(text || '')
  if (!policy || policy.mode === 'off') return false
  const { paths, methods } = policy.inspect || {}
  return !(Array.isArray(paths) && paths.length) && !(Array.isArray(methods) && methods.length)
}

// isEverythingWarning: the node's warning for such a policy, in its own
// words - the one shown first, and loudest.
export function isEverythingWarning(warning) {
  return /^every request\b/i.test(String(warning || ''))
}

// The engine, as the status says it: its pill, and what a state other
// than running means for the requests the policy names.
export function engineState(st) {
  if (!st) return { label: '…', tone: '' }
  if (st.state === 'running') return { label: 'engine running', tone: 'ok', text: 'running' }
  if (st.state === 'error') {
    const then = st.on_error === 'deny' ? 'an inspected request is refused with a 503' : 'the inspected requests go on, uninspected'
    // The node's words ("the engine is stopped: exited"), and their end
    // for a line that is already the engine's.
    const said = st.error || 'the engine is down'
    return { label: 'engine down', tone: 'danger', text: said.replace(/^the engine is /, ''), said, down: true, then }
  }
  // Stopped: off, or no policy - nothing to judge.
  return { label: 'engine stopped', tone: '', text: st.configured ? 'stopped - the mode is off' : 'stopped - it waits for a policy' }
}

// reachedState: whether HAProxy reaches the engine - its backend's
// server, checked every second. "" from the node: HAProxy hasn't said
// yet, or nothing is sent.
export function reachedState(st) {
  if (st?.reached === 'up') return { text: 'yes', tone: 'ok' }
  if (st?.reached === 'down') return { text: 'no', tone: 'danger', down: true }
  return { text: st?.mode && st.mode !== 'off' ? 'not known yet' : 'nothing is sent', tone: '' }
}

// onErrorText: what an inspected request gets when the engine doesn't
// answer.
export function onErrorText(onError) {
  return onError === 'deny' ? 'deny - it is refused with a 503' : 'pass - it goes on, uninspected'
}

// What the engine matched (GET /api/haproxy/waf/matches, the node's own
// account of it): one row a rule that matched on one request, the newest
// first. A request's rows share
// `request`. Beside the rules that found something, the rule set logs
// two of its own once a request has a score: its evaluation, when the
// score reaches the threshold ("Inbound Anomaly Score Exceeded (Total
// Score: 20)", rules 949xxx), and its report of the scores (980xxx).
// `blocking` says the engine was refusing then - of every row of a
// request in block mode, of none in detect mode.

// kindOf is what a row is: the rule set's verdict on a request's score
// ("evaluation"), its report of the scores ("report"), or a rule that
// found something - the rule set's ("rule"), the engine's own settings'
// ("engine"), the policy's ("own").
export function kindOf(match) {
  if (match.from === 'policy') return 'own'
  if (match.from === 'engine') return 'engine'
  const family = Math.floor(match.rule / 1000)
  if (family === 949 || family === 959) return 'evaluation'
  if (family === 980) return 'report'
  return 'rule'
}

// What a rule's severity adds to a request's score (the rule set's
// anomaly scoring): the threshold's default, 5, is one critical match.
export const SEVERITY_SCORE = { critical: 5, error: 4, warning: 3, notice: 2 }

export function severityScore(severity) {
  return SEVERITY_SCORE[severity] || 0
}

// scoreOf reads a request's score from the rule set's own lines: the
// evaluation's "(Total Score: 20)", the report's "Inbound Scores:
// blocking=20". null when the line says none.
export function scoreOf(message) {
  const m = /Total Score: (\d+)/.exec(message || '') || /Inbound Scores: blocking=(\d+)/.exec(message || '')
  return m ? Number(m[1]) : null
}

// thresholdOf reads the threshold a request was judged against from the
// report's line ("…per_pl=3-0-0-0, threshold=5) - (Outbound…").
export function thresholdOf(message) {
  const m = /Inbound Scores:[^)]*threshold=(\d+)/.exec(message || '')
  return m ? Number(m[1]) : null
}

// pathOf splits a request's URI: its path, and its query string.
export function pathOf(uri) {
  const s = String(uri || '')
  const i = s.indexOf('?')
  return i < 0 ? { path: s, query: '' } : { path: s.slice(0, i), query: s.slice(i + 1) }
}

// groupRequests gathers the rows by request, the newest request first:
// who asked, what, the rules that found something (in the order they
// matched), and what became of it -
//   refused: its score reached the threshold while the engine refused;
//   would:   it reached the threshold in detect mode - block mode would
//            have refused it;
//   under:   rules of the rule set matched, under the threshold;
//   other:   only rules that don't score - the policy's own, the
//            engine's checks: what they do with a request is theirs.
// A row without a request's identifier is a request by itself.
export function groupRequests(matches) {
  const byID = new Map()
  let lone = 0
  for (const m of matches || []) {
    const id = m.request || `-${lone++}`
    let r = byID.get(id)
    if (!r) {
      r = { id, at_unix: m.at_unix, client: m.client, uri: m.uri, ...pathOf(m.uri), rules: [], score: null, threshold: null, evaluated: false, blocking: false }
      byID.set(id, r)
    }
    r.at_unix = Math.max(r.at_unix || 0, m.at_unix || 0)
    if (m.blocking) r.blocking = true
    const kind = kindOf(m)
    if (kind === 'evaluation') {
      r.evaluated = true
      r.score = scoreOf(m.message) ?? r.score
    } else if (kind === 'report') {
      r.score = r.score ?? scoreOf(m.message)
      r.threshold = thresholdOf(m.message)
    } else {
      // The rows come newest first: a request's rules in the order they matched.
      r.rules.unshift({ rule: m.rule, message: m.message, data: m.data, severity: m.severity || '', kind })
    }
  }
  const out = [...byID.values()]
  for (const r of out) {
    if (r.evaluated) r.verdict = r.blocking ? 'refused' : 'would'
    else if (r.rules.some((x) => x.kind === 'rule')) r.verdict = 'under'
    else r.verdict = 'other'
  }
  // Newest first; the relay's order for requests of the same second.
  return out
    .map((r, i) => [r, i])
    .sort(([a, i], [b, j]) => (b.at_unix || 0) - (a.at_unix || 0) || i - j)
    .map(([r]) => r)
}

// judgedBefore are the requests matched before the policy last changed
// on the node (the status' policy_changed_unix; 0: it didn't change since
// the node's daemon started): another policy judged them - a rule taken
// out since still shows in theirs.
export function judgedBefore(requests, changedUnix) {
  if (!changedUnix) return []
  return (requests || []).filter((r) => (r.at_unix || 0) < changedUnix)
}

// VERDICTS: a request's outcome as its badge says it.
export const VERDICTS = {
  refused: { label: 'refused', tone: 'danger', title: 'Its score reached the threshold while the engine refused: it got a 403 - where the engine answered in time.' },
  would: { label: 'would be refused', tone: 'warn', title: 'Its score reached the threshold in detect mode: it went on. Block mode refuses it.' },
  under: { label: 'under the threshold', tone: '', title: 'Rules matched, and its score stayed under the threshold: it went on.' },
  other: { label: 'no score', tone: '', title: 'Only rules that add to no score matched: what they do with a request is their own.' },
}

// verdictText is a request's badge: its outcome, and its score when the
// rule set gave one ("would be refused · score 20").
export function verdictText(request) {
  const v = VERDICTS[request.verdict] || VERDICTS.other
  return request.score == null ? v.label : `${v.label} · score ${request.score}`
}

// rankRules ranks the rules that found something by how often they
// matched - then by how many requests, then by number: each with its
// message, its severity, whose it is, when it last matched, and how many
// of its requests reached the threshold. The rule set's evaluation and
// report aren't rules to tune: they aren't ranked.
export function rankRules(matches) {
  const byRule = new Map()
  for (const r of groupRequests(matches)) {
    const seen = new Set()
    for (const x of r.rules) {
      let e = byRule.get(x.rule)
      if (!e) {
        e = { rule: x.rule, message: x.message, severity: x.severity, kind: x.kind, matches: 0, requests: 0, over: 0, last_unix: 0 }
        byRule.set(x.rule, e)
      }
      e.matches++
      if (!seen.has(x.rule)) {
        seen.add(x.rule)
        e.requests++
        if (r.evaluated) e.over++
        e.last_unix = Math.max(e.last_unix, r.at_unix || 0)
      }
    }
  }
  return [...byRule.values()].sort((a, b) => b.matches - a.matches || b.requests - a.requests || a.rule - b.rule)
}

// canExclude: the policy's exclude takes a rule out when it is the rule
// set's or the engine's - one of the policy's own directives is read
// after it, and is taken out where it was written.
export function canExclude(rule) {
  return rule.kind === 'rule' || rule.kind === 'engine'
}

// filterRequests keeps the requests a text names, case ignored: in the
// client's address, the URI, a rule's number, message or matched data,
// or the outcome's words. An empty text keeps them all.
export function filterRequests(requests, text) {
  const needle = String(text || '')
    .trim()
    .toLowerCase()
  if (!needle) return requests
  return requests.filter((r) =>
    [r.client, r.uri, verdictText(r), ...r.rules.flatMap((x) => [String(x.rule), x.message, x.data])].some((s) =>
      String(s || '')
        .toLowerCase()
        .includes(needle),
    ),
  )
}

// summarize counts the requests by outcome.
export function summarize(requests) {
  const out = { requests: requests.length, refused: 0, would: 0, under: 0, other: 0 }
  for (const r of requests) out[r.verdict]++
  return out
}

// shortList writes rules' numbers on a line: the first ones, then how
// many more - a policy may take five hundred out.
export function shortList(numbers, max = 12) {
  if (numbers.length <= max) return numbers.join(', ')
  return `${numbers.slice(0, max).join(', ')} … and ${numbers.length - max} more`
}

// plural: "1 request", "3 requests".
export function plural(n, one, many) {
  return `${n} ${n === 1 ? one : many || one + 's'}`
}
