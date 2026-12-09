import { Check, ClipboardCheck, Download, Undo2, X } from 'lucide-react'
import { useEffect, useState } from 'react'
import { useEditing } from '../shared/editing.js'
import { aiFetch, aiPost } from './api.js'
import './assistant.css'
import { diffClass, downloadState, newer, sizeText, STATE_LABEL, STATE_TONE, trialState } from './proposal.js'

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
  const [now, setNow] = useState(() => Date.now())
  const trial = trialState(p, now)

  // A trial's card asks where it is (the conversation's copy may be
  // older), and turns into "over" at its time.
  const waiting = trial === 'waiting'
  useEffect(() => {
    if (!waiting) return undefined
    let live = true
    aiFetch(`/api/ai/proposals/${p.id}`).then(
      (q) => live && setLocal((l) => newer(l, q)),
      () => {},
    )
    const ms = Date.parse(p.trial.revert_at) - Date.now()
    const timer = setTimeout(() => setNow(Date.now()), Math.max(0, ms) + 500)
    return () => {
      live = false
      clearTimeout(timer)
    }
  }, [waiting, p.id, p.trial?.revert_at])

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
  const until = (t) => new Date(t).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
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
      {p.result &&
        !pending &&
        (p.result.includes('\n') ? (
          <pre className="ai-result small">{p.result}</pre>
        ) : (
          <p className={`small ${p.state === 'failed' ? 'ai-bad' : 'muted'}`}>{p.result}</p>
        ))}
      {p.download &&
        (downloadState(p, now) === 'ready' ? (
          <p className="small ai-download">
            <a href={`/api/ai/captures/${p.download.id}`} download={p.download.name}>
              <Download size={14} /> {p.download.name}
            </a>{' '}
            <span className="muted">
              {sizeText(p.download.size)}, yours only, until {new Date(p.download.expires).toLocaleString([], { dateStyle: 'short', timeStyle: 'short' })}
            </span>
          </p>
        ) : (
          <p className="muted small">The capture ({p.download.name}) was kept 24 hours: it's gone.</p>
        ))}
      {trial === 'waiting' && (
        <div className="ai-trial">
          <p className="small">
            <strong>On trial until {until(p.trial.revert_at)}</strong> - it stays only if you confirm it; otherwise {p.node_name} puts the previous values back by itself.
          </p>
          {editing ? (
            <div className="row ai-proposal-actions">
              <button className="primary" disabled={busy} onClick={() => decide('confirm')}>
                <Check size={14} /> Confirm
              </button>
              <button disabled={busy} onClick={() => decide('undo')}>
                <Undo2 size={14} /> Undo now
              </button>
            </div>
          ) : (
            <p className="muted small">Turn editing on (top bar) to confirm or undo it.</p>
          )}
        </div>
      )}
      {trial === 'over' && <p className="muted small">The trial ended at {until(p.trial.revert_at)}: unless it was confirmed elsewhere (System › Sysctl), {p.node_name} put the previous values back.</p>}
      {(trial === 'confirmed' || trial === 'undone') && <p className="small ai-settled">{p.trial.result}</p>}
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
