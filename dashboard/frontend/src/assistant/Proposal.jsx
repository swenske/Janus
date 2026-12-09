import { Check, ClipboardCheck, X } from 'lucide-react'
import { useState } from 'react'
import { useEditing } from '../shared/editing.js'
import { aiPost } from './api.js'
import './assistant.css'
import { diffClass, newer, STATE_LABEL, STATE_TONE } from './proposal.js'

// ProposalCard is a change the assistant proposes: what, why, how it's
// applied and undone - approved or rejected here, by the person who
// asked, in edit mode. The server decides once and checks everything
// again; the buttons are a convenience.
export default function ProposalCard({ p: given, onDecided }) {
  const { editing } = useEditing()
  const [local, setLocal] = useState(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(null)
  const p = newer(given, local)

  const decide = (verb) => {
    setBusy(true)
    setError(null)
    aiPost(`/api/ai/proposals/${p.id}/${verb}`, {})
      .then(
        (q) => {
          setLocal(q)
          onDecided?.()
        },
        (e) => setError(e.message || String(e)),
      )
      .finally(() => setBusy(false))
  }
  const pending = p.state === 'pending'
  return (
    <div className={`ai-proposal ${p.state}`}>
      <div className="ai-proposal-head">
        <ClipboardCheck size={14} />
        <strong>{p.title}</strong>
        <span className={`badge small ${STATE_TONE[p.state] || ''}`}>{STATE_LABEL[p.state] || p.state}</span>
      </div>
      {p.via && <p className="muted small">From the MCP client “{p.via}”</p>}
      {p.why && <p className="ai-text">{p.why}</p>}
      {p.change && (
        <pre className="ai-diff small">
          {p.change
            .replace(/\n$/, '')
            .split('\n')
            .map((l, i) => (
              <span key={i} className={diffClass(l)}>
                {l}
                {'\n'}
              </span>
            ))}
        </pre>
      )}
      {p.notes?.length > 0 && (
        <ul className="muted small ai-proposal-notes">
          {p.notes.map((n) => (
            <li key={n}>{n}</li>
          ))}
        </ul>
      )}
      {p.result && !pending && <p className={`small ${p.state === 'failed' ? 'ai-bad' : 'muted'}`}>{p.result}</p>}
      {error && <p className="small ai-bad">{error}</p>}
      {pending &&
        (editing ? (
          <div className="row ai-proposal-actions">
            <button className="primary" disabled={busy} onClick={() => decide('approve')}>
              <Check size={14} /> Approve and apply
            </button>
            <button disabled={busy} onClick={() => decide('reject')}>
              <X size={14} /> Reject
            </button>
            <span className="muted small">
              until {new Date(p.expires).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}, on {p.node_name}, as you
            </span>
          </div>
        ) : (
          <p className="muted small">Turn editing on (top bar) to approve or reject it.</p>
        ))}
    </div>
  )
}
