// The Security page's model (SecuritySharing.jsx): the settings of the
// blocks shared across the fleet as the page edits them, what it sends,
// and what the nodes' rows add up to - kept apart so npm test holds them
// (securitySharing.test.js). The Controller's side: dashboard/backend/
// security_share.go, internal/secshare.

// What a setting left out means (internal/secshare's defaults): the
// whole fleet, a block lent 15 minutes, 100 new blocks a node an hour,
// the operators' blocks and the nodes' own both shared.
export const DEFAULTS = { scope: 'fleet', lend: '15m', per_node_per_hour: 100 }

// The most new blocks one node may give in an hour (secshare.MaxPerHour).
export const MAX_PER_HOUR = 10000

// How long a shared block may be lent: a minute at least, a day at most.
const LENDS = [
  ['5m', '5 min'],
  ['15m', '15 min'],
  ['30m', '30 min'],
  ['1h', '1 h'],
  ['6h', '6 h'],
  ['24h', '24 h'],
]

// lendChoices are the times offered, and the saved one when it is none
// of them - set through the API -, as it is written.
export function lendChoices(saved) {
  const mine = saved || DEFAULTS.lend
  return LENDS.some(([v]) => v === mine) ? LENDS : [[mine, mine], ...LENDS]
}

// draftOf is the saved settings (GET /api/security-sharing's) as the page
// edits them, what was left out filled in with what it means.
export function draftOf(s) {
  return {
    enabled: !!s?.enabled,
    scope: s?.scope || DEFAULTS.scope,
    lend: s?.lend || DEFAULTS.lend,
    per_node_per_hour: String(s?.per_node_per_hour || DEFAULTS.per_node_per_hour),
    manual: s?.manual !== false,
    detected: s?.detected !== false,
  }
}

// perHourError says what is wrong with the hourly bound typed, or "".
export function perHourError(text) {
  const t = String(text).trim()
  if (!/^\d+$/.test(t) || Number(t) < 1 || Number(t) > MAX_PER_HOUR) return `A whole number from 1 to ${MAX_PER_HOUR.toLocaleString('en-US')}`
  return ''
}

// settingsOf is a draft as PUT /api/security-sharing takes it: every
// setting as the page shows it - what is saved is what was seen.
export function settingsOf(d) {
  return {
    enabled: d.enabled,
    scope: d.scope,
    lend: d.lend,
    per_node_per_hour: Number(String(d.per_node_per_hour).trim()) || DEFAULTS.per_node_per_hour,
    manual: d.manual,
    detected: d.detected,
  }
}

// dirty: the draft says something else than the saved settings.
export function dirty(draft, saved) {
  return JSON.stringify(settingsOf(draft)) !== JSON.stringify(settingsOf(draftOf(saved)))
}

// counts are the nodes' rows added up: how many have the extension, the
// blocks given and held from the others, those held back, the nodes with
// an error - and when the Controller last looked.
export function counts(nodes) {
  const out = { nodes: 0, extension: 0, gives: 0, receives: 0, held_back: 0, errors: 0, checked: '' }
  for (const n of nodes || []) {
    out.nodes++
    if (n.extension) out.extension++
    out.gives += n.gives || 0
    out.receives += n.receives || 0
    out.held_back += n.held_back || 0
    if (n.error) out.errors++
    if (n.checked && n.checked > out.checked) out.checked = n.checked
  }
  return out
}

// whatIsShared says which blocks a node gives the others, in a few words.
export function whatIsShared(s) {
  const manual = s?.manual !== false
  const detected = s?.detected !== false
  if (manual && detected) return "the operators' blocks and the nodes' own"
  if (manual) return "the operators' blocks"
  if (detected) return "the nodes' own blocks"
  return 'no block'
}
