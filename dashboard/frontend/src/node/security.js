// The security extension's page (views/Security.jsx, docs/guide/
// security-extension.md): the lines a frontend takes, how long a block
// lasts, what a list's state is, the addresses typed in a field - pure,
// held by npm test (security.test.js).

// The lines of examples/security/haproxy.cfg marked "security", as the
// guide shows them: an HTTP frontend's, and the two a TCP frontend takes
// (HAProxy sees no request there). security.test.js keeps them the
// example's.
export const HTTP_LINES = `# security: count each client - an IPv4 address, an IPv6 /64 - and
# refuse the ones the node blocked (sc2, or any counter this
# configuration doesn't use).
tcp-request connection track-sc2 src,ipmask(32,64) table janus_security
tcp-request connection reject if { sc2_get_gpt0 eq 1 }
# security: the crawlers of AI companies, while the policy blocks them.
http-request deny deny_status 403 if { req.fhdr(user-agent),lower,map_sub_int(/etc/haproxy/janus-security/ai-bots.map,0) gt 0 }
# security: known probes add to the client's score - by the path asked
# for, by the User-Agent of a scanner.
http-request sc-add-gpc(0,2) path,lower,map_beg_int(/etc/haproxy/janus-security/paths.map,0)
http-request sc-add-gpc(0,2) req.fhdr(user-agent),lower,map_sub_int(/etc/haproxy/janus-security/agents.map,0)
# security: a refused sign-in counts against the client.
http-after-response sc-inc-gpc(1,2) if { status 401 403 }`

export const TCP_LINES = `# security
tcp-request connection track-sc2 src,ipmask(32,64) table janus_security
tcp-request connection reject if { sc2_get_gpt0 eq 1 }`

// A starting point for a node with no policy yet: it observes, allows
// nobody in particular, and detects with the node's defaults.
export const STARTER = `{
  "mode": "observe",
  "allow": [],
  "detection": {}
}
`

// How long a block or an allow lasts: 0 is until it is taken back.
export const DURATIONS = [
  { seconds: 3600, label: '1 h' },
  { seconds: 12 * 3600, label: '12 h' },
  { seconds: 7 * 86400, label: '7 d' },
  { seconds: 0, label: 'Until unblocked', allow: 'Until removed' },
]

// parseTargets reads the addresses and prefixes typed in a field - one a
// line, or separated by commas or spaces - each once, in their order.
export function parseTargets(text) {
  const out = []
  for (const t of String(text || '').split(/[\s,;]+/)) {
    if (t && !out.includes(t)) out.push(t)
  }
  return out
}

// addressOf is an address of a decision's target, to explain it: the
// target itself, or its prefix's first address.
export function addressOf(target) {
  return String(target || '').split('/')[0]
}

// The words for an action: a decision's or a list's, and the verdict an
// explanation gives ("": nothing is held against the address).
const ACTIONS = {
  block: { label: 'block', verdict: 'refused', tone: 'danger' },
  allow: { label: 'allow', verdict: 'never refused', tone: 'ok' },
  observe: { label: 'observe', verdict: 'counted, not refused', tone: 'warn' },
}

export function actionTone(action) {
  return ACTIONS[action]?.tone || ''
}

export function actionLabel(action) {
  return ACTIONS[action]?.label || '–'
}

export function verdictLabel(verdict) {
  return ACTIONS[verdict]?.verdict || 'nothing held against it'
}

// MODES: what the module does with a match, as the header's pill and
// its line say it.
export const MODES = {
  off: { label: 'Off', tone: '', text: 'Nothing is looked at, nothing is refused.' },
  observe: {
    label: 'Observing',
    tone: 'info',
    text: 'Matches are counted and logged, never refused. What the node would block is recorded as a decision that refuses nothing.',
  },
  block: { label: 'Blocking', tone: 'ok', text: 'A match is refused in the kernel, before HAProxy takes the connection.' },
}

// listState is a list's state in a word, and its tone: disabled in the
// policy, its last fetch's failure, not fetched yet, or ok.
export function listState(list) {
  if (!list.enabled) return { text: 'disabled', tone: '' }
  if (list.error) return { text: list.error, tone: 'danger', error: true }
  if (!list.fetched_at_unix) return { text: 'not fetched yet', tone: 'warn' }
  return { text: 'ok', tone: 'ok' }
}

// byOf is who made a decision: the account, the node's detection, or
// where it came from when nobody is named.
export function byOf(decision) {
  return decision.by || decision.origin || '–'
}

// untilText says when a decision ends: "until unblocked" for one that
// only taking it back ends - "until removed" for an allow.
export function untilText(decision, fmt) {
  if (decision.until_unix) return fmt(decision.until_unix * 1000)
  return decision.action === 'allow' ? 'until removed' : 'until unblocked'
}

// scoreText is what HAProxy counts against an address, by cause: "auth
// 2, probe 15".
export function scoreText(score) {
  return Object.entries(score || {})
    .filter(([, v]) => v > 0)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([cause, v]) => `${cause} ${v}`)
    .join(', ')
}

// needsForce: the node refused a block it would make if forced - the
// address the request comes from, a prefix wider than it blocks by
// default (the relay's 409, with the node's sentence).
export function needsForce(err) {
  return err?.status === 409
}
