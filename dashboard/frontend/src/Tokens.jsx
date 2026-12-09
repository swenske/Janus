import { Copy, KeyRound, Plus, Trash2, X } from 'lucide-react'
import { useCallback, useEffect, useRef, useState } from 'react'
import { call, postJSON } from './call.js'
import { atLeast, DOMAINS, labelString, parseLabels, ROLES, useCan, useMe, useReadOnly } from './me.jsx'
import { Badge, Card, ErrorBox, useAction, useConfirm, useToast } from './shared/ui.jsx'
import { roleTone } from './Users.jsx'
import { fmtDateTime } from './shared/units.js'

// API tokens: what a program - the Terraform provider, a script - calls
// the Controller's API with (Authorization: Bearer). Shown once, when
// created; each account manages its own from its session, with a role no
// higher than its own - an admin sees everyone's.

const VALIDITY = [
  { days: 90, label: '90 days' },
  { days: 365, label: '1 year' },
  { days: 30, label: '30 days' },
  { days: 0, label: 'until revoked' },
]

function when(t) {
  return t ? fmtDateTime(t) : '–'
}

function NewToken({ token, onClose }) {
  const ref = useRef(null)
  const toast = useToast()
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(token.token)
      toast('Token copied')
    } catch {
      ref.current?.select()
      toast('Select the token and press Ctrl+C', 'warn')
    }
  }
  return (
    <div className="notice warn stack" style={{ gap: '0.5rem' }}>
      <div className="spread">
        <strong>Token “{token.name}” - copy it now, it won’t be shown again</strong>
        <button className="ghost icon" onClick={onClose} aria-label="Close">
          <X size={16} />
        </button>
      </div>
      <div className="row">
        <input ref={ref} readOnly value={token.token} className="mono grow" onFocus={(e) => e.target.select()} />
        <button className="small" onClick={copy}>
          <Copy size={13} /> Copy
        </button>
      </div>
      <div className="small muted">
        Send it as <code>Authorization: Bearer …</code> - for the Terraform provider, in <code>JANUS_TOKEN</code> (docs/terraform.md).
      </div>
    </div>
  )
}

export default function TokensPage() {
  const me = useMe()
  const can = useCan()
  const [role, setRole] = useState(me.max_role || me.role)
  const [labels, setLabels] = useState('')
  const [domains, setDomains] = useState([])
  const [mcp, setMcp] = useState(false)
  const [tokens, setTokens] = useState(null)
  const [error, setError] = useState(null)
  const [name, setName] = useState('')
  const [days, setDays] = useState(90)
  const [created, setCreated] = useState(null)
  const [busy, run] = useAction()
  const confirm = useConfirm()
  // Read-only (#527): the tokens as they are, none created or revoked.
  const readOnly = useReadOnly()

  const load = useCallback(() => {
    call('/api/tokens').then(
      (t) => {
        setTokens(t || [])
        setError(null)
      },
      (err) => setError(err),
    )
  }, [])
  useEffect(load, [load])

  const create = async (e) => {
    e.preventDefault()
    const t = await run(() => postJSON('/api/tokens', { name: name.trim(), expires_in_days: Number(days), role, scope: { selector: parseLabels(labels), domains }, mcp }))
    if (t) {
      setCreated(t)
      setName('')
      setLabels('')
      setDomains([])
      setMcp(false)
      load()
    }
  }
  const revoke = async (t) => {
    const ok = await confirm({
      title: `Revoke “${t.name}”?`,
      body: <p>Whatever uses this token is refused from now on.</p>,
      action: 'Revoke',
      danger: true,
    })
    if (!ok) return
    await run(() => call(`/api/tokens/${t.id}`, { method: 'DELETE' }), `Revoked ${t.name}`)
    load()
  }

  return (
    <div className="stack">
      <div className="spread">
        <h1>API tokens</h1>
      </div>
      <p className="muted" style={{ margin: 0 }}>
        A token lets a program use this Controller&apos;s API - the Terraform provider creating and changing nodes, a script - as you, with your role or a lower one, except
        managing accounts and tokens. It follows your account: lowered with it, stopped with it. Only its fingerprint is kept: it&apos;s shown once.
      </p>
      {can('admin') && (
        <p className="muted small" style={{ margin: 0 }}>
          Letting new nodes register by themselves isn&apos;t an API token&apos;s job: that&apos;s an{' '}
          <a href="#/enrollment-tokens">enrollment token</a>, on the Nodes tab - a node presents it once, it opens nothing of the API.
        </p>
      )}
      {created && <NewToken token={created} onClose={() => setCreated(null)} />}
      {!readOnly && (
      <Card title="New token" icon={Plus}>
        <form className="row" onSubmit={create} style={{ flexWrap: 'wrap' }}>
          <label className="field grow">
            <span>Name (what uses it)</span>
            <input value={name} onChange={(e) => setName(e.target.value)} required maxLength={100} placeholder="terraform-prod" />
          </label>
          <label className="field">
            <span>Role</span>
            <select value={role} onChange={(e) => setRole(e.target.value)}>
              {ROLES.filter((r) => atLeast(me.max_role || me.role, r.id)).map((r) => (
                <option key={r.id} value={r.id}>
                  {r.label}
                </option>
              ))}
            </select>
          </label>
          <label className="field">
            <span>Valid</span>
            <select value={days} onChange={(e) => setDays(e.target.value)}>
              {VALIDITY.map((v) => (
                <option key={v.days} value={v.days}>
                  {v.label}
                </option>
              ))}
            </select>
          </label>
          <button className="primary" type="submit" disabled={busy} style={{ alignSelf: 'flex-end' }}>
            <KeyRound size={15} /> Create token
          </button>
          <div className="stack" style={{ flexBasis: '100%', gap: '0.4rem' }}>
            <label className="field">
              <span>Only the nodes labelled (empty: all you reach)</span>
              <input className="mono" value={labels} onChange={(e) => setLabels(e.target.value)} placeholder="team=web, env=prod" />
            </label>
            <div className="row" style={{ flexWrap: 'wrap', gap: '0.8rem' }}>
              <span className="muted small">Only:</span>
              {DOMAINS.map((d) => (
                <label key={d.id} className="check small" title={d.about}>
                  <input type="checkbox" checked={domains.includes(d.id)} onChange={(e) => setDomains(e.target.checked ? [...domains, d.id] : domains.filter((x) => x !== d.id))} />{' '}
                  {d.label}
                </label>
              ))}
            </div>
            <span className="muted small">
              A token narrowed to some nodes or domains reaches those nodes only - none of the Controller&apos;s own pages: for a Terraform user who may only change HAProxy on
              team=web, labels team=web and HAProxy alone.
            </span>
            <label className="check small">
              <input type="checkbox" checked={mcp} onChange={(e) => setMcp(e.target.checked)} /> For MCP clients (Claude Desktop, Claude Code…): it then works on the AI
              assistant&apos;s MCP endpoint only - nowhere else in the API - and no other token works there.
            </label>
          </div>
        </form>
      </Card>
      )}
      <ErrorBox error={error} />
      {tokens && tokens.length === 0 && <div className="card empty">No token yet.</div>}
      {tokens && tokens.length > 0 && (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Name</th>
                {me.role === 'admin' && <th>Account</th>}
                <th>Role</th>
                <th>Scope</th>
                <th>Created</th>
                <th>Expires</th>
                <th>Last used</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {tokens.map((t) => (
                <tr key={t.id}>
                  <td>
                    <strong>{t.name}</strong> <span className="muted mono small">janus_{t.id}_…</span> {t.mcp && <Badge tone="accent">MCP</Badge>}{' '}
                    {t.expired && <Badge tone="danger">expired</Badge>}
                  </td>
                  {me.role === 'admin' && <td>{t.owner}</td>}
                  <td>
                    <Badge tone={roleTone(t.role)}>{t.role}</Badge>
                  </td>
                  <td className="small">
                    {Object.keys(t.scope?.selector || {}).length || t.scope?.domains?.length ? (
                      <>
                        {Object.keys(t.scope.selector).length ? <span className="mono">{labelString(t.scope.selector)}</span> : 'all its nodes'}
                        {t.scope.domains.length ? ` - ${t.scope.domains.join(', ')}` : ''}
                      </>
                    ) : (
                      <span className="muted">–</span>
                    )}
                  </td>
                  <td>{when(t.created_at)}</td>
                  <td>{t.expires_at ? when(t.expires_at) : 'never'}</td>
                  <td>{when(t.last_used_at)}</td>
                  <td style={{ textAlign: 'right' }}>
                    {!readOnly && (
                      <button className="ghost small danger" onClick={() => revoke(t)} disabled={busy}>
                        <Trash2 size={14} /> Revoke
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}
