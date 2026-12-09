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

// newer is the later of two views of a proposal: the one the stream
// or the conversation gave, the one a decision here answered.
export function newer(a, b) {
  if (!b || !a || a.id !== b.id) return a || b
  return ORDER.indexOf(b.state) > ORDER.indexOf(a.state) ? b : a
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
