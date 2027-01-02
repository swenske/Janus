import { List } from 'lucide-react'
import { useEffect, useState } from 'react'
import { call, postJSON } from './call.js'
import { useReadOnly } from './me.jsx'
import { Badge, Card, ErrorBox, useAction } from './shared/ui.jsx'
import { fmtDateTime } from './shared/units.js'

const DOCS = 'https://janus.sw-servers.net/docs/guide/security-extension.md#a-node-without-internet'

// SecurityLists is the Settings card of /api/security-lists (admins): the
// Controller fetches the address lists of the nodes that don't reach the
// Internet, and gives them - the nodes whose policy says "pushed".
export default function SecurityLists() {
  const readOnly = useReadOnly()
  const [view, setView] = useState(null)
  const [error, setError] = useState(null)
  const [draft, setDraft] = useState(null) // the private addresses as typed
  const [busy, run] = useAction()
  const on = !!view?.enabled
  useEffect(() => {
    call('/api/security-lists').then(setView, setError)
  }, [])
  useEffect(() => {
    if (!on) return undefined
    const t = setInterval(() => call('/api/security-lists', { background: true }).then(setView, () => {}), 10000)
    return () => clearInterval(t)
  }, [on])
  const addresses = view?.private_addresses || []
  const put = (changes, done) =>
    run(async () => {
      setView(await postJSON('/api/security-lists', { enabled: on, private_addresses: addresses, ...changes }, 'PUT'))
      setDraft(null)
    }, done)

  return (
    <Card title="Lists for the nodes without Internet" icon={List} actions={on ? <Badge tone="ok">on</Badge> : <Badge>off</Badge>}>
      <p className="muted small" style={{ marginTop: 0 }}>
        A node&apos;s security policy can have its address lists given to it rather than fetched: <span className="mono">{'"fetch": {"via": "pushed"}'}</span>. The Controller then downloads each
        list once for all the nodes that wait for it. <a href={DOCS}>Security guide</a>.
      </p>
      {error && <ErrorBox error={error} />}
      {view && (
        <div className="stack">
          {!readOnly && (
            <label className="check">
              <input
                type="checkbox"
                checked={on}
                disabled={busy}
                onChange={(e) => put({ enabled: e.target.checked }, e.target.checked ? 'On: the nodes that wait for a list get it within a minute' : 'Off: the nodes keep the lists they have')}
              />
              <span>Give the nodes the lists they wait for</span>
            </label>
          )}
          {on && view.sources.length === 0 && <div className="muted small">No node has waited for a list since the Controller started.</div>}
          {on && view.sources.length > 0 && (
            <div className="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th>List</th>
                    <th>Fetched</th>
                    <th>Given to</th>
                  </tr>
                </thead>
                <tbody>
                  {view.sources.map((s, i) => (
                    <tr key={`${s.source} ${i}`}>
                      <td className="mono small" style={{ overflowWrap: 'anywhere', minWidth: '12rem' }}>
                        {s.source}
                      </td>
                      <td className="small" style={{ minWidth: '9rem' }}>
                        {s.fetched ? `${fmtDateTime(s.fetched)} · ${Math.max(1, Math.round((s.bytes || 0) / 1024)).toLocaleString('en')} KiB` : <span className="muted">never</span>}
                        {s.error && <div style={{ color: 'var(--danger)', overflowWrap: 'anywhere' }}>{s.error}</div>}
                      </td>
                      <td className="small" style={{ minWidth: '11rem' }}>
                        {Object.entries(s.nodes)
                          .sort(([a], [b]) => a.localeCompare(b))
                          .map(([name, g]) => (
                            <div key={name}>
                              <strong>{name}</strong> {g.error ? <span style={{ color: 'var(--danger)', overflowWrap: 'anywhere' }}>{g.error === s.error ? 'not given' : g.error}</span> : <span className="muted">{g.entries.toLocaleString('en')} prefixes, {fmtDateTime(g.at)}</span>}
                            </div>
                          ))}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          <details className="small">
            <summary>Lists on your own network</summary>
            <p className="muted">
              The lists&apos; addresses come from the nodes&apos; policies, so the Controller fetches from public addresses only - and from the private ones named here, one a line:{' '}
              <span className="mono">10.1.2.3</span>, <span className="mono">10.1.2.3:8080</span> or <span className="mono">10.1.2.0/24</span>.
            </p>
            <label className="field">
              <span>Private addresses a list may come from</span>
              <textarea className="mono" rows={3} disabled={readOnly} value={draft ?? addresses.join('\n')} onChange={(e) => setDraft(e.target.value)} />
            </label>
            {!readOnly && draft !== null && (
              <div className="row" style={{ marginTop: '0.6rem' }}>
                <button className="small primary" disabled={busy} onClick={() => put({ private_addresses: draft.split(/[\s,]+/).filter(Boolean) }, 'Saved')}>
                  Save
                </button>
                <button className="small" disabled={busy} onClick={() => setDraft(null)}>
                  Cancel
                </button>
              </div>
            )}
          </details>
        </div>
      )}
    </Card>
  )
}
