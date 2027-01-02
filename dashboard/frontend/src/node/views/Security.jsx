import {
  AppWindow,
  CheckCircle2,
  Download,
  ExternalLink,
  FileCode2,
  Fingerprint,
  Globe,
  HelpCircle,
  History,
  List,
  OctagonAlert,
  RefreshCw,
  RotateCcw,
  ShieldAlert,
  ShieldCheck,
  ShieldOff,
  Shuffle,
  Unlock,
  Upload,
} from 'lucide-react'
import { useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { deleteJSON, getJSON, postJSON, putJSON } from '../api.js'
import { lockedDomain } from '../cluster.js'
import { useCluster } from '../clusterContext.js'
import { ClusterLockNotice } from '../components/ClusterLock.jsx'
import DataTable from '../components/DataTable.jsx'
import { named } from '../countries.js'
import { dateTime, duration, num } from '../format.js'
import { navigate, useCountdown, usePoll } from '../hooks.jsx'
import { useMay } from '../may.js'
import { countryName, operatorName } from '../places.js'
import {
  DURATIONS,
  HTTP_LINES,
  MODES,
  POLL_MS,
  STARTER,
  TCP_LINES,
  actionLabel,
  actionTone,
  addressOf,
  byOf,
  durationLabel,
  listState,
  needsForce,
  parseTargets,
  scoreText,
  sourceHints,
  syslogState,
  untilText,
  verdictLabel,
} from '../security.js'
import { usePlaces } from '../usePlaces.js'
import { DiffView, Editor } from '../../shared/Editor.jsx'
import { hunks, lineDiff } from '../../shared/diff.js'
import { useHold } from '../../shared/holds.js'
import { Badge, Card, ErrorBox, Loading, PageHeader, Stat, Tabs, useAction, useConfirm, useToast } from '../../shared/ui.jsx'
import Module from './Module.jsx'
import CopyBlock from './security/CopyBlock.jsx'
import Countries from './security/Countries.jsx'
import Fingerprints from './security/Fingerprints.jsx'
import { Country, Credit, Operator, WhereFrom } from './security/Places.jsx'

// Apps › Security: the security extension (docs/guide/security-
// extension.md) - whom the node refuses before HAProxy takes the
// connection, and why: the decisions in force, the lists the policy
// names, the frontends that count their clients, the last matches, and
// what the applications behind it log, and the policy itself, applied on
// trial like a firewall ruleset - or, on a member of a cluster that
// manages it, the cluster's.

// Its page on the docs site, by the file's permalink.
const DOCS = 'https://janus.sw-servers.net/docs/guide/security-extension.md'

const BASE = '/apps/security'

const TABS = [
  { id: 'decisions', label: 'Decisions', icon: OctagonAlert },
  { id: 'lists', label: 'Lists', icon: List },
  { id: 'countries', label: 'Countries', icon: Globe },
  { id: 'frontends', label: 'Frontends', icon: Shuffle },
  { id: 'matches', label: 'Last matches', icon: History },
  { id: 'fingerprints', label: 'Fingerprints', icon: Fingerprint },
  { id: 'applications', label: 'Applications', icon: AppWindow },
  { id: 'policy', label: 'Policy', icon: FileCode2 },
]

// Asked every 5 s, not at the page's pace (security.js).
const EVERY = POLL_MS

export default function Security({ route }) {
  const status = usePoll('/api/security/status', { every: EVERY })
  const st = status.data
  // A policy on trial: the page stays in edit mode until it's settled.
  useHold(!!st?.trial_pending)
  const left = useCountdown(st?.trial_pending ? st.trial_revert_at_unix : 0)
  const [busy, run] = useAction()
  const may = useMay()
  const [path, query] = route.split('?')
  const tab = TABS.find((t) => t.id === path.split('/')[3]) || TABS[0]
  // "Why?" asks about an address: in the route, so a link says it too.
  const explain = new URLSearchParams(query || '').get('explain') || ''
  const [asked, setAsked] = useState(0)
  const why = (target) => {
    setAsked((n) => n + 1)
    navigate(`${BASE}?explain=${encodeURIComponent(addressOf(target))}`)
  }
  // The policy's draft outlives a look at another tab.
  const [draft, setDraft] = useState(null)
  // A rule written under Countries changed the saved policy: a draft
  // begun before would take it back.
  const policyChanged = () => {
    setDraft(null)
    status.reload()
  }

  // Opened by hand on a node without the extension - its entry isn't
  // listed there.
  if (st?.state === 'not_enabled' || (status.error && /isn't in this node's image/.test(String(status.error.message)))) return <Module module="security" state={{ state: 'not_enabled' }} />

  const mode = MODES[st?.mode] || MODES.off
  return (
    <>
      <PageHeader
        title="Security"
        subtitle="Hostile addresses refused before HAProxy takes their connections - the ones you block, the ones of the lists the policy names, the ones the node finds by itself"
        actions={
          <a className="button small" href={DOCS} target="_blank" rel="noreferrer">
            Security guide <ExternalLink size={12} />
          </a>
        }
      />
      {status.error && <ErrorBox error={status.error} />}
      <div className="stack">
        <Card
          title="State"
          icon={ShieldAlert}
          actions={
            st ? (
              <>
                {st.trial_pending && (
                  <Badge tone="warn" dot>
                    On trial - reverts in {left}s
                  </Badge>
                )}
                <Badge tone={mode.tone} dot={st.mode !== 'off'}>
                  {mode.label}
                </Badge>
              </>
            ) : (
              <Badge>…</Badge>
            )
          }
        >
          {!st ? (
            <Loading />
          ) : (
            <div className="stack" style={{ gap: '0.6rem' }}>
              {st.trial_pending && (
                <div className="notice warn row">
                  <span>A policy is on trial. Unless it&apos;s confirmed over a new connection, the node puts the previous one back in {left}s.</span>
                  <span className="grow" />
                  {may('SecurityService/SecurityConfirm') && (
                    <button
                      className="primary small"
                      disabled={busy}
                      onClick={() =>
                        run(async () => {
                          await postJSON('/api/security/policy/confirm', {})
                          status.reload()
                        }, 'Policy confirmed and saved')
                      }
                    >
                      Confirm now
                    </button>
                  )}
                </div>
              )}
              {st.error && <div className="error-box">{st.error}</div>}
              <span className="small">
                {st.configured || st.trial_pending ? (
                  mode.text
                ) : (
                  <>
                    No policy is saved: the module is off. Write one under <a href={`#${BASE}/policy`}>Policy</a> - start by observing.
                  </>
                )}
              </span>
              <span className="small muted">
                {st.engine_version ? (
                  <>
                    Daemon <span className="mono">janus-guard {st.engine_version}</span>
                  </>
                ) : (
                  'The daemon has not answered yet'
                )}
                {' · '}
                {st.allowed === 1 ? '1 prefix' : `${num(st.allowed)} prefixes`} never refused (the policy&apos;s <span className="mono">allow</span>)
              </span>
            </div>
          )}
        </Card>
        <div className="grid grid-4">
          <Stat label="Decisions in force" value={st ? num(st.decisions) : '–'} sub="addresses and prefixes, blocked or allowed" />
          <Stat label="Refused by decisions" value={st ? num(st.refused_by_decisions) : '–'} sub="connections, since the rules were loaded" />
          <Stat label="Refused by lists" value={st ? num(st.refused_by_lists) : '–'} sub={st ? `${st.lists.length === 1 ? '1 list' : `${st.lists.length} lists`} in the policy` : ''} />
          {st?.countries && <Stat label="Refused by country" value={num(st.refused_by_countries)} sub={st.countries.rules.length === 1 ? '1 rule' : `${st.countries.rules.length} rules`} />}
          <Stat label="Observed without refusing" value={st ? num(st.observed) : '–'} sub="matches counted only" />
        </div>
        <div>
          <Tabs tabs={TABS} active={tab.id} onChange={(id) => navigate(id === 'decisions' ? BASE : `${BASE}/${id}`)} />
          {!st ? null : tab.id === 'decisions' ? (
            <Decisions mode={st.mode} explain={explain} asked={asked} why={why} onChanged={status.reload} />
          ) : tab.id === 'lists' ? (
            <Lists lists={st.lists} onRefreshed={status.reload} />
          ) : tab.id === 'countries' ? (
            <Countries status={st} frontends={[...st.protected_frontends, ...st.unprotected_frontends]} onChanged={policyChanged} />
          ) : tab.id === 'frontends' ? (
            <Frontends tracked={st.protected_frontends} untracked={st.unprotected_frontends} />
          ) : tab.id === 'matches' ? (
            <Matches hits={st.recent} why={why} />
          ) : tab.id === 'fingerprints' ? (
            <Fingerprints mode={st.mode} />
          ) : tab.id === 'applications' ? (
            <Applications syslog={st.syslog} />
          ) : (
            <Policy draft={draft} setDraft={setDraft} onApplied={status.reload} />
          )}
        </div>
      </div>
    </>
  )
}

const ACTION_CHIPS = [
  ['', 'All'],
  ['block', 'Blocked'],
  ['allow', 'Allowed'],
  ['observe', 'Would be blocked'],
]

function ActionBadge({ action }) {
  return <Badge tone={actionTone(action)}>{actionLabel(action)}</Badge>
}

function Decisions({ mode, explain, asked, why, onChanged }) {
  const [action, setAction] = useState('')
  const list = usePoll(`/api/security/decisions${action ? `?action=${action}` : ''}`, { every: EVERY })
  const may = useMay()
  const canDecide = may('SecurityService/SecurityDecide')
  const canRevoke = may('SecurityService/SecurityRevoke')
  const [dialog, setDialog] = useState(null) // 'block' or 'allow'
  const [busy, run] = useAction()
  const confirm = useConfirm()
  const toast = useToast()
  const decisions = list.data?.decisions || []
  const total = list.data?.total || 0
  const places = usePlaces(decisions.map((d) => d.target))
  // When the answer came: what is left of a decision is counted from it.
  const now = (list.at || 0) / 1000
  // A change made here: the list, the tiles, and the explanation shown,
  // which may be about the very address.
  const [changes, setChanges] = useState(0)
  const changed = () => {
    list.reload()
    setChanges((n) => n + 1)
    onChanged()
  }

  const revoke = async (d) => {
    const allow = d.action === 'allow'
    const ok = await confirm({
      title: allow ? `Stop allowing ${d.target}?` : `Unblock ${d.target}?`,
      body: allow ? (
        <p>Its decision ends now: the address is judged like any other again.</p>
      ) : (
        <p>Its decision ends now: its new connections are let in again, unless a list still holds it.</p>
      ),
      action: allow ? 'Stop allowing' : 'Unblock',
      danger: true,
    })
    if (!ok) return
    const r = await run(() => deleteJSON(`/api/security/decisions?target=${encodeURIComponent(d.target)}`))
    if (!r) return
    if (r.revoked) toast(allow ? `${d.target} is no longer allowed` : `${d.target} unblocked`)
    else toast(`No decision names ${d.target} any more`, 'warn')
    changed()
  }

  return (
    <div className="stack">
      <Card
        title="Decisions in force"
        icon={OctagonAlert}
        actions={
          canDecide && (
            <>
              <button className="small" onClick={() => setDialog('allow')}>
                <ShieldCheck size={14} /> Allow an address…
              </button>
              <button className="small primary" onClick={() => setDialog('block')}>
                <OctagonAlert size={14} /> Block an address…
              </button>
            </>
          )
        }
      >
        <p className="small muted" style={{ marginTop: 0 }}>
          One address or prefix each, what is done with it, why, by whom and until when. They are this node&apos;s own, kept across its reboots.
          {mode !== 'block' && decisions.some((d) => d.action === 'block') && (
            <>
              {' '}
              <strong>The module&apos;s mode is {mode}: the blocks are recorded, and refuse nothing.</strong>
            </>
          )}
        </p>
        {list.error && <ErrorBox error={list.error} />}
        {total > decisions.length && (
          <div className="notice">
            The first {num(decisions.length)} of {num(total)} decisions are shown. Explain an address below to find the ones that hold it.
          </div>
        )}
        {!list.data && !list.error ? (
          <Loading />
        ) : (
          <DataTable
            label="Decisions in force"
            rows={decisions.map((d) => ({ ...d, __key: d.target }))}
            empty={action ? 'No decision of that kind.' : 'No decision: nobody is blocked or allowed by hand, and the node has found nobody.'}
            initialSort={{ key: 'since_unix', dir: -1 }}
            maxHeight="60vh"
            toolbar={
              <div className="chips" role="group" aria-label="Decisions shown">
                {ACTION_CHIPS.map(([id, label]) => (
                  <button key={id} className={`small chip ${action === id ? 'active' : ''}`} aria-pressed={action === id} onClick={() => setAction(id)}>
                    {label}
                  </button>
                ))}
              </div>
            }
            columns={[
              { key: 'target', label: 'Target', render: (d) => <span className="mono">{d.target}</span> },
              ...(places.on
                ? [
                    { key: 'country', label: 'Country', get: (d) => countryName(places.of(d.target)?.country), render: (d) => <Country place={places.of(d.target)} /> },
                    { key: 'operator', label: 'Operator', get: (d) => operatorName(places.of(d.target)), render: (d) => <Operator place={places.of(d.target)} /> },
                  ]
                : []),
              { key: 'action', label: 'Action', render: (d) => <ActionBadge action={d.action} /> },
              { key: 'cause', label: 'Cause' },
              { key: 'by', label: 'By', get: byOf, className: 'nowrap' },
              { key: 'since_unix', label: 'Since', render: (d) => <span className="nowrap">{dateTime(d.since_unix * 1000)}</span> },
              {
                key: 'until_unix',
                label: 'Until',
                // Sorted by time, the ones nothing ends last.
                get: (d) => d.until_unix || Number.MAX_SAFE_INTEGER,
                render: (d) =>
                  d.until_unix ? (
                    <span className="nowrap" title={`${duration(d.until_unix - now)} left`}>
                      {untilText(d, dateTime)}
                    </span>
                  ) : (
                    <span className="muted nowrap">{untilText(d, dateTime)}</span>
                  ),
              },
              {
                key: 'hits',
                label: 'Refusals',
                num: true,
                // Counted for a single address only.
                render: (d) => (d.target.includes('/') || d.action === 'allow' ? <span className="muted">–</span> : num(d.hits)),
              },
              { key: 'note', label: 'Note', render: (d) => <span className="small">{d.note}</span> },
              {
                key: 'actions',
                label: '',
                get: () => '',
                render: (d) => (
                  <span className="row" style={{ justifyContent: 'flex-end', flexWrap: 'nowrap' }}>
                    <button className="small" onClick={() => why(d.target)} title={`What a new connection from ${addressOf(d.target)} gets, and why`}>
                      <HelpCircle size={13} /> Why?
                    </button>
                    {canRevoke && (
                      <button className="small danger" disabled={busy} onClick={() => revoke(d)}>
                        <Unlock size={13} /> {d.action === 'allow' ? 'Stop allowing…' : 'Unblock…'}
                      </button>
                    )}
                  </span>
                ),
              },
            ]}
          />
        )}
        {decisions.length > 0 && <Credit places={places} />}
      </Card>
      {/* Asked again - a row's "Why?", another address: a new box, on its answer. */}
      <Explain key={`${explain} ${asked}`} address={explain} changes={changes} />
      {dialog && (
        <DecideDialog
          action={dialog}
          mode={mode}
          onClose={() => setDialog(null)}
          onDone={() => {
            setDialog(null)
            changed()
          }}
        />
      )}
    </div>
  )
}

// DecideDialog blocks or allows the addresses typed. A block the node
// refuses unless forced - the address the request comes from, a very
// wide prefix - shows its sentence and offers to block anyway.
function DecideDialog({ action, mode, onClose, onDone }) {
  const block = action === 'block'
  const [targets, setTargets] = useState('')
  const [seconds, setSeconds] = useState(block ? 12 * 3600 : 0)
  const [note, setNote] = useState('')
  const [refusal, setRefusal] = useState('')
  const [busy, run] = useAction()
  const toast = useToast()
  // An open dialog: the page stays in edit mode.
  useHold(true)
  useEffect(() => {
    const onKey = (e) => e.key === 'Escape' && onClose()
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  })
  const list = parseTargets(targets)
  const what = list.length === 1 ? list[0] : `${list.length} addresses`

  const send = async (force) => {
    const r = await run(async () => {
      try {
        return await postJSON('/api/security/decisions', { targets: list, action, duration_seconds: seconds, note: note.trim(), force })
      } catch (err) {
        if (!needsForce(err)) throw err
        setRefusal(err.message)
        return null
      }
    })
    if (!r) return
    if (!block) toast(`${what} allowed`)
    else if (mode === 'block') toast(`${what} blocked`)
    else toast(`${what} recorded as blocked - nothing is refused while the module's mode is ${mode}`, 'warn')
    onDone()
  }

  return createPortal(
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal card" role="dialog" aria-modal="true" aria-labelledby="security-decide-title" onClick={(e) => e.stopPropagation()}>
        <h2 id="security-decide-title" style={{ marginBottom: '0.4rem' }}>
          {block ? 'Block an address' : 'Allow an address'}
        </h2>
        <p className="muted small" style={{ marginTop: 0 }}>
          {block
            ? 'Its new connections are refused in the kernel, whatever the port. Connections already established are not cut, and the node’s own API stays open to it.'
            : 'An allowed address is never refused, whatever blocks it elsewhere: a decision, a list, the node’s own detection.'}
        </p>
        <div className="stack" style={{ gap: '0.8rem' }}>
          <label className="field">
            <span>Addresses and prefixes - one a line, or separated by commas</span>
            <textarea
              className="mono"
              autoFocus
              rows={3}
              aria-label="Addresses and prefixes"
              placeholder={'198.51.100.7\n198.51.100.0/24\n2001:db8:bad::/48'}
              value={targets}
              onChange={(e) => {
                setTargets(e.target.value)
                setRefusal('')
              }}
            />
          </label>
          <div className="field">
            <span className="field-label">For how long</span>
            <div className="segmented" role="group" aria-label="For how long">
              {DURATIONS.map((d) => (
                <button key={d.seconds} type="button" className={seconds === d.seconds ? 'active' : ''} aria-pressed={seconds === d.seconds} onClick={() => setSeconds(d.seconds)}>
                  {durationLabel(d, action)}
                </button>
              ))}
            </div>
          </div>
          <label className="field">
            <span>Note - why, kept with the decision</span>
            <input aria-label="Note" maxLength={500} value={note} onChange={(e) => setNote(e.target.value)} placeholder={block ? 'scanning the shop' : 'our monitoring'} />
          </label>
          {block && mode !== 'block' && (
            <div className="notice">The module&apos;s mode is {mode}: the block is recorded, and refuses nothing until the policy&apos;s mode is block.</div>
          )}
          {refusal && (
            <div className="notice warn" role="alert">
              <strong>The node didn&apos;t block it.</strong> {refusal}
              <div className="small" style={{ marginTop: '0.3rem' }}>
                Requests made from this page reach the node from the Controller&apos;s address. Block anyway forces it.
              </div>
            </div>
          )}
          <div className="row" style={{ justifyContent: 'flex-end' }}>
            <button onClick={onClose}>Cancel</button>
            {refusal ? (
              <button className="danger solid" disabled={busy || !list.length} onClick={() => send(true)}>
                Block anyway
              </button>
            ) : (
              <button className="primary" disabled={busy || !list.length} onClick={() => send(false)}>
                {block ? 'Block' : 'Allow'}
              </button>
            )}
          </div>
        </div>
      </div>
    </div>,
    document.body,
  )
}

// places: each address's country and operator (usePlaces), when asked for.
function HitsTable({ hits, why, places }) {
  return (
    <div className="table-wrap">
      <table>
        <thead>
          <tr>
            <th>When</th>
            {why && <th>Address</th>}
            {places?.on && <th>Country</th>}
            {places?.on && <th>Operator</th>}
            <th className="num">Port</th>
            <th>By</th>
            <th />
            {why && <th />}
          </tr>
        </thead>
        <tbody>
          {hits.map((h, i) => (
            <tr key={`${h.at_unix} ${h.address} ${h.port} ${i}`}>
              <td className="nowrap">{dateTime(h.at_unix * 1000)}</td>
              {why && <td className="mono">{h.address}</td>}
              {places?.on && (
                <td>
                  <Country place={places.of(h.address)} />
                </td>
              )}
              {places?.on && (
                <td>
                  <Operator place={places.of(h.address)} />
                </td>
              )}
              <td className="num mono">{h.port}</td>
              <td>
                {h.by === 'decision' ? (
                  'a decision'
                ) : h.by.startsWith('country:') ? (
                  <>
                    country rule <span className="mono">{h.by.slice('country:'.length)}</span>
                  </>
                ) : (
                  <span className="mono">{h.by}</span>
                )}
              </td>
              <td>{h.refused ? <Badge tone="danger">refused</Badge> : <Badge tone="warn">observed</Badge>}</td>
              {why && (
                <td style={{ textAlign: 'right' }}>
                  <button className="small" onClick={() => why(h.address)} title={`What a new connection from ${h.address} gets, and why`}>
                    <HelpCircle size={13} /> Why?
                  </button>
                </td>
              )}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

// Explain says what a new connection from an address gets now, and why
// (SecurityExplain): the address asked comes from the route - a row's
// "Why?" - or from its own field.
function Explain({ address, changes }) {
  const [typed, setTyped] = useState(address)
  const [state, setState] = useState(() => (address ? { loading: true } : {}))
  const [again, setAgain] = useState(0)
  const box = useRef(null)
  // An answer that was asked for comes into view - a row's "Why?" may be
  // far above; one read again after a change stays where it is.
  const show = useRef(!!address)
  useEffect(() => {
    if (!address) return undefined
    let cancelled = false
    getJSON(`/api/security/explain?address=${encodeURIComponent(address)}`).then(
      (data) => !cancelled && setState({ data }),
      (error) => !cancelled && setState({ error }),
    )
    return () => {
      cancelled = true
    }
  }, [address, again, changes])
  useEffect(() => {
    if (!show.current || !(state.data || state.error)) return
    show.current = false
    box.current?.scrollIntoView({ block: 'nearest' })
  }, [state.data, state.error])

  const ask = () => {
    const a = typed.trim()
    if (!a) return
    if (a !== address) {
      navigate(`${BASE}?explain=${encodeURIComponent(a)}`)
      return
    }
    show.current = true
    setState((s) => ({ ...s, loading: true }))
    setAgain((n) => n + 1)
  }
  const e = state.data
  const places = usePlaces(e ? [e.address] : [])
  const counted = scoreText(e?.score)
  return (
    <div ref={box}>
      <Card title="Explain an address" icon={HelpCircle}>
        <p className="small muted" style={{ marginTop: 0 }}>
          What a new connection from an address gets now, and why: the decision or the list that holds it, what HAProxy counts against it, its last matches.
        </p>
        <div className="row" style={{ alignItems: 'flex-end', flexWrap: 'wrap' }}>
          <label className="field grow">
            <span>Address</span>
            <input className="mono" aria-label="Address to explain" placeholder="198.51.100.7" value={typed} onChange={(ev) => setTyped(ev.target.value)} onKeyDown={(ev) => ev.key === 'Enter' && ask()} />
          </label>
          <button disabled={state.loading || !typed.trim()} onClick={ask}>
            <HelpCircle size={15} /> Explain
          </button>
        </div>
        {state.error && (
          <div style={{ marginTop: '0.8rem' }}>
            <ErrorBox error={state.error} />
          </div>
        )}
        {e && (
          <div className="stack" style={{ marginTop: '0.9rem', gap: '0.8rem' }}>
            <dl className="kv">
              <dt>Address</dt>
              <dd className="mono">{e.address}</dd>
              {places.on && (
                <>
                  <dt>Country</dt>
                  <dd>
                    <Country place={places.of(e.address)} />
                  </dd>
                  <dt>Operator</dt>
                  <dd>
                    <Operator place={places.of(e.address)} />
                  </dd>
                </>
              )}
              <dt>Verdict</dt>
              <dd>
                <Badge tone={actionTone(e.verdict)}>{verdictLabel(e.verdict)}</Badge>
              </dd>
              <dt>Why</dt>
              <dd>{e.reason}</dd>
              <dt>Lists</dt>
              <dd>{e.lists.length ? <span className="mono">{e.lists.join(', ')}</span> : <span className="muted">in none</span>}</dd>
              {e.countries?.length > 0 && (
                <>
                  <dt>In the rules&apos; countries</dt>
                  <dd>{named(e.countries)}</dd>
                </>
              )}
              <dt>Counted</dt>
              <dd>{counted ? <span className="mono">{counted}</span> : <span className="muted">nothing held against it by HAProxy&apos;s counters</span>}</dd>
            </dl>
            {e.decisions.length > 0 && (
              <div>
                <div className="small muted" style={{ marginBottom: '0.3rem' }}>
                  Decisions that hold it
                </div>
                <div className="table-wrap">
                  <table>
                    <thead>
                      <tr>
                        <th>Target</th>
                        <th>Action</th>
                        <th>Cause</th>
                        <th>By</th>
                        <th>Until</th>
                        <th>Note</th>
                      </tr>
                    </thead>
                    <tbody>
                      {e.decisions.map((d) => (
                        <tr key={d.target}>
                          <td className="mono">{d.target}</td>
                          <td>
                            <ActionBadge action={d.action} />
                          </td>
                          <td>{d.cause}</td>
                          <td>{byOf(d)}</td>
                          <td className="nowrap">{untilText(d, dateTime)}</td>
                          <td className="small">{d.note}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </div>
            )}
            <div>
              <div className="small muted" style={{ marginBottom: '0.3rem' }}>
                Its last matches
              </div>
              {e.recent.length ? <HitsTable hits={e.recent} /> : <span className="small muted">None the node remembers.</span>}
            </div>
            <Credit places={places} />
          </div>
        )}
      </Card>
    </div>
  )
}

// VIA says how a list reaches the node when it doesn't fetch it itself.
const VIA = { proxy: 'through the proxy', pushed: 'given to the node' }

function Lists({ lists, onRefreshed }) {
  const [busy, run] = useAction()
  const canRefresh = useMay()('SecurityService/SecurityListRefresh')
  const refresh = (name) =>
    run(
      async () => {
        await postJSON('/api/security/lists/refresh', { name })
        // The fetch itself takes a moment: the next answers show it.
        setTimeout(onRefreshed, 1500)
      },
      name ? `Fetching ${name} now - it shows here once fetched` : 'Fetching every list now - they show here once fetched',
    )
  return (
    <Card
      title="Lists"
      icon={List}
      actions={
        canRefresh &&
        lists.length > 0 && (
          <button className="small" disabled={busy} onClick={() => refresh('')}>
            <RefreshCw size={13} /> Fetch all now
          </button>
        )
      }
    >
      <p className="small muted" style={{ marginTop: 0 }}>
        The addresses the node fetches from elsewhere, at each list&apos;s own pace - named in the policy&apos;s <span className="mono">lists</span>. A fetch that fails leaves a list as it was
        last fetched. They are fetched again after a reboot, and block nothing until then.{' '}
        {lists.some((l) => l.via === 'pushed') && 'This node waits to be given some of them: by its Controller, or with janusctl.'}
      </p>
      {lists.length === 0 ? (
        <div className="empty">
          The policy names no list. Add one under <a href={`#${BASE}/policy`}>Policy</a> - the{' '}
          <a href={`${DOCS}#lists`} target="_blank" rel="noreferrer">
            guide
          </a>{' '}
          has the keys and lists worth knowing.
        </div>
      ) : (
        <DataTable
          label="Lists"
          filterable={lists.length > 8}
          rows={lists.map((l) => ({ ...l, __key: l.name }))}
          columns={[
            {
              key: 'name',
              label: 'Name',
              width: '26%',
              render: (l) => (
                <>
                  <span className="mono">{l.name}</span>
                  {l.cause && <span className="muted small"> · {l.cause}</span>}
                  <div className="muted small mono" style={{ overflowWrap: 'anywhere' }}>
                    {l.source}
                  </div>
                  {VIA[l.via] && <div className="muted small">{VIA[l.via]}</div>}
                </>
              ),
            },
            { key: 'action', label: 'Action', render: (l) => <ActionBadge action={l.action} /> },
            { key: 'entries', label: 'Prefixes', num: true, render: (l) => num(l.entries) },
            { key: 'skipped', label: 'Left out', num: true, render: (l) => (l.skipped ? <span title="Lines refused: private or reserved, too wide, not an address">{num(l.skipped)}</span> : <span className="muted">0</span>) },
            { key: 'hits', label: 'Matches', num: true, render: (l) => num(l.hits) },
            { key: 'fetched_at_unix', label: 'Fetched', render: (l) => (l.fetched_at_unix ? <span className="nowrap">{dateTime(l.fetched_at_unix * 1000)}</span> : <span className="muted">–</span>) },
            { key: 'next_fetch_unix', label: 'Next', render: (l) => (l.next_fetch_unix ? <span className="nowrap">{dateTime(l.next_fetch_unix * 1000)}</span> : <span className="muted">–</span>) },
            {
              key: 'state',
              label: 'State',
              get: (l) => listState(l).text,
              render: (l) => {
                const s = listState(l)
                // Room for a failure's sentence, which wraps.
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
              render: (l) =>
                canRefresh &&
                l.enabled && (
                  <button className="small nowrap" disabled={busy} onClick={() => refresh(l.name)}>
                    <RefreshCw size={13} /> Fetch now
                  </button>
                ),
            },
          ]}
        />
      )}
    </Card>
  )
}

function Frontends({ tracked, untracked }) {
  return (
    <div className="stack">
      <Card title="HAProxy's frontends" icon={Shuffle}>
        <p className="small muted" style={{ marginTop: 0 }}>
          A frontend with the lines below counts what each client does in the node&apos;s <span className="mono">janus_security</span> table - what the node&apos;s detection reads - and
          refuses a blocked client where the kernel can&apos;t tell it apart (behind the PROXY protocol).
        </p>
        {tracked.length + untracked.length === 0 ? (
          <span className="muted small">HAProxy&apos;s configuration has no frontend.</span>
        ) : (
          <dl className="kv">
            <dt>Tracking the table</dt>
            <dd>
              {tracked.length ? (
                <span className="chips">
                  {tracked.map((f) => (
                    <Badge key={f} tone="ok">
                      {f}
                    </Badge>
                  ))}
                </span>
              ) : (
                <span className="muted">none</span>
              )}
            </dd>
            <dt>Not tracking it</dt>
            <dd>
              {untracked.length ? (
                <>
                  <span className="chips">
                    {untracked.map((f) => (
                      <Badge key={f} tone="warn">
                        {f}
                      </Badge>
                    ))}
                  </span>
                  <div className="small muted" style={{ marginTop: '0.35rem' }}>
                    Nothing these frontends see is detected. The kernel still refuses, there too, what a decision or a list blocks.
                  </div>
                </>
              ) : (
                <span className="muted">none</span>
              )}
            </dd>
          </dl>
        )}
      </Card>
      <Card title="The lines to add" icon={FileCode2}>
        <p className="small muted" style={{ marginTop: 0 }}>
          In each frontend to protect, in <a href="#/haproxy/config">HAProxy&apos;s configuration</a>. The table and the maps under{' '}
          <span className="mono">/etc/haproxy/janus-security/</span> are the node&apos;s own: it writes them, the configuration only uses them.
        </p>
        <div className="stack">
          <CopyBlock label="An HTTP frontend" text={HTTP_LINES} />
          <CopyBlock label="A TCP frontend - TLS passed through as it is" text={TCP_LINES} />
        </div>
        <p className="small muted" style={{ marginBottom: 0 }}>
          Counting known probes and refused sign-ins needs HAProxy 3.2 or later; connections and errors work with every HAProxy a node runs.
        </p>
      </Card>
    </div>
  )
}

function Matches({ hits, why }) {
  const places = usePlaces(hits.map((h) => h.address))
  return (
    <div className="stack">
      <WhereFrom hits={hits} places={places} />
      <Card title="Last matches" icon={History}>
        <p className="small muted" style={{ marginTop: 0 }}>
          The last connections refused - or, while observing, that would have been: a sample the kernel logs, ten a second at most, newest first.
        </p>
        {hits.length ? <HitsTable hits={hits} why={why} places={places} /> : <div className="empty">No match since the node started.</div>}
        {hits.length > 0 && <Credit places={places} />}
      </Card>
    </div>
  )
}

// Applications: what the node heard by syslog from the applications
// behind it (the status's syslog, absent while the policy names none) -
// where it listens or why it doesn't, the lines of senders no source
// names, and for each source what became of its lines. Nothing to act
// on: what there is to fix is the policy's, or HAProxy's configuration.
function Applications({ syslog }) {
  if (!syslog) {
    return (
      <Card title="Applications" icon={AppWindow}>
        {/* A paragraph, not .empty: a link in running text is underlined (controller.css). */}
        <p className="small muted" style={{ margin: 0 }}>
          The policy names no application. It can name the ones behind this node that log the sign-ins they refuse, and have them send their logs here by syslog: each refused sign-in
          is then held against the client that made it - the{' '}
          <a href={`${DOCS}#what-applications-log`} target="_blank" rel="noreferrer">
            guide
          </a>{' '}
          has the keys of the policy&apos;s <span className="mono">syslog</span>.
        </p>
      </Card>
    )
  }
  const state = syslogState(syslog)
  const sources = syslog.sources || []
  const hints = sources.flatMap((s) => sourceHints(s).map((h) => ({ ...h, name: s.name })))
  const when = (unix) => (unix ? <span className="nowrap">{dateTime(unix * 1000)}</span> : <span className="muted">–</span>)
  return (
    <Card
      title="Applications"
      icon={AppWindow}
      actions={
        state.listening ? (
          <Badge tone="ok" dot>
            listening
          </Badge>
        ) : (
          <Badge tone="danger" dot>
            not listening
          </Badge>
        )
      }
    >
      <p className="small muted" style={{ marginTop: 0 }}>
        The sign-ins the applications behind this node refuse, as they log them: sent here by syslog, each line a pattern matches is held against the client that made it - named in the
        policy&apos;s <span className="mono">syslog</span> (
        <a href={`${DOCS}#what-applications-log`} target="_blank" rel="noreferrer">
          guide
        </a>
        ). The node keeps the counts, never the lines.
      </p>
      <div className="stack" style={{ gap: '0.8rem' }}>
        {!state.listening && (
          <div className="error-box" role="alert">
            The node doesn&apos;t listen for syslog: {state.text}
          </div>
        )}
        <dl className="kv">
          <dt>Listening on</dt>
          <dd>
            {state.listening ? (
              <>
                <span className="mono">{state.text}</span> <span className="muted">- UDP and TCP</span>
              </>
            ) : (
              <span className="muted">nowhere</span>
            )}
          </dd>
          <dt>From other senders</dt>
          <dd>
            {syslog.strangers > 0 ? (
              <>
                <span className="mono">{num(syslog.strangers)}</span> {syslog.strangers === 1 ? 'line' : 'lines'} of senders no source names, not read - a source&apos;s{' '}
                <span className="mono">from</span> has the application&apos;s addresses as the node sees them
              </>
            ) : (
              <span className="muted">no line of a sender no source names</span>
            )}
          </dd>
        </dl>
        <DataTable
          label="What each application logged"
          filterable={sources.length > 8}
          rows={sources.map((s) => ({ ...s, __key: s.name }))}
          empty="The policy's syslog names no source."
          columns={[
            { key: 'name', label: 'Source', render: (s) => <span className="mono">{s.name}</span> },
            { key: 'lines', label: 'Lines read', num: true, render: (s) => num(s.lines) },
            { key: 'matched', label: 'Matched', num: true, render: (s) => num(s.matched) },
            { key: 'attributed', label: 'Held against a client', num: true, render: (s) => num(s.attributed) },
            { key: 'ambiguous', label: 'Several clients', num: true, render: (s) => num(s.ambiguous) },
            { key: 'unattributed', label: 'No client', num: true, render: (s) => num(s.unattributed) },
            { key: 'dropped', label: 'Dropped', num: true, render: (s) => (s.dropped ? num(s.dropped) : <span className="muted">0</span>) },
            { key: 'last_line_unix', label: 'Last line', render: (s) => when(s.last_line_unix) },
            { key: 'last_match_unix', label: 'Last match', render: (s) => when(s.last_match_unix) },
          ]}
        />
        {hints.map((h) => (
          <div key={`${h.name} ${h.text}`} className={h.tone ? `notice ${h.tone}` : 'notice'}>
            <span className="mono">{h.name}</span>: {h.text}
          </div>
        ))}
        <p className="small muted" style={{ margin: 0 }}>
          A matched line is a refused sign-in. <strong>Held against a client</strong>: the address the line names, when the node saw it come through a frontend that counts its clients - or,
          the line naming the node or nobody, the one client that had just connected to the application. <strong>Several clients</strong> had just connected: the line is held against
          nobody. <strong>No client</strong>: the line names an address the node never saw, or nobody had just connected. <strong>Dropped</strong>: lines left unread, past 200 a second.
        </p>
      </div>
    </Card>
  )
}

function Policy({ draft, setDraft, onApplied }) {
  const [saved, setSaved] = useState(null) // { policy, is_default }
  const [loadError, setLoadError] = useState(null)
  const [check, setCheck] = useState(null)
  const [result, setResult] = useState(null)
  const [busy, run] = useAction()
  const confirm = useConfirm()
  const toast = useToast()
  const may = useMay()
  const canApply = may('SecurityService/SecurityApplyPolicy')
  // Check is the apply RPC's validate-only call: kept while read-only,
  // and on a member whose cluster manages the policy - the node lets a
  // check through its lock.
  const canCheck = may('SecurityService/SecurityApplyPolicy', 'validate-locked')
  // The policy is the cluster's here: no Apply, no Remove (may.js).
  const { cluster } = useCluster()
  const byCluster = !!lockedDomain(cluster, 'SecurityService/SecurityApplyPolicy')

  const load = async (reset) => {
    try {
      const r = await getJSON('/api/security/policy')
      setSaved(r)
      if (reset || draft == null) setDraft(r.is_default ? STARTER : r.policy)
      setCheck(null)
      setLoadError(null)
    } catch (err) {
      setLoadError(err)
    }
  }
  useEffect(() => {
    load(false)
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  const original = saved && !saved.is_default ? saved.policy : ''
  const text = draft ?? ''
  const dirty = saved != null && text !== original
  const diff = useMemo(() => (dirty ? hunks(lineDiff(original, text)) : []), [dirty, original, text])

  const doCheck = () =>
    run(async () => {
      setCheck(await postJSON('/api/security/policy/check', { policy: text }))
    })

  const apply = async (policy) => {
    const ok = await confirm({
      title: policy ? 'Apply this policy?' : 'Remove the policy?',
      body: (
        <>
          <p>
            The node checks the policy, then applies it <strong>on trial</strong>. The Controller confirms it over a new connection; if it can&apos;t, the node puts the previous policy back by
            itself within a minute.
          </p>
          {policy ? <DiffView diff={hunks(lineDiff(original, policy))} /> : <p>Without a policy the module is off: nothing is looked at, and nothing is refused - the decisions in force included.</p>}
        </>
      ),
      action: policy ? 'Apply on trial' : 'Remove the policy',
      danger: !policy,
      wide: true,
    })
    if (!ok) return
    const r = await run(() => putJSON('/api/security/policy', { policy }))
    if (!r) return
    setResult(r)
    if (!r.accepted) {
      setCheck({ accepted: false, errors: r.errors })
      return
    }
    if (r.confirmed) {
      toast(policy ? 'Policy applied, confirmed and saved' : 'Policy removed - the module is off')
      await load(true)
      setCheck(r.warnings?.length ? { accepted: true, applied: true, warnings: r.warnings } : null)
    } else {
      toast('Not confirmed - the node reverts by itself', 'warn')
    }
    onApplied()
  }

  const download = () => {
    const a = document.createElement('a')
    a.href = URL.createObjectURL(new Blob([text], { type: 'application/json' }))
    a.download = 'security-policy.json'
    a.click()
  }
  const importFile = (e) => {
    const f = e.target.files[0]
    if (f)
      f.text().then((t) => {
        setDraft(t)
        setCheck(null)
      })
    e.target.value = ''
  }

  if (loadError) return <ErrorBox error={loadError} />
  if (!saved || draft == null) return <Loading />
  return (
    <div className="stack">
      <ClusterLockNotice domain="security" />
      {result && !result.confirmed && result.accepted && (
        <div className="notice warn">
          <strong>Not confirmed.</strong> {result.error} The node reverts at {dateTime(result.revert_at_unix * 1000)}.
        </div>
      )}
      <Card
        className="data-title"
        title="policy.json"
        icon={FileCode2}
        actions={
          saved.is_default ? (
            <Badge>a starting point - nothing saved yet</Badge>
          ) : dirty ? (
            <Badge tone="warn">{diff.filter((d) => d.op === '+' || d.op === '-').length} changed lines</Badge>
          ) : (
            <Badge tone="ok">matches the saved policy</Badge>
          )
        }
      >
        <p className="small muted" style={{ marginTop: 0 }}>
          One JSON document: the mode (<span className="mono">off</span>, <span className="mono">observe</span>, <span className="mono">block</span>), the addresses never refused, the lists,
          and what the node detects by itself - the{' '}
          <a href={`${DOCS}#the-policy`} target="_blank" rel="noreferrer">
            guide
          </a>{' '}
          has every key. A list source&apos;s credential reads back as <span className="mono">********</span>
          {byCluster ? ': the cluster holds it.' : ': left as it is, the node keeps the saved one.'}
        </p>
        {byCluster && (
          <p className="small muted" style={{ marginTop: 0 }}>
            What this node decides by itself stays its own: its decisions, the fingerprints it refuses, when its lists are fetched. Edit the policy here to check it on this node, then make
            it a version of the cluster.
          </p>
        )}
        <Editor
          label="The security policy, as JSON"
          value={text}
          onChange={(v) => {
            setDraft(v)
            setCheck(null)
          }}
        />
        <div className="row" style={{ marginTop: '0.8rem', flexWrap: 'wrap' }}>
          {canCheck && (
            <button disabled={busy || !text.trim()} onClick={doCheck}>
              <CheckCircle2 size={15} /> Check
            </button>
          )}
          {canApply && (
            <button className="primary" disabled={busy || (!dirty && !saved.is_default) || !text.trim()} onClick={() => apply(text)}>
              <Upload size={15} /> Apply…
            </button>
          )}
          <button
            disabled={busy || !dirty}
            onClick={() => {
              setDraft(original || STARTER)
              setCheck(null)
            }}
          >
            <RotateCcw size={15} /> Revert
          </button>
          <span className="grow" />
          {!saved.is_default && canApply && (
            <button className="danger small" disabled={busy} onClick={() => apply('')}>
              <ShieldOff size={14} /> Remove the policy…
            </button>
          )}
          <label className="button small">
            Import file
            <input type="file" hidden onChange={importFile} />
          </label>
          <button className="small" onClick={download}>
            <Download size={14} /> Download
          </button>
        </div>
        {!canCheck && (
          <p className="small muted" style={{ marginBottom: 0 }}>
            {byCluster ? 'Checking a policy takes the admin role on this node.' : 'Checking and applying a policy takes the admin role on this node.'}
          </p>
        )}
        {check && (
          <div className="stack" style={{ marginTop: '0.8rem', gap: '0.5rem' }}>
            {!check.accepted ? (
              <div className="error-box">{(check.errors?.length ? check.errors : ['refused']).join('\n')}</div>
            ) : (
              !check.applied && <div className="notice">Valid: the node accepts this policy.</div>
            )}
            {check.accepted &&
              (check.warnings || []).map((w) => (
                <div key={w} className="notice warn">
                  <strong>Worth a look.</strong> {w}
                </div>
              ))}
          </div>
        )}
      </Card>
      {dirty && !saved.is_default && (
        <Card title="Changes against the saved policy">
          <DiffView diff={diff} />
        </Card>
      )}
    </div>
  )
}
