// The security extension's page (views/Security.jsx, docs/guide/
// security-extension.md): the lines a frontend takes, how long a block
// lasts, what a list's state is, the addresses typed in a field, what an
// application's counts say there is to fix - pure, held by npm test
// (security.test.js).

// The lines of examples/security/haproxy.cfg marked "security", block by
// block as the guide shows them: what an HTTP frontend takes, the two a
// TCP frontend takes (HAProxy sees no request there), and the ones that
// count clients by TLS fingerprint - on a frontend that ends TLS, and on
// TCP passed through. security.test.js keeps each the example's.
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
# security: a client that says it is a crawler whose ranges the policy
# has, from an address outside them, is a fake.
http-request set-var(txn.janus_crawler) req.fhdr(user-agent),lower,map_sub(/etc/haproxy/janus-security/crawlers.map)
http-request sc-add-gpc(0,2) int(25) if { var(txn.janus_crawler) -m found } !{ src,map_ip(/etc/haproxy/janus-security/crawler-ranges.map),strcmp(txn.janus_crawler) eq 0 }
# security: a refused sign-in counts against the client.
http-after-response sc-inc-gpc(1,2) if { status 401 403 }`

export const TCP_LINES = `# security
tcp-request connection track-sc2 src,ipmask(32,64) table janus_security
tcp-request connection reject if { sc2_get_gpt0 eq 1 }`

// A frontend that ends TLS: JA3's fingerprint, which HAProxy has only
// with tune.ssl.capture-buffer-size in the global section.
export const TLS_FINGERPRINT_LINES = `# security: count each TLS fingerprint, refuse the ones refused (sc1,
# or any other counter this configuration doesn't use).
http-request set-var-fmt(txn.janus_fp) "%[ssl_fc_protocol_hello_id],%[ssl_fc_cipherlist_bin(1),be2dec(-,2)],%[ssl_fc_extlist_bin(1),be2dec(-,2)],%[ssl_fc_eclist_bin(1),be2dec(-,2)],%[ssl_fc_ecformats_bin,be2dec(-,1)]" if { ssl_fc_cipherlist_bin(1) -m found }
http-request track-sc1 var(txn.janus_fp),digest(md5),hex,lower table janus_security_fp if { var(txn.janus_fp) -m found }
http-request sc-inc-gpc(0,1)
http-request deny deny_status 403 if { sc1_get_gpt0 eq 1 }`

// TCP passed through: HAProxy 3.2 and later read the ClientHello without
// ending TLS.
export const TCP_FINGERPRINT_LINES = `# security: the fingerprint of TLS passed through (HAProxy 3.2 and later).
tcp-request inspect-delay 5s
tcp-request content set-var-fmt(sess.janus_fp) "%[req.ssl_cipherlist,hex],%[req.ssl_supported_groups,hex],%[req.ssl_sigalgs,hex],%[req.ssl_keyshare_groups,hex],%[req.ssl_alpn]" if { req.ssl_hello_type 1 }
tcp-request content track-sc1 var(sess.janus_fp),digest(md5),hex,lower table janus_security_fp if { var(sess.janus_fp) -m found }
tcp-request content sc-inc-gpc(0,1) if { var(sess.janus_fp) -m found }
tcp-request content reject if { sc1_get_gpt0 eq 1 }`

// What the fingerprint lines need of the global section, on a frontend
// that ends TLS.
export const TLS_FINGERPRINT_GLOBAL = 'tune.ssl.capture-buffer-size 512'

// A starting point for a node with no policy yet: it observes, allows
// nobody in particular, and detects with the node's defaults.
export const STARTER = `{
  "mode": "observe",
  "allow": [],
  "detection": {}
}
`

// How long a block, an allow or a fingerprint's refusal lasts: 0 is
// until it is taken back, said in each one's own words.
export const DURATIONS = [
  { seconds: 3600, label: '1 h' },
  { seconds: 12 * 3600, label: '12 h' },
  { seconds: 7 * 86400, label: '7 d' },
  { seconds: 0, label: 'Until unblocked', allow: 'Until removed', refuse: 'Until let in again' },
]

// durationLabel is a duration's choice for what is decided: "block",
// "allow", or "refuse" - a fingerprint.
export function durationLabel(d, kind) {
  return d[kind] || d.label
}

// POLL_MS is how often the page asks the node for its status, its
// decisions and its fingerprints, whatever the refresh interval: each
// answer has the node read its rules' counters or HAProxy's tables.
export const POLL_MS = 5000

// isFingerprint: 32 hexadecimal digits, as the node shows a TLS
// fingerprint - the MD5 of how a client's software greets a server.
export function isFingerprint(s) {
  return /^[0-9a-f]{32}$/i.test(String(s || '').trim())
}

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
  if (list.wanted) return { text: 'waiting to be given it', tone: 'warn' }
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

// What the node heard by syslog from the applications behind it (the
// status's syslog; the guide's "What applications log").

// syslogState: where the node listens for the applications' lines, or
// why it doesn't.
export function syslogState(syslog) {
  if (syslog?.error) return { listening: false, text: syslog.error }
  return { listening: true, text: syslog?.listen || '' }
}

// sourceHints are what one application's counts say there is to look at,
// in words (the guide's "Which client a line is held against", its last
// paragraph): lines read and none matched - no sign-in refused yet, or a
// pattern to fix -, matches that never found a client - no server at the
// sender's address, or no frontend that counts its clients -, lines left
// unread past the rate a source is read at. [{tone, text}], none when
// there is nothing to say.
export function sourceHints(source) {
  const s = source || {}
  const out = []
  if (s.lines > 0 && !s.matched) {
    // Not a fault by itself: an application logs much else.
    out.push({ tone: '', text: 'it reads lines and none matched: no sign-in was refused yet, or its match has a pattern to fix.' })
  }
  if (s.matched > 0 && !s.attributed && !s.ambiguous) {
    out.push({
      tone: 'warn',
      text: 'its matches found no client: HAProxy has no server at the address its lines come from, or no frontend that counts its clients - and a line that names an address the node never saw is not believed.',
    })
  }
  if (s.dropped > 0) {
    out.push({ tone: 'warn', text: `${s.dropped === 1 ? '1 line was' : `${s.dropped} lines were`} left unread: a source is read up to 200 lines a second.` })
  }
  return out
}
