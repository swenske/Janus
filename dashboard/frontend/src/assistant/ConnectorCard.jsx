import { CheckCircle2, RefreshCw, Trash2, XCircle } from 'lucide-react'
import { Card } from '../shared/ui.jsx'
import { hostOf, KINDS } from './admin.js'

// ConnectorCard edits one connector: an admin's shared one (AI page), or
// a user's own (personal: no proxy, no note for others - it connects
// directly, its retention is the user's business).

export function Field({ label, children, grow, hint }) {
  return (
    <label className={`field ${grow ? 'grow' : ''}`}>
      <span>{label}</span>
      {children}
      {hint && <small className="muted">{hint}</small>}
    </label>
  )
}

export default function ConnectorCard({ c, set, onRemove, onTest, test: t, hasKey, idLocked, readOnly, personal }) {
  const kind = KINDS.find((k) => k.id === c.kind) || KINDS[0]
  return (
    <Card
      title={c.name || c.id}
      actions={
        <div className="row">
          <span className="muted small">{hostOf(c)}</span>
          {!readOnly && (
            <button className="ghost" onClick={onRemove} title="Remove this connector" aria-label={`Remove ${c.name}`}>
              <Trash2 size={14} />
            </button>
          )}
        </div>
      }
    >
      <div className="stack">
        <fieldset className="plain stack" disabled={readOnly}>
          <div className="row ai-fields">
            <Field label="Name">
              <input value={c.name} onChange={(e) => set({ name: e.target.value })} />
            </Field>
            <Field label="ID">
              <input value={c.id} disabled={idLocked} onChange={(e) => set({ id: e.target.value })} />
            </Field>
            <Field label="Provider" grow>
              <select value={c.kind} onChange={(e) => set({ kind: e.target.value, model: KINDS.find((k) => k.id === e.target.value)?.model || c.model })}>
                {KINDS.map((k) => (
                  <option key={k.id} value={k.id}>
                    {k.label}
                  </option>
                ))}
                {c.kind === 'fake' && <option value="fake">Test connector (no model)</option>}
              </select>
            </Field>
          </div>
          <div className="row ai-fields">
            <Field label="API URL" grow hint="Empty: the provider's public API. A local server: http://192.168.1.5:11434/v1 (Ollama)">
              <input value={c.base_url} placeholder={hostOf({ kind: c.kind })} onChange={(e) => set({ base_url: e.target.value })} />
            </Field>
            <Field label="API key" grow hint={hasKey ? 'Saved - type to replace it' : kind.key}>
              <input type="password" autoComplete="off" value={c.api_key} placeholder={hasKey ? '••••••••' : ''} onChange={(e) => set({ api_key: e.target.value })} />
            </Field>
          </div>
          <div className="row ai-fields">
            <Field label="Model" grow>
              <input value={c.model} onChange={(e) => set({ model: e.target.value })} />
            </Field>
            <Field label={personal ? 'Other models to pick' : 'Other models users may pick'} grow hint="Comma-separated">
              <input value={Array.isArray(c.models) ? c.models.join(', ') : c.models} onChange={(e) => set({ models: e.target.value })} />
            </Field>
            {c.kind === 'anthropic' && (
              <Field label="Effort">
                <select value={c.effort || ''} onChange={(e) => set({ effort: e.target.value })}>
                  <option value="">medium (default)</option>
                  {['low', 'high', 'xhigh', 'max'].map((x) => (
                    <option key={x}>{x}</option>
                  ))}
                </select>
              </Field>
            )}
            {c.kind === 'openai' && (
              <Field label="Reasoning effort" hint="For a model that reasons (gpt-oss, o-series...): sent as reasoning_effort; one that doesn't may refuse it">
                <select value={c.effort || ''} onChange={(e) => set({ effort: e.target.value })}>
                  <option value="">the server's (default)</option>
                  {['low', 'medium', 'high'].map((x) => (
                    <option key={x}>{x}</option>
                  ))}
                </select>
              </Field>
            )}
          </div>
          {!personal && (
            <div className="row ai-fields">
              <Field label="What the provider keeps" grow hint="Shown to users before they start: its retention, whether it trains on what it gets">
                <input value={c.retention} maxLength={200} onChange={(e) => set({ retention: e.target.value })} />
              </Field>
              <Field label="Proxy" hint="http(s)://host:port, or empty">
                <input value={c.proxy} onChange={(e) => set({ proxy: e.target.value })} />
              </Field>
            </div>
          )}
          <details>
            <summary className="small">TLS and local models</summary>
            <div className="stack" style={{ marginTop: '0.5rem' }}>
              <Field label="Trust the server's certificate by fingerprint (SHA-256)" hint="Empty: the system's store">
                <input value={c.tls.fingerprint || ''} onChange={(e) => set({ tls: { ...c.tls, fingerprint: e.target.value } })} />
              </Field>
              <Field label="…or by a CA (PEM)">
                <textarea rows={3} value={c.tls.ca_pem || ''} onChange={(e) => set({ tls: { ...c.tls, ca_pem: e.target.value } })} />
              </Field>
              <label className="check small">
                <input type="checkbox" checked={!!c.allow_http} onChange={(e) => set({ allow_http: e.target.checked })} />
                A model on this network over plain http (a loopback, private or ULA address only - nothing is encrypted on the way)
              </label>
              <label className="check small">
                <input type="checkbox" checked={!!c.compact} onChange={(e) => set({ compact: e.target.checked })} />
                A short prompt, without the documentation's table of contents (a small local model)
              </label>
              {c.kind === 'anthropic' && (
                <label className="check small">
                  <input type="checkbox" checked={!!c.no_fallbacks} onChange={(e) => set({ no_fallbacks: e.target.checked })} />
                  No server-side fallback to another Claude model when this one declines
                </label>
              )}
            </div>
          </details>
        </fieldset>
        <div className="row">
          <button className="ghost" onClick={onTest} disabled={t?.running}>
            <RefreshCw size={14} /> Test
          </button>
          {t && !t.running && (t.ok ? (
            <span className="row small">
              <CheckCircle2 size={14} className="ok" /> {t.models.length} model(s):
              {t.models.slice(0, 12).map((m) => (
                <button key={m} className="ghost small" disabled={readOnly} onClick={() => set({ model: m })} title="Use this model">
                  <code>{m}</code>
                </button>
              ))}
            </span>
          ) : (
            <span className="row small">
              <XCircle size={14} className="danger" /> {t.detail}
            </span>
          ))}
        </div>
      </div>
    </Card>
  )
}
