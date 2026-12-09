import { Plus, Save } from 'lucide-react'
import { useEffect, useState } from 'react'
import { useEditing } from '../shared/editing.js'
import { aiFetch, aiPost } from './api.js'
import ConnectorCard from './ConnectorCard.jsx'
import { mineDraftOf, mineOf, newConnector } from './admin.js'

// Mine is the user's own connectors, in the panel - when an admin lets
// users add them (AI › Let users add their own connectors). Each is
// theirs only: their key, their local model; the Controller reaches a
// public address, or a private one the admin listed.
export default function Mine({ onSaved }) {
  const { editing } = useEditing()
  const readOnly = !editing
  const [view, setView] = useState(null)
  const [draft, setDraft] = useState(null)
  const [tests, setTests] = useState({})
  const [error, setError] = useState(null)
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    aiFetch('/api/ai/my-connectors').then((v) => {
      setView(v)
      setDraft(mineDraftOf(v))
    }, setError)
  }, [])

  if (error && !view) return <p className="ai-error small">{error.message}</p>
  if (!view || !draft) return <p className="muted small">Loading…</p>

  const setConn = (i, patch) => setDraft(draft.map((c, j) => (j === i ? { ...c, ...patch } : c)))
  const test = async (i) => {
    const c = mineOf(draft)[i]
    setTests((t) => ({ ...t, [c.id]: { running: true } }))
    try {
      const r = await aiPost('/api/ai/my-connectors/test', c)
      setTests((t) => ({ ...t, [c.id]: { ok: true, models: r.models || [] } }))
    } catch (e) {
      setTests((t) => ({ ...t, [c.id]: { ok: false, detail: e.message } }))
    }
  }
  const save = async () => {
    setBusy(true)
    setError(null)
    try {
      const v = await aiPost('/api/ai/my-connectors', { connectors: mineOf(draft) }, 'PUT')
      setView(v)
      setDraft(mineDraftOf(v))
      onSaved?.()
    } catch (e) {
      setError(e)
    } finally {
      setBusy(false)
    }
  }
  const changed = JSON.stringify(mineOf(draft)) !== JSON.stringify(mineOf(mineDraftOf(view))) || draft.some((c) => c.api_key)

  return (
    <div className="stack ai-mine">
      <h4>Your connectors</h4>
      <p className="muted small">
        Yours only: your own API key, your own model - questions on them go where you choose, and spend none of the shared daily
        tokens. The Controller connects to them directly: a public address, or a private one an admin listed
        {view.private_hosts.length > 0 ? ` (${view.private_hosts.join(', ')})` : ' (none yet)'}.
      </p>
      {!view.allowed && <p className="ai-error small">An admin turned personal connectors off: these stay saved, unused.</p>}
      {draft.length === 0 && <p className="muted small">None yet.</p>}
      {draft.map((c, i) => (
        <ConnectorCard
          key={i}
          c={c}
          set={(patch) => setConn(i, patch)}
          onRemove={() => setDraft(draft.filter((_, j) => j !== i))}
          onTest={() => test(i)}
          test={tests[c.id]}
          hasKey={view.has_key?.[c.id]}
          idLocked={view.connectors.some((x) => x.id === c.id)}
          readOnly={readOnly}
          personal
        />
      ))}
      {error && <p className="ai-error small">{error.message}</p>}
      {readOnly ? (
        <p className="muted small">Turn editing on (top bar) to change them.</p>
      ) : (
        <div className="row">
          <button className="ghost" onClick={() => setDraft([...draft, newConnector(draft)])} disabled={!view.allowed}>
            <Plus size={15} /> Add a connector
          </button>
          <button className="primary" onClick={save} disabled={busy || !changed}>
            <Save size={14} /> Save
          </button>
          {changed && <span className="muted small">Not saved</span>}
        </div>
      )}
    </div>
  )
}
