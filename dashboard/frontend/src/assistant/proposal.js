// What a proposal's card shows, apart from React (node tests).

export const STATE_LABEL = {
  pending: 'waiting for you',
  running: 'applying…',
  applied: 'applied',
  failed: 'not applied',
  rejected: 'rejected',
  expired: 'no decision',
}

export const STATE_TONE = { pending: 'info', running: 'info', applied: 'ok', failed: 'warn', rejected: '', expired: '' }

const ORDER = ['pending', 'running', 'applied', 'failed', 'rejected', 'expired']

// A trial settled (confirmed or undone) comes after the same state.
const rank = (p) => ORDER.indexOf(p.state) * 2 + (p.trial?.settled ? 1 : 0)

// newer is the later of two views of a proposal: the one the stream
// or the conversation gave, the one a decision here answered.
export function newer(a, b) {
  if (!b || !a || a.id !== b.id) return a || b
  return rank(b) > rank(a) ? b : a
}

// trialState is where an applied change on trial is at now (ms): none
// (no trial), waiting (to confirm or undo), over (its time passed - the
// node put the values back unless confirmed elsewhere), confirmed,
// undone.
export function trialState(p, now) {
  const t = p?.trial
  if (!t || p.state !== 'applied') return 'none'
  if (t.settled) return t.settled
  return now < Date.parse(t.revert_at) ? 'waiting' : 'over'
}

// downloadState is whether a file the proposal left (a packet capture)
// can still be downloaded at now (ms): none, ready, gone.
export function downloadState(p, now) {
  const d = p?.download
  if (!d) return 'none'
  return now < Date.parse(d.expires) ? 'ready' : 'gone'
}

// sizeText is a byte count for people.
export function sizeText(n) {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MiB`
  if (n >= 1 << 10) return `${(n / (1 << 10)).toFixed(1)} KiB`
  return `${n} bytes`
}

// diffClass is a diff line's class.
export function diffClass(line) {
  if (line.startsWith('@@')) return 'hunk'
  if (line.startsWith('+')) return 'add'
  if (line.startsWith('-')) return 'del'
  return ''
}

// withProposal is entries with p's card updated.
export function withProposal(entries, p) {
  let found = false
  const out = entries.map((e) => {
    if (e.kind === 'proposal' && e.proposal?.id === p.id) {
      found = true
      return { ...e, proposal: newer(e.proposal, p) }
    }
    return e
  })
  return found ? out : [...out, { kind: 'proposal', proposal: p }]
}
