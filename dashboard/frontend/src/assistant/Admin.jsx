import { ExternalLink, Plus, Sparkles } from 'lucide-react'
import { useCallback, useEffect, useState } from 'react'
import { call, postJSON } from '../call.js'
import { useReadOnly } from '../me.jsx'
import { UnsavedBar } from '../shared/LogTargets.jsx'
import { Badge, Card, ErrorBox, Loading, useAction, useConfirm } from '../shared/ui.jsx'
import { dirty as isDirty, draftOf, leaves, newConnector, saved, settingsOf } from './admin.js'
import ConnectorCard, { Field } from './ConnectorCard.jsx'
import { SETTINGS_CHANGED } from './state.js'
import './assistant.css'

// The AI assistant (admin): the model providers the Controller may send
// questions and node data to, and who may ask
// (dashboard/backend/ai.go, docs/guide/ai-assistant.md). Off by default;
// turning it on says what leaves and where.

const DOCS = 'https://janus.sw-servers.net/docs/guide/ai-assistant.md'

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
              what it reads to answer - configurations, statistics, logs, events -, go to{' '}
              {l.host ? <strong>{l.host}</strong> : 'the connector each user adds'}
              {l.host && l.personal ? ', or to the connector a user added' : ''}.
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
              <select value={p.default_connector || ''} onChange={(e) => setPolicy({ default_connector: e.target.value })}>
                {(p.personal_connectors || draft.connectors.length === 0) && <option value="">{p.personal_connectors ? "each user's own" : '-'}</option>}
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
          <label className="check">
            <input type="checkbox" checked={!!p.personal_connectors} onChange={(e) => setPolicy({ personal_connectors: e.target.checked })} />
            Let users add their own connectors - their own API key, their own local model - beside the ones below (in the assistant&apos;s
            panel; what they send goes where they chose, and spends none of the daily tokens)
          </label>
          {p.personal_connectors && (
            <Field
              label="Private addresses their connectors may reach"
              hint="One a line: 10.1.2.3:1235, 192.168.1.5 (any port), 10.1.2.0/24. Every public address may; link-local and cloud metadata never."
            >
              <textarea rows={3} value={p.private_hosts} onChange={(e) => setPolicy({ private_hosts: e.target.value })} />
            </Field>
          )}
        </fieldset>
      </Card>

      {draft.connectors.map((c, i) => (
        <ConnectorCard
          key={i}
          c={c}
          set={(patch) => setConn(i, patch)}
          onRemove={() => remove(i)}
          onTest={() => test(i)}
          test={tests[c.id]}
          hasKey={view.has_key?.[c.id]}
          idLocked={saved(view, c.id)}
          readOnly={readOnly}
        />
      ))}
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
