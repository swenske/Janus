import { Globe, RefreshCw } from 'lucide-react'
import { useEffect, useState } from 'react'
import { call, postJSON } from './call.js'
import { fmtDateTime } from './shared/units.js'
import { Badge, Card, ErrorBox, useAction } from './shared/ui.jsx'
import { useReadOnly } from './me.jsx'

// Geolocation is the Settings card of /api/geo (admins): whether the
// nodes' Security pages say which country and operator an address belongs
// to, and the two databases the Controller reads for it.
export default function Geolocation() {
  const readOnly = useReadOnly()
  const [view, setView] = useState(null)
  const [error, setError] = useState(null)
  const [draft, setDraft] = useState(null)
  const [busy, run] = useAction()
  useEffect(() => {
    call('/api/geo').then(setView, setError)
  }, [])
  // The first download runs by itself: asked again until it's over.
  const waiting = view?.enabled && (view.busy || [view.country, view.asn].some((d) => !d.name && !d.error))
  useEffect(() => {
    if (!waiting) return undefined
    const t = setInterval(() => call('/api/geo', { background: true }).then(setView, () => {}), 2000)
    return () => clearInterval(t)
  }, [waiting])

  const act = (fn, done) =>
    run(async () => {
      setView(await fn())
      setDraft(null)
    }, done)
  const put = (changes, done) => act(() => postJSON('/api/geo', { enabled: view.enabled, country_url: view.country_url, asn_url: view.asn_url, ...changes }, 'PUT'), done)

  return (
    <Card title="Country and operator of addresses" icon={Globe} actions={view?.enabled ? <Badge tone="ok">on</Badge> : <Badge>off</Badge>}>
      <p className="muted small" style={{ marginTop: 0 }}>
        The nodes&apos; Security pages can say which country and which network operator an address belongs to. The Controller downloads two databases, once a month, and looks
        addresses up itself: none is sent anywhere. It only shows: refusing a country is a node&apos;s Security policy.{' '}
        <a href="https://janus.sw-servers.net/docs/guide/security-extension/">Security guide</a>.
      </p>
      {error && <ErrorBox error={error} />}
      {view && (
        <div className="stack">
          {!readOnly && (
            <label className="check">
              <input
                type="checkbox"
                checked={view.enabled}
                disabled={busy}
                onChange={(e) => put({ enabled: e.target.checked }, e.target.checked ? 'On: the databases are being downloaded' : 'Off: the databases are deleted')}
              />
              <span>Show the country and the operator of addresses</span>
            </label>
          )}
          {view.enabled && (
            <dl className="kv">
              <dt>Countries</dt>
              <dd>
                <Base base={view.country} waiting={waiting} />
              </dd>
              <dt>Operators</dt>
              <dd>
                <Base base={view.asn} waiting={waiting} />
              </dd>
            </dl>
          )}
          {view.enabled && !readOnly && (
            <div>
              <button className="small" disabled={busy || view.busy} onClick={() => act(() => postJSON('/api/geo/refresh'))}>
                <RefreshCw size={13} /> Fetch now
              </button>
            </div>
          )}
          <details className="small">
            <summary>Where the databases come from</summary>
            <p className="muted">
              <a href="https://db-ip.com">DB-IP</a>&apos;s Lite databases (CC BY 4.0), unless you name others in the MaxMind DB format - a mirror of yours, for a Controller without
              Internet. <span className="mono">{'{month}'}</span> stands for the month, as in 2027-01.
            </p>
            {[
              ['country_url', 'Countries', view.default_country_url],
              ['asn_url', 'Operators', view.default_asn_url],
            ].map(([key, label, fallback]) => (
              <label className="field" key={key}>
                <span>{label}</span>
                <input
                  className="mono"
                  disabled={readOnly}
                  placeholder={fallback}
                  value={draft?.[key] ?? view[key] ?? ''}
                  onChange={(e) => setDraft({ ...draft, [key]: e.target.value })}
                />
              </label>
            ))}
            {!readOnly && draft && (
              <div className="row" style={{ marginTop: '0.6rem' }}>
                <button className="small primary" disabled={busy} onClick={() => put(draft, 'Saved')}>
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

// Base is one database: when it was made and fetched, and the last
// failure - what was there before it stays in use.
function Base({ base, waiting }) {
  return (
    <>
      {base.name ? (
        <>
          <span className="mono">{base.name}</span>, made {fmtDateTime(base.built)}, fetched {fmtDateTime(base.fetched)}
        </>
      ) : (
        <span className="muted">{waiting && !base.error ? 'downloading…' : 'none yet'}</span>
      )}
      {base.error && <div className="notice warn small">The last download failed: {base.error}</div>}
    </>
  )
}
