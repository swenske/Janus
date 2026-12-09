import { CheckCircle2, ExternalLink, Plus, RefreshCw, Sparkles, Trash2, XCircle } from 'lucide-react'
import { useCallback, useEffect, useState } from 'react'
import { call, postJSON } from '../call.js'
import { useReadOnly } from '../me.jsx'
import { UnsavedBar } from '../shared/LogTargets.jsx'
import { Badge, Card, ErrorBox, Loading, useAction, useConfirm } from '../shared/ui.jsx'
import { dirty as isDirty, draftOf, hostOf, KINDS, leaves, newConnector, saved, settingsOf } from './admin.js'
import { SETTINGS_CHANGED } from './state.js'
import './assistant.css'

// The AI assistant (admin): the model providers the Controller may send
// questions and node data to, and who may ask
// (dashboard/backend/ai.go, docs/guide/ai-assistant.md). Off by default;
// turning it on says what leaves and where.

const DOCS = 'https://janus.sw-servers.net/docs/guide/ai-assistant.md'

function Field({ label, children, grow, hint }) {
  return (
    <label className={`field ${grow ? 'grow' : ''}`}>
      <span>{label}</span>
      {children}
      {hint && <small className="muted">{hint}</small>}
    </label>
  )
}

export default function AssistantAdmin() {
  const readOnly = useReadOnly()
  const [view, setView] = useState(null)
  const [draft, setDraft] = useState(null)
  const [error, setError] = useState(null)
  const [tests, setTests] = useState({})
  const [busy, run] = useAction()
  const confirm = useConfirm()
  const load = useCallback(
    () =>
      call('/api/ai/settings').then((v) => {
        setView(v)
        setDraft(draftOf(v))
        setError(null)
      }, setError),
    [],
  )
  useEffect(() => {
    load()
  }, [load])
  if (error && !view) return <ErrorBox error={error} />
  if (!view || !draft) return <Loading />

  const setPolicy = (change) => setDraft({ ...draft, policy: { ...draft.policy, ...change } })
  const setConn = (i, change) => setDraft({ ...draft, connectors: draft.connectors.map((c, j) => (j === i ? { ...c, ...change } : c)) })
  const dirty = isDirty(draft, view)
  const save = async () => {
    if (draft.policy.enabled && !view.policy.enabled) {
      const l = leaves(draft)
      const ok = await confirm({
        title: 'Turn the AI assistant on?',
        body: (
          <div className="stack">
            <p>
              Accounts with the <strong>{l.role}</strong> role or more can then ask it about the nodes they see. Their questions, and
              what it reads to answer - configurations, statistics, logs, events -, go to <strong>{l.host}</strong>.
            </p>
            <p>
              Keys, passwords, tokens and credential headers are removed first.{' '}
              {l.pseudonymize ? 'Addresses and names are replaced with aliases.' : 'Addresses and names are sent as they are.'} Each read of a
              node is in the audit; the conversations stay on the Controller, out of the backups.
            </p>
            {l.proposals && (
              <p>It may propose changes: each is applied only once its user approves it, with their rights.</p>
            )}
            {l.github && <p>It may read the Janus project on GitHub - releases, issues, pull requests: its search words go there.</p>}
            <p>Check the provider's own terms: how long it keeps what it gets, whether it trains on it.</p>
          </div>
        ),
        action: 'Turn on',
      })
      if (!ok) return
    }
    if (draft.mcp && !view.mcp) {
      const l = leaves(draft)
      const ok = await confirm({
        title: 'Serve the tools to MCP clients?',
        body: (
          <div className="stack">
            <p>
              Accounts with the <strong>{l.role}</strong> role or more can then make an API token for MCP clients. What the tools read
              with it - configurations, statistics, logs, events of the nodes they see - goes to that client, and from it to whichever AI
              provider it uses: out of this Controller&apos;s hands.
            </p>
            <p>
              Keys, passwords, tokens and credential headers are removed first.{' '}
              {l.pseudonymize ? 'Addresses and names are replaced with aliases.' : 'Addresses and names are sent as they are.'} Each read of a
              node is in the audit, with the token.
            </p>
            {l.proposals && <p>Their proposals wait on this page for the account&apos;s approval.</p>}
          </div>
        ),
        action: 'Turn on',
      })
      if (!ok) return
    }
    await run(async () => {
      const v = await postJSON('/api/ai/settings', settingsOf(draft), 'PUT')
      setView(v)
      setDraft(draftOf(v))
      window.dispatchEvent(new Event(SETTINGS_CHANGED))
    }, 'Saved')
  }
  const test = async (i) => {
    const c = settingsOf(draft).connectors[i]
    setTests({ ...tests, [c.id]: { running: true } })
    try {
      const r = await postJSON('/api/ai/connectors/test', c)
      setTests((t) => ({ ...t, [c.id]: { ok: true, models: r.models || [] } }))
    } catch (e) {
      setTests((t) => ({ ...t, [c.id]: { ok: false, detail: e.message } }))
    }
  }
  const remove = (i) => setDraft({ ...draft, connectors: draft.connectors.filter((_, j) => j !== i) })
  const add = () => {
    const c = newConnector(draft.connectors)
    setDraft({ ...draft, connectors: [...draft.connectors, c], policy: { ...draft.policy, default_connector: draft.policy.default_connector || c.id } })
  }
  const p = draft.policy

  return (
    <div className="stack">
      <div className="spread">
        <h1>
          <Sparkles size={20} /> AI assistant
        </h1>
        <a href={DOCS} target="_blank" rel="noopener noreferrer" className="row small">
          The guide <ExternalLink size={13} />
        </a>
      </div>
      {view.locked && (
        <ErrorBox error={new Error('JANUS_CONTROLLER_AI=off: the assistant stays off on this Controller, whatever is saved here.')} />
      )}
      <Card
        title="Who may ask"
        actions={view.policy.enabled ? <Badge tone="ok">on</Badge> : <Badge>off</Badge>}
      >
        <fieldset className="plain stack" disabled={readOnly}>
          <label className="check">
            <input type="checkbox" checked={!!p.enabled} disabled={view.locked} onChange={(e) => setPolicy({ enabled: e.target.checked })} />
            The assistant is on
          </label>
          <div className="row ai-fields">
            <Field label="Least role">
              <select value={p.min_role} onChange={(e) => setPolicy({ min_role: e.target.value })}>
                <option value="reader">reader</option>
                <option value="operator">operator</option>
                <option value="admin">admin</option>
              </select>
            </Field>
            <Field label="A new conversation uses">
              <select value={p.default_connector} onChange={(e) => setPolicy({ default_connector: e.target.value })}>
                {draft.connectors.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.name}
                  </option>
                ))}
              </select>
            </Field>
            <Field label="Conversations kept (days)">
              <input type="number" min={1} max={3650} value={p.retention_days} onChange={(e) => setPolicy({ retention_days: e.target.value })} />
            </Field>
            <Field label="Tokens a day, per account" hint="0: no limit">
              <input type="number" min={0} value={p.daily_tokens} onChange={(e) => setPolicy({ daily_tokens: e.target.value })} />
            </Field>
            <Field label="Tool calls a question">
              <input type="number" min={1} max={100} value={p.max_tool_calls} onChange={(e) => setPolicy({ max_tool_calls: e.target.value })} />
            </Field>
          </div>
          <label className="check">
            <input type="checkbox" checked={!!p.pseudonymize} onChange={(e) => setPolicy({ pseudonymize: e.target.checked })} />
            Replace addresses and names with aliases before anything leaves (the user sees the real ones; secrets are always removed)
          </label>
          <label className="check">
            <input type="checkbox" checked={!!draft.mcp} onChange={(e) => setDraft({ ...draft, mcp: e.target.checked })} />
            Serve its tools to MCP clients - Claude Desktop through janusctl mcp, Claude Code over HTTP - with an API token made for them (what
            they read then goes to the client&apos;s own provider; the same secrets removed, the same aliases)
          </label>
          <label className="check">
            <input type="checkbox" checked={!!p.proposals} onChange={(e) => setPolicy({ proposals: e.target.checked })} />
            Let it propose changes - haproxy.cfg, a server's state, kernel parameters on trial (admins) - and connectivity tests from a node,
            each applied or run only if the user who asked approves it, as them (operators and admins)
          </label>
          <label className="check">
            <input type="checkbox" checked={!p.github_off} onChange={(e) => setPolicy({ github_off: !e.target.checked })} />
            Let it read the Janus project on GitHub - releases and their notes, issues, pull requests (what goes to GitHub: its search
            words)
          </label>
        </fieldset>
      </Card>

      {draft.connectors.map((c, i) => {
        const kind = KINDS.find((k) => k.id === c.kind) || KINDS[0]
        const t = tests[c.id]
        return (
          <Card
            key={i}
            title={c.name || c.id}
            actions={
              <div className="row">
                <span className="muted small">{hostOf(c)}</span>
                {!readOnly && (
                  <button className="ghost" onClick={() => remove(i)} title="Remove this connector" aria-label={`Remove ${c.name}`}>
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
                    <input value={c.name} onChange={(e) => setConn(i, { name: e.target.value })} />
                  </Field>
                  <Field label="ID">
                    <input value={c.id} disabled={saved(view, c.id)} onChange={(e) => setConn(i, { id: e.target.value })} />
                  </Field>
                  <Field label="Provider" grow>
                    <select value={c.kind} onChange={(e) => setConn(i, { kind: e.target.value, model: KINDS.find((k) => k.id === e.target.value)?.model || c.model })}>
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
                    <input value={c.base_url} placeholder={hostOf({ kind: c.kind })} onChange={(e) => setConn(i, { base_url: e.target.value })} />
                  </Field>
                  <Field label="API key" grow hint={view.has_key?.[c.id] ? 'Saved - type to replace it' : kind.key}>
                    <input type="password" autoComplete="off" value={c.api_key} placeholder={view.has_key?.[c.id] ? '••••••••' : ''} onChange={(e) => setConn(i, { api_key: e.target.value })} />
                  </Field>
                </div>
                <div className="row ai-fields">
                  <Field label="Model" grow>
                    <input value={c.model} onChange={(e) => setConn(i, { model: e.target.value })} />
                  </Field>
                  <Field label="Other models users may pick" grow hint="Comma-separated">
                    <input value={Array.isArray(c.models) ? c.models.join(', ') : c.models} onChange={(e) => setConn(i, { models: e.target.value })} />
                  </Field>
                  {c.kind === 'anthropic' && (
                    <Field label="Effort">
                      <select value={c.effort || ''} onChange={(e) => setConn(i, { effort: e.target.value })}>
                        <option value="">medium (default)</option>
                        {['low', 'high', 'xhigh', 'max'].map((x) => (
                          <option key={x}>{x}</option>
                        ))}
                      </select>
                    </Field>
                  )}
                </div>
                <div className="row ai-fields">
                  <Field label="What the provider keeps" grow hint="Shown to users before they start: its retention, whether it trains on what it gets">
                    <input value={c.retention} maxLength={200} onChange={(e) => setConn(i, { retention: e.target.value })} />
                  </Field>
                  <Field label="Proxy" hint="http(s)://host:port, or empty">
                    <input value={c.proxy} onChange={(e) => setConn(i, { proxy: e.target.value })} />
                  </Field>
                </div>
                <details>
                  <summary className="small">TLS and local models</summary>
                  <div className="stack" style={{ marginTop: '0.5rem' }}>
                    <Field label="Trust the server's certificate by fingerprint (SHA-256)" hint="Empty: the system's store">
                      <input value={c.tls.fingerprint || ''} onChange={(e) => setConn(i, { tls: { ...c.tls, fingerprint: e.target.value } })} />
                    </Field>
                    <Field label="…or by a CA (PEM)">
                      <textarea rows={3} value={c.tls.ca_pem || ''} onChange={(e) => setConn(i, { tls: { ...c.tls, ca_pem: e.target.value } })} />
                    </Field>
                    <label className="check small">
                      <input type="checkbox" checked={!!c.allow_http} onChange={(e) => setConn(i, { allow_http: e.target.checked })} />
                      A model on this network over plain http (a loopback, private or ULA address only - nothing is encrypted on the way)
                    </label>
                    <label className="check small">
                      <input type="checkbox" checked={!!c.compact} onChange={(e) => setConn(i, { compact: e.target.checked })} />
                      A short prompt, without the documentation's table of contents (a small local model)
                    </label>
                    {c.kind === 'anthropic' && (
                      <label className="check small">
                        <input type="checkbox" checked={!!c.no_fallbacks} onChange={(e) => setConn(i, { no_fallbacks: e.target.checked })} />
                        No server-side fallback to another Claude model when this one declines
                      </label>
                    )}
                  </div>
                </details>
              </fieldset>
              <div className="row">
                <button className="ghost" onClick={() => test(i)} disabled={t?.running}>
                  <RefreshCw size={14} /> Test
                </button>
                {t && !t.running && (t.ok ? (
                  <span className="row small">
                    <CheckCircle2 size={14} className="ok" /> {t.models.length} model(s):
                    {t.models.slice(0, 12).map((m) => (
                      <button key={m} className="ghost small" disabled={readOnly} onClick={() => setConn(i, { model: m })} title="Use this model">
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
      })}
      {readOnly ? (
        <p className="muted small">Turn editing on (top bar) to change these settings.</p>
      ) : (
        <div className="row">
          <button className="ghost" onClick={add}>
            <Plus size={15} /> Add a connector
          </button>
        </div>
      )}
      {!readOnly && dirty && <UnsavedBar busy={busy} onSave={save} onDiscard={() => setDraft(draftOf(view))} />}
    </div>
  )
}
