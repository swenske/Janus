import { ExternalLink, FileCode2, Globe, MapPin, Pencil, Plus, RefreshCw, Trash2, X } from 'lucide-react'
import { useEffect, useId, useState } from 'react'
import { createPortal } from 'react-dom'
import { getJSON, postJSON, putJSON } from '../../api.js'
import { ClusterLockNotice } from '../../components/ClusterLock.jsx'
import DataTable from '../../components/DataTable.jsx'
import { EMPTY, byCountry, countryState, formOf, httpLines, matching, missing, nameOf, named, reach, ruleOf, rulesOf, tcpLines, withRule, withoutRule } from '../../countries.js'
import { dateTime, num } from '../../format.js'
import { useMay } from '../../may.js'
import { STARTER } from '../../security.js'
import { DiffView } from '../../../shared/Editor.jsx'
import { hunks, lineDiff } from '../../../shared/diff.js'
import { useHold } from '../../../shared/holds.js'
import { Badge, Card, useAction, useToast } from '../../../shared/ui.jsx'
import CopyBlock from './CopyBlock.jsx'

// Apps › Security › Countries: the policy's rules by country (docs/guide/
// security-extension.md "By country") - what each refuses, where, and
// what it matched -, written with a form rather than in the policy's
// JSON; the addresses the node has of each country; the lines a frontend
// takes to ask a rule.

const DOCS = 'https://janus.sw-servers.net/docs/guide/security-extension.md#by-country'

// OFFERED is how many countries the picker shows at once.
const OFFERED = 12

export default function Countries({ status, frontends, onChanged }) {
  const countries = status.countries
  const rules = countries?.rules || []
  const may = useMay()
  const canApply = may('SecurityService/SecurityApplyPolicy')
  const canRefresh = may('SecurityService/SecurityListRefresh')
  const [dialog, setDialog] = useState(null) // { was, form, saved } or { remove, saved }
  const [busy, run] = useAction()

  // The policy is read when a change starts: the form edits what is
  // saved, whatever the Policy tab holds unsaved.
  const open = (make) =>
    run(async () => {
      const r = await getJSON('/api/security/policy')
      const saved = r.is_default ? '' : r.policy
      setDialog({ saved, ...make(saved) })
    })
  const edit = (name) => open((saved) => ({ was: name, form: formOf(rulesOf(saved).find((r) => r.name === name) || { ...EMPTY, name }) }))
  const refresh = (lists) =>
    run(async () => {
      for (const name of lists) await postJSON('/api/security/lists/refresh', { name })
      setTimeout(onChanged, 1500)
    }, 'Fetching now - it shows here once fetched')

  return (
    <div className="stack">
      <ClusterLockNotice domain="security" />
      <Card
        title="Rules by country"
        icon={Globe}
        actions={
          canApply && (
            <button className="small primary" disabled={busy} onClick={() => open(() => ({ was: '', form: EMPTY }))}>
              <Plus size={14} /> Add a rule…
            </button>
          )
        }
      >
        <p className="small muted" style={{ marginTop: 0 }}>
          Countries refused on the whole node - in the kernel, every service at once - or a service kept for some, by HAProxy. An allowed address is never refused, whatever its country. A
          country is where an address is thought to be used: this cuts noise, it authenticates nobody - the{' '}
          <a href={DOCS} target="_blank" rel="noreferrer">
            guide <ExternalLink size={11} />
          </a>
          .
        </p>
        {status.mode !== 'block' && rules.length > 0 && (
          <div className="notice" style={{ marginBottom: '0.8rem' }}>
            The module&apos;s mode is {status.mode}: every rule only observes, one whose action is block included, until the policy&apos;s mode is block.
          </div>
        )}
        {rules.length === 0 ? (
          <div className="empty">No rule by country: nobody is refused for where they come from.</div>
        ) : (
          <DataTable
            label="Rules by country"
            filterable={rules.length > 8}
            rows={rules.map((r) => ({ ...r, __key: r.name }))}
            columns={[
              { key: 'name', label: 'Rule', render: (r) => <span className="mono">{r.name}</span> },
              {
                key: 'reach',
                label: 'Applies to',
                get: reach,
                render: (r) => (
                  <>
                    <div>{r.scope === 'node' ? 'The whole node' : 'A service'}</div>
                    <div className="small muted">{reach(r) || <span style={{ color: 'var(--warn)' }}>no frontend asks it: it judges nobody</span>}</div>
                  </>
                ),
              },
              {
                key: 'countries',
                label: 'Countries',
                get: (r) => named(r.countries, 300),
                render: (r) => (
                  <span title={named(r.countries, 300)}>
                    {r.only ? 'Only ' : 'Refuses '}
                    {named(r.countries)}
                  </span>
                ),
              },
              {
                key: 'blocks',
                label: 'Action',
                get: (r) => (r.blocks ? 'block' : 'observe'),
                render: (r) => (
                  <span className="chips">
                    <Badge tone={r.blocks ? 'danger' : 'warn'}>{r.blocks ? 'block' : 'observe'}</Badge>
                    {r.waiting && (
                      <span title="It lets only some countries in, and refuses nobody until the node has all their addresses">
                        <Badge tone="warn">waiting for addresses</Badge>
                      </span>
                    )}
                  </span>
                ),
              },
              { key: 'matches', label: 'Matches', num: true, render: (r) => num(r.matches) },
              {
                key: 'actions',
                label: '',
                get: () => '',
                render: (r) =>
                  canApply && (
                    <span className="row" style={{ justifyContent: 'flex-end', flexWrap: 'nowrap' }}>
                      <button className="small nowrap" disabled={busy} onClick={() => edit(r.name)}>
                        <Pencil size={13} /> Edit…
                      </button>
                      <button className="small danger nowrap" disabled={busy} onClick={() => open(() => ({ remove: r.name }))}>
                        <Trash2 size={13} /> Remove…
                      </button>
                    </span>
                  ),
              },
            ]}
          />
        )}
      </Card>
      {countries && countries.data.length > 0 && (
        <Card
          title="The countries' addresses"
          icon={MapPin}
          actions={
            canRefresh && (
              <button className="small" disabled={busy} onClick={() => refresh(countries.data.map((d) => d.list))}>
                <RefreshCw size={13} /> Fetch all now
              </button>
            )
          }
        >
          <p className="small muted" style={{ marginTop: 0 }}>
            The prefixes of the countries the rules name, and of no other, from <span className="mono">{countries.source}</span>. They are kept on the node: the rules hold as soon as it starts.
          </p>
          <DataTable
            label="The countries' addresses"
            filterable={countries.data.length > 16}
            rows={byCountry(countries.data).map((c) => ({ ...c, __key: c.code }))}
            columns={[
              {
                key: 'name',
                label: 'Country',
                render: (c) => (
                  <>
                    {c.name} <span className="muted mono small">{c.code}</span>
                  </>
                ),
              },
              { key: 'four', label: 'IPv4 prefixes', num: true, get: (c) => c.four?.entries || 0, render: (c) => num(c.four?.entries || 0) },
              { key: 'six', label: 'IPv6 prefixes', num: true, get: (c) => c.six?.entries || 0, render: (c) => num(c.six?.entries || 0) },
              {
                key: 'fetched',
                label: 'Fetched',
                get: (c) => c.four?.fetched_at_unix || 0,
                render: (c) => (c.four?.fetched_at_unix ? <span className="nowrap">{dateTime(c.four.fetched_at_unix * 1000)}</span> : <span className="muted">–</span>),
              },
              {
                key: 'state',
                label: 'State',
                get: (c) => countryState(c).text,
                render: (c) => {
                  const s = countryState(c)
                  return s.error ? (
                    <span className="small" style={{ display: 'inline-block', minWidth: '13rem', color: 'var(--danger)', overflowWrap: 'anywhere' }}>
                      {s.text}
                    </span>
                  ) : (
                    <Badge tone={s.tone}>{s.text}</Badge>
                  )
                },
              },
              {
                key: 'actions',
                label: '',
                get: () => '',
                render: (c) =>
                  canRefresh && (
                    <button className="small nowrap" disabled={busy} onClick={() => refresh(c.lists)}>
                      <RefreshCw size={13} /> Fetch now
                    </button>
                  ),
              },
            ]}
          />
        </Card>
      )}
      <Lines rules={rules.filter((r) => r.scope === 'frontend')} />
      {dialog && (
        <RuleDialog
          {...dialog}
          mode={status.mode}
          frontends={frontends}
          onClose={() => setDialog(null)}
          onDone={() => {
            setDialog(null)
            onChanged()
          }}
        />
      )}
    </div>
  )
}

// Lines is what a frontend takes to ask a service's rule.
function Lines({ rules }) {
  const [name, setName] = useState('')
  const [host, setHost] = useState('')
  const rule = rules.find((r) => r.name === name) || rules.find((r) => !r.frontends.length) || rules[0]
  if (!rule) return null
  return (
    <Card title="The lines to add" icon={FileCode2}>
      <p className="small muted" style={{ marginTop: 0 }}>
        A service&apos;s rule judges the frontends that ask it, in <a href="#/haproxy/config">HAProxy&apos;s configuration</a>. The maps the lines name are the node&apos;s own: it writes
        them, and changes them in the running HAProxy.
      </p>
      <div className="stack">
        <div className="row" style={{ flexWrap: 'wrap', alignItems: 'flex-end' }}>
          {rules.length > 1 && (
            <div className="field">
              <span className="field-label">Rule</span>
              <div className="chips" role="group" aria-label="Rule">
                {rules.map((r) => (
                  <button key={r.name} className={`small chip ${r === rule ? 'active' : ''}`} aria-pressed={r === rule} onClick={() => setName(r.name)}>
                    {r.name}
                  </button>
                ))}
              </div>
            </div>
          )}
          <label className="field grow">
            <span>One host name only - empty for the whole frontend</span>
            <input className="mono" aria-label="Host name" placeholder="files.example.net" value={host} onChange={(e) => setHost(e.target.value.trim())} />
          </label>
        </div>
        <CopyBlock label="An HTTP frontend" text={httpLines(rule.name, host)} />
        <details>
          <summary className="small">TCP passed through as it is</summary>
          <div className="stack" style={{ marginTop: '0.8rem' }}>
            <CopyBlock label="A TCP frontend" text={tcpLines(rule.name)} />
            <CopyBlock label="A TCP frontend behind the PROXY protocol" text={tcpLines(rule.name, 'session')} />
          </div>
        </details>
      </div>
    </Card>
  )
}

function Choice({ label, value, options, onChange }) {
  return (
    <div className="field">
      <span className="field-label">{label}</span>
      <div className="segmented" role="group" aria-label={label}>
        {options.map(([v, text]) => (
          <button key={text} type="button" className={value === v ? 'active' : ''} aria-pressed={value === v} onClick={() => onChange(v)}>
            {text}
          </button>
        ))}
      </div>
    </div>
  )
}

function CountryPicker({ label, chosen, onChange }) {
  const [text, setText] = useState('')
  const id = useId()
  const offered = text.trim() ? matching(text, chosen) : []
  const add = (code) => {
    onChange([...chosen, code])
    setText('')
  }
  return (
    <div className="field">
      <label className="field-label" htmlFor={id}>
        {label}
      </label>
      {chosen.length > 0 && (
        <div className="chips">
          {chosen.map((c) => (
            <button key={c} type="button" className="small chip" aria-label={`Take ${nameOf(c)} out`} title="Take it out" onClick={() => onChange(chosen.filter((x) => x !== c))}>
              {nameOf(c)} <X size={12} />
            </button>
          ))}
        </div>
      )}
      <input
        id={id}
        autoComplete="off"
        placeholder="A name or a code: Belgium, be"
        value={text}
        onChange={(e) => setText(e.target.value)}
        onKeyDown={(e) => {
          if (e.key !== 'Enter') return
          e.preventDefault()
          if (offered.length) add(offered[0])
        }}
      />
      {text.trim() && (
        <div className="chips" role="group" aria-label="Countries found">
          {offered.slice(0, OFFERED).map((c) => (
            <button key={c} type="button" className="small chip" onClick={() => add(c)}>
              <Plus size={12} /> {nameOf(c)}
            </button>
          ))}
          {offered.length > OFFERED && <span className="small muted">and {offered.length - OFFERED} more - type on</span>}
          {!offered.length && <span className="small muted">No other country has that name or code.</span>}
        </div>
      )}
    </div>
  )
}

// RuleDialog adds, changes or removes a rule in two steps: the form, then
// what the node says of the policy it makes - its errors send back to the
// form - with the difference, before anything is applied. Applied on
// trial, as the Policy tab does.
function RuleDialog({ was, form: initial, remove, saved, mode, frontends, onClose, onDone }) {
  const [form, setForm] = useState(initial || EMPTY)
  const [review, setReview] = useState(null) // { text, warnings }
  const [errors, setErrors] = useState([])
  const [busy, run] = useAction()
  const toast = useToast()
  // An open dialog: the page stays in edit mode.
  useHold(true)
  useEffect(() => {
    const onKey = (e) => e.key === 'Escape' && !busy && onClose()
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  })
  const set = (change) => {
    setForm((f) => ({ ...f, ...change }))
    setErrors([])
  }
  const lacks = remove ? '' : missing(form)
  const everything = !remove && form.scope === 'node' && !form.ports.trim()

  const check = () =>
    run(async () => {
      const base = saved || STARTER
      const text = remove ? withoutRule(base, remove) : withRule(base, was, ruleOf(form))
      const r = await postJSON('/api/security/policy/check', { policy: text })
      if (r.accepted) setReview({ text, warnings: r.warnings || [] })
      else setErrors(r.errors?.length ? r.errors : ['refused'])
    })
  // Removing has no form: its review comes at once.
  useEffect(() => {
    if (remove) check()
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  const apply = async () => {
    const r = await run(() => putJSON('/api/security/policy', { policy: review.text }))
    if (!r) return
    if (!r.accepted) {
      setReview(null)
      setErrors(r.errors?.length ? r.errors : ['refused'])
      return
    }
    if (r.confirmed) toast(remove ? `Rule ${remove} removed` : `Rule ${form.name.trim()} applied, confirmed and saved`)
    else toast(`Not confirmed - the node reverts by itself. ${r.error || ''}`, 'warn')
    onDone()
  }

  const title = remove ? `Remove the rule ${remove}?` : was ? `The rule ${was}` : 'A rule by country'
  return createPortal(
    <div className="modal-backdrop" onClick={() => !busy && onClose()}>
      <div className={`modal card ${review ? 'wide' : ''}`} role="dialog" aria-modal="true" aria-labelledby="country-rule-title" onClick={(e) => e.stopPropagation()}>
        <h2 id="country-rule-title" style={{ marginBottom: '0.4rem' }}>
          {title}
        </h2>
        {review ? (
          <div className="stack" style={{ gap: '0.8rem' }}>
            <p className="muted small" style={{ margin: 0 }}>
              The node accepts this policy. It is applied on trial, and confirmed over a new connection; if it can&apos;t be, the node puts the previous one back by itself within a minute.
            </p>
            <DiffView diff={hunks(lineDiff(saved, review.text))} />
            {review.warnings.map((w) => (
              <div key={w} className="notice warn">
                <strong>Worth a look.</strong> {w}
              </div>
            ))}
            <div className="row" style={{ justifyContent: 'flex-end' }}>
              <button disabled={busy} onClick={() => (remove ? onClose() : setReview(null))}>
                {remove ? 'Cancel' : 'Back'}
              </button>
              <button className={remove ? 'danger solid' : 'primary'} disabled={busy} onClick={apply}>
                {remove ? 'Remove' : 'Apply on trial'}
              </button>
            </div>
          </div>
        ) : (
          <div className="stack" style={{ gap: '0.8rem' }}>
            {!remove && (
              <>
                <label className="field">
                  <span>Name - lowercase letters, digits and dashes</span>
                  <input className="mono" autoFocus={!was} aria-label="Name" maxLength={32} placeholder="everywhere" value={form.name} onChange={(e) => set({ name: e.target.value })} />
                </label>
                <Choice
                  label="It applies to"
                  value={form.scope}
                  onChange={(scope) => set({ scope })}
                  options={[
                    ['node', 'The whole node'],
                    ['frontend', 'A service'],
                  ]}
                />
                <p className="small muted" style={{ margin: 0 }}>
                  {form.scope === 'node'
                    ? 'The kernel refuses, before HAProxy: the client gets no answer.'
                    : "HAProxy refuses, on the frontends or the host names whose configuration asks the rule: the lines are on this page once it is applied. Until a frontend has them, it judges nobody."}
                </p>
                <Choice
                  label="It lets in"
                  value={form.only}
                  onChange={(only) => set({ only })}
                  options={[
                    [false, 'Everyone but these countries'],
                    [true, 'Only these countries'],
                  ]}
                />
                <CountryPicker label="Countries" chosen={form.countries} onChange={(countries) => set({ countries })} />
                {form.only && (
                  <p className="small muted" style={{ margin: 0 }}>
                    An address no known country has is refused too. Allowed and private addresses never are.
                  </p>
                )}
                {form.scope === 'node' && (
                  <label className="field">
                    <span>TCP ports - empty for every one</span>
                    <input className="mono" aria-label="TCP ports" placeholder="6690, 22000" value={form.ports} onChange={(e) => set({ ports: e.target.value })} />
                  </label>
                )}
                {everything && form.only && (
                  <label className="row small" style={{ alignItems: 'flex-start', flexWrap: 'nowrap' }}>
                    <input type="checkbox" checked={form.every} onChange={(e) => set({ every: e.target.checked })} />
                    <span>
                      Every port is meant. A certificate authority checks from several countries: with Let&apos;s Encrypt over HTTP, certificates would stop renewing.
                    </span>
                  </label>
                )}
                {everything && (
                  <div className="notice warn">
                    <strong>Every service of this node at once</strong>
                    {frontends.length > 0 && (
                      <>
                        : <span className="mono">{frontends.join(', ')}</span>
                      </>
                    )}{' '}
                    - and whatever else listens. Only the node&apos;s own API is left out.
                  </div>
                )}
                <Choice
                  label="What it does"
                  value={form.block}
                  onChange={(block) => set({ block })}
                  options={[
                    [false, 'Observe: count only'],
                    [true, 'Block'],
                  ]}
                />
                {form.block && mode !== 'block' && <div className="notice">The module&apos;s mode is {mode}: the rule refuses nobody until the policy&apos;s mode is block.</div>}
              </>
            )}
            {errors.length > 0 && (
              <div className="error-box" role="alert">
                {errors.join('\n')}
              </div>
            )}
            {remove && !errors.length && <span className="muted small">Asking the node…</span>}
            <div className="row" style={{ justifyContent: 'flex-end' }}>
              {lacks && <span className="small muted grow">It needs {lacks}.</span>}
              <button disabled={busy} onClick={onClose}>
                Cancel
              </button>
              {!remove && (
                <button className="primary" disabled={busy || !!lacks} onClick={check}>
                  Review…
                </button>
              )}
            </div>
          </div>
        )}
      </div>
    </div>,
    document.body,
  )
}
