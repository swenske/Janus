import { BrickWallShield, CheckCircle2, Download, ExternalLink, FileCode2, History, ListFilter, RotateCcw, Search, ShieldOff, Shuffle, TriangleAlert, Undo2, Upload, X } from 'lucide-react'
import { Fragment, useMemo, useState } from 'react'
import { getJSON, postJSON, putJSON } from '../api.js'
import { dateTime, num } from '../format.js'
import { navigate, usePoll } from '../hooks.jsx'
import { useMay } from '../may.js'
import {
  MATCH_LIMIT,
  MODES,
  MODE_ORDER,
  POLL_MS,
  STARTER,
  VERDICTS,
  canExclude,
  engineState,
  excludedOf,
  filterRequests,
  groupRequests,
  inspectsEverything,
  isEverythingWarning,
  judgedBefore,
  modeOf,
  onErrorText,
  plural,
  rankRules,
  reachedState,
  severityScore,
  shortList,
  summarize,
  verdictText,
  withExcluded,
  withMode,
  withoutExcluded,
} from '../waf.js'
import { DiffView, Editor } from '../../shared/Editor.jsx'
import { hunks, lineDiff } from '../../shared/diff.js'
import { Badge, Card, ErrorBox, Loading, PageHeader, Stat, Tabs, useAction, useConfirm, useToast } from '../../shared/ui.jsx'
import { ClusterLockNotice } from '../components/ClusterLock.jsx'
import Module from './Module.jsx'
import CopyBlock from './security/CopyBlock.jsx'

// Apps › WAF: the waf extension (docs/guide/waf-extension.md) - the
// requests a policy names, judged by the OWASP Core Rule Set before
// HAProxy lets them on. Its state; what the engine matched, by request,
// and its rules by how often they matched - where a policy is tuned in
// detect mode, a rule taken out at a time, before it blocks -; the
// frontends with the lines and the lines themselves; the policy.

// Its page on the docs site, by the file's permalink.
const DOCS = 'https://janus.sw-servers.net/docs/guide/waf-extension.md'

const BASE = '/apps/waf'
const APPLY = 'HAProxyService/WAFApplyPolicy'

const TABS = [
  { id: 'matches', label: 'Matches', icon: History },
  { id: 'frontends', label: 'Frontends', icon: Shuffle },
  { id: 'policy', label: 'Policy', icon: FileCode2 },
]

// Asked every 5 s, not at the page's pace (waf.js).
const EVERY = POLL_MS

export default function Waf({ route }) {
  const may = useMay()
  const status = usePoll('/api/haproxy/waf/status', { every: EVERY })
  const st = status.data
  const there = !!st && st.state !== 'not_enabled'
  const tab = TABS.find((t) => t.id === route.split('?')[0].split('/')[3]) || TABS[0]
  // The saved policy: what the page's own changes start from, and what
  // says which rules are taken out. Small, and read from a file.
  const policy = usePoll('/api/haproxy/waf/policy', { every: EVERY, enabled: there && may('HAProxyService/WAFGetPolicy') })
  const saved = policy.data
  // What the engine matched is an operator's on the node, as a service's
  // log is: what clients sent is in it.
  const mayLogs = may('HAProxyService/WAFMatches')
  const matches = usePoll(`/api/haproxy/waf/matches?limit=${MATCH_LIMIT}`, { every: EVERY, enabled: there && mayLogs && tab.id === 'matches' })
  const requests = useMemo(() => groupRequests(matches.data?.matches), [matches.data])
  // The policy's draft outlives a look at another tab; null follows the
  // saved one.
  const [draft, setDraft] = useState(null)
  // What the node said of the last change made from here, when it
  // refused it.
  const [refusal, setRefusal] = useState(null)
  const change = useChange({
    onRefused: setRefusal,
    onChanged: () => {
      setRefusal(null)
      status.reload()
      policy.reload()
      matches.reload()
    },
  })

  // Opened by hand on a node without the extension - its entry isn't
  // listed there.
  if (st?.state === 'not_enabled' || (status.error && /isn't in this node's image/.test(String(status.error.message)))) return <Module module="waf" state={{ state: 'not_enabled' }} />

  const canApply = may(APPLY)
  const setMode = (mode) => change.mode(mode, { st, requests: matches.data ? requests : null })
  return (
    <>
      <PageHeader
        title="WAF"
        subtitle="The requests you choose, judged by the OWASP Core Rule Set before HAProxy lets them on to your servers - SQL injection, cross-site scripting, path traversal, known scanners"
        actions={
          <a className="button small" href={DOCS} target="_blank" rel="noreferrer">
            WAF guide <ExternalLink size={12} />
          </a>
        }
      />
      {status.error && <ErrorBox error={status.error} />}
      <div className="stack">
        <ClusterLockNotice domain="waf" />
        <State st={st} saved={saved} canApply={canApply} busy={change.busy} setMode={setMode} />
        {refusal && (
          <div className="error-box" role="alert">
            <div className="spread">
              <strong>{refusal.title}</strong>
              <button className="small ghost" aria-label="Dismiss" onClick={() => setRefusal(null)}>
                <X size={14} />
              </button>
            </div>
            {refusal.errors.join('\n')}
          </div>
        )}
        <div>
          <Tabs tabs={TABS} active={tab.id} onChange={(id) => navigate(id === 'matches' ? BASE : `${BASE}/${id}`)} />
          {!st ? null : tab.id === 'matches' ? (
            <Matches st={st} saved={saved} mayLogs={mayLogs} poll={matches} requests={requests} canApply={canApply} change={change} setMode={setMode} />
          ) : tab.id === 'frontends' ? (
            <Frontends st={st} />
          ) : (
            <Policy poll={policy} draft={draft} setDraft={setDraft} change={change} />
          )}
        </div>
      </div>
    </>
  )
}

// useChange is how the page changes the policy, whatever asks - the
// editor, the mode's switch, a rule taken out: the node checks the new
// document first, a confirmation shows what it says of it and what
// changes, then it is applied. A WAF policy can't cut the node's API
// off: no trial, no confirmation over a new connection.
function useChange({ onRefused, onChanged }) {
  const [busy, run] = useAction()
  const confirm = useConfirm()
  const toast = useToast()

  // apply: next is the new document ("" removes the policy), from the
  // saved one it was made of. Resolves to what the node answered once
  // applied, { refused } - its complaints - when it refused, null when
  // nothing was done.
  const apply = ({ next, from, title, body, action, danger, done }) =>
    run(async () => {
      let warnings = []
      if (next) {
        const check = await postJSON('/api/haproxy/waf/policy/check', { policy: next })
        if (!check.accepted) return { refused: check.errors?.length ? check.errors : ['refused'] }
        warnings = check.warnings || []
      }
      const ok = await confirm({
        title,
        body: (
          <>
            {body}
            <Warnings warnings={warnings} />
            {next && from != null && next !== from && <DiffView diff={hunks(lineDiff(from, next))} />}
          </>
        ),
        action,
        danger,
        wide: !!next,
      })
      if (!ok) return null
      const r = await putJSON('/api/haproxy/waf/policy', { policy: next })
      if (!r.accepted) return { refused: r.errors?.length ? r.errors : ['refused'] }
      toast(done)
      onChanged()
      return r
    }).then((r) => r || null)

  // The saved policy as the node has it now: what a quick change starts
  // from - never the editor's draft, never an answer some seconds old.
  const fresh = async () => {
    const r = await getJSON('/api/haproxy/waf/policy')
    return r.is_default ? null : r.policy
  }

  const quick = async (make, opts) => {
    let from
    try {
      from = await fresh()
    } catch (err) {
      toast(err, 'danger')
      return null
    }
    if (from == null) {
      toast('No policy is saved - write one under Policy first', 'warn')
      return null
    }
    const o = opts(from)
    const { text, error } = make(from)
    if (error) {
      onRefused({ title: 'The saved policy can’t be changed from here: nothing changed.', errors: [`${error} - edit it under Policy.`] })
      return null
    }
    if (text === from) {
      toast('The saved policy says that already', 'warn')
      onChanged()
      return null
    }
    // A quick change has no editor to say the refusal under: it stays on
    // the page, above the tabs.
    const r = await apply({ next: text, from, ...o })
    if (r?.refused) onRefused({ title: `The node refused ${o.what}: nothing changed.`, errors: r.refused })
    return r
  }

  return {
    busy,
    apply,
    // mode: the saved policy with another mode.
    mode: (mode, { st, requests }) =>
      quick(
        (from) => withMode(from, mode),
        (from) => {
          const was = modeOf(from)
          const reload = mode === 'off' || was === 'off' ? 'HAProxy is reloaded with it.' : 'The engine reads the change in place: HAProxy isn’t reloaded.'
          const would = requests ? requests.filter((r) => r.verdict === 'would').length : 0
          // Those the policy as it is now judged: a rule taken out since
          // no longer adds to a request's score.
          const before = requests ? judgedBefore(requests, st?.policy_changed_unix).filter((r) => r.verdict === 'would').length : 0
          if (mode === 'block')
            return {
              what: 'the switch to block',
              title: 'Switch to block?',
              body: (
                <>
                  <p>
                    <strong>Requests will be refused.</strong> From now on, on the frontends with the WAF&apos;s lines, a request the engine refuses gets a 403: one whose score reaches the
                    policy&apos;s threshold{st?.inspected ? `, among ${st.inspected === 'every request' ? 'every request' : st.inspected}` : ''}.
                  </p>
                  {requests && (
                    <p>
                      {would > 0 ? (
                        <>
                          Among the last requests the engine matched, <strong>{plural(would, 'would have been refused', 'would have been refused')}</strong>
                          {before > 0 && ` - ${before} of them judged before the policy last changed, by rules it may have taken out since`}. If some were your application&apos;s own, take their
                          rules out first: they are refused from now on.
                        </>
                      ) : (
                        'Among the last requests the engine matched, none reached the threshold in detect mode.'
                      )}
                    </p>
                  )}
                  <p className="small muted">{reload} Going back to detect is the same switch.</p>
                </>
              ),
              action: 'Switch to block',
              danger: true,
              done: 'The WAF blocks: a request the engine refuses gets a 403',
            }
          if (mode === 'detect')
            return {
              what: 'the switch to detect',
              title: 'Switch to detect?',
              body: (
                <>
                  <p>
                    <strong>Nothing is refused{was === 'block' ? ' any more' : ''}.</strong> The requests the policy names are judged, and what the engine finds is logged - under Matches here.
                  </p>
                  <p className="small muted">{reload}</p>
                </>
              ),
              action: 'Switch to detect',
              done: 'The WAF detects: nothing is refused',
            }
          return {
            what: 'turning the WAF off',
            title: 'Turn the WAF off?',
            body: (
              <>
                <p>
                  <strong>Nothing is inspected any more</strong>, and nothing is refused: no request is sent to the engine, which stops. The policy is kept, for when the mode is detect or block
                  again.
                </p>
                <p className="small muted">{reload}</p>
              </>
            ),
            action: 'Turn it off',
            danger: true,
            done: 'The WAF is off - the policy is kept',
          }
        },
      ),
    // takeOut: the saved policy with one more rule in exclude.
    takeOut: (rule) =>
      quick(
        (from) => withExcluded(from, rule.rule),
        () => ({
          what: `taking rule ${rule.rule} out`,
          title: `Take rule ${rule.rule} out?`,
          body: (
            <>
              <p>
                <span className="mono">{rule.rule}</span> - {rule.message}
              </p>
              <p>
                <strong>It is taken out for every request the policy inspects</strong>, on every path - not only for the requests it matched here: what it looks for is no longer found
                anywhere.
              </p>
              <p className="small muted">
                It matched {plural(rule.matches, 'time')}, on {plural(rule.requests, 'request')} among those shown. Its number goes into the policy&apos;s <span className="mono">exclude</span>:
                putting it back is one click here. The engine reads the change in place: HAProxy isn&apos;t reloaded.
              </p>
            </>
          ),
          action: 'Take it out',
          danger: true,
          done: `Rule ${rule.rule} is taken out - the next request isn't judged by it`,
        }),
      ),
    // putBack: the saved policy without the rule in exclude.
    putBack: (rule) =>
      quick(
        (from) => withoutExcluded(from, rule),
        () => ({
          what: `putting rule ${rule} back`,
          title: `Put rule ${rule} back?`,
          body: (
            <p>
              It judges the requests the policy inspects again: what it finds adds to their score - and, in block mode, to what refuses them. The engine reads the change in place.
            </p>
          ),
          action: 'Put it back',
          done: `Rule ${rule} judges requests again`,
        }),
      ),
  }
}

// Warnings are what the node says is worth a look in a policy it accepts,
// in its words: the one for a policy that has every request inspected
// first, and marked.
function Warnings({ warnings }) {
  const sorted = [...(warnings || [])].sort((a, b) => Number(isEverythingWarning(b)) - Number(isEverythingWarning(a)))
  return sorted.map((w) =>
    isEverythingWarning(w) ? (
      <div key={w} className="notice warn waf-cost" role="note">
        <TriangleAlert size={18} aria-hidden="true" />
        <div>
          <strong>Mind what it costs.</strong> {w}.
        </div>
      </div>
    ) : (
      <div key={w} className="notice warn">
        <strong>Worth a look.</strong> {w}
      </div>
    ),
  )
}

function State({ st, saved, canApply, busy, setMode }) {
  if (!st)
    return (
      <Card title="State" icon={BrickWallShield} actions={<Badge>…</Badge>}>
        <Loading />
      </Card>
    )
  const mode = MODES[st.mode] || MODES.off
  const engine = engineState(st)
  const reached = reachedState(st)
  const protectedCount = st.protected_frontends.length
  const excluded = saved && !saved.is_default ? excludedOf(saved.policy) : []
  const everything = st.configured && saved && !saved.is_default && inspectsEverything(saved.policy)
  return (
    <Card
      title="State"
      icon={BrickWallShield}
      actions={
        <>
          <Badge tone={engine.tone} dot={st.state === 'running'}>
            {engine.label}
          </Badge>
          <Badge tone={mode.tone} dot={st.mode !== 'off'}>
            {mode.pill}
          </Badge>
        </>
      }
    >
      <div className="stack" style={{ gap: '0.7rem' }}>
        {engine.down && (
          <div className="notice danger" role="alert">
            <strong>The engine doesn&apos;t run</strong> ({engine.said}){reached.down ? ', and HAProxy doesn’t reach it' : ''}: {engine.then}. Start it under{' '}
            <a href="#/system/services">System › Services</a>; its last lines are in <a href="#/logs">Service logs</a>.
          </div>
        )}
        {!engine.down && reached.down && (
          <div className="notice danger" role="alert">
            <strong>HAProxy doesn&apos;t reach the engine</strong>: {st.on_error === 'deny' ? 'an inspected request is refused with a 503' : 'the inspected requests go on, uninspected'}.
          </div>
        )}
        {st.unjudged_requests > 0 && (
          <div className="notice warn" role="note">
            <strong>
              {plural(st.unjudged_requests, 'inspected request')} {st.unjudged_requests === 1 ? 'wasn’t' : 'weren’t'} judged in time
            </strong>{' '}
            since the node started - the engine was down, or given more than it can judge: {st.on_error === 'deny' ? 'they got a 503' : 'they went on, uninspected'} (
            <span className="mono">on_error: {st.on_error || 'pass'}</span>).{' '}
            {st.on_error !== 'deny' && 'With pass, a client that floods an inspected path gets its requests through: name fewer paths, or refuse what isn’t judged (deny).'}
          </div>
        )}
        {st.outdated_frontends?.length > 0 && (
          <div className="notice warn">
            <strong>
              {st.outdated_frontends.join(', ')} {st.outdated_frontends.length === 1 ? 'has' : 'have'} the lines of an earlier release
            </strong>
            : protected, and in no count - what is refused there and what the engine doesn&apos;t judge isn&apos;t shown. Take the lines again, under{' '}
            <a href={`#${BASE}/frontends`}>Frontends</a>.
          </div>
        )}
        {st.mode !== 'off' && protectedCount === 0 && (
          <div className="notice warn">
            <strong>No frontend has the WAF&apos;s lines: nothing is inspected</strong> until one does - they are under <a href={`#${BASE}/frontends`}>Frontends</a>.
          </div>
        )}
        {everything && protectedCount > 0 && (
          <div className="notice warn waf-cost">
            <TriangleAlert size={18} aria-hidden="true" />
            <div>
              <strong>Every request is inspected.</strong> Judging one costs milliseconds of processor - a few hundred requests a second for each core of the node, where HAProxy alone
              serves tens of thousands. Name the paths worth it under <a href={`#${BASE}/policy`}>Policy</a> (<span className="mono">inspect.paths</span>).
            </div>
          </div>
        )}
        {st.configured ? (
          <div className="row waf-mode">
            {canApply ? (
              <div className="segmented" role="group" aria-label="Mode">
                {MODE_ORDER.map((id) => (
                  <button key={id} type="button" className={st.mode === id ? 'active' : ''} aria-pressed={st.mode === id} disabled={busy} onClick={() => st.mode !== id && setMode(id)}>
                    {MODES[id].label}
                  </button>
                ))}
              </div>
            ) : (
              <strong>{mode.label}</strong>
            )}
            <span className="small">{mode.text}</span>
          </div>
        ) : (
          <span className="small">
            <strong>No policy is saved: nothing is inspected.</strong> Write one under <a href={`#${BASE}/policy`}>Policy</a> - it starts in detect mode, where nothing is refused.
          </span>
        )}
        <dl className="kv">
          <dt>Engine</dt>
          <dd>
            {engine.text}
            {st.engine_version && (
              <>
                {' · '}
                <span className="mono">coraza-spoa {st.engine_version}</span>
              </>
            )}
          </dd>
          <dt>Rule set</dt>
          <dd>{st.rules_version ? <span className="mono">OWASP Core Rule Set {st.rules_version}</span> : '–'}</dd>
          <dt>HAProxy reaches it</dt>
          <dd>{reached.tone ? <Badge tone={reached.tone}>{reached.text}</Badge> : <span className="muted">{reached.text}</span>}</dd>
          <dt>Inspected</dt>
          <dd>{st.inspected || <span className="muted">nothing</span>}</dd>
          <dt>If the engine doesn&apos;t answer</dt>
          <dd>{st.configured ? onErrorText(st.on_error) : <span className="muted">–</span>}</dd>
          <dt>Not judged in time</dt>
          <dd>{st.unjudged_requests > 0 ? <Badge tone="warn">{plural(st.unjudged_requests, 'request')}</Badge> : <span className="muted">none since the node started</span>}</dd>
          <dt>Frontends</dt>
          <dd>
            <a href={`#${BASE}/frontends`}>
              {protectedCount} with the lines{st.unprotected_frontends.length ? `, ${plural(st.unprotected_frontends.length, 'HTTP frontend')} without` : ''}
            </a>
          </dd>
          {excluded.length > 0 && (
            <>
              <dt>Rules taken out</dt>
              <dd className="mono">{shortList(excluded)}</dd>
            </>
          )}
        </dl>
        <span className="small muted">
          <span className="mono">off</span>: nothing is sent to the engine · <span className="mono">detect</span>: judged and logged, never refused - where a policy starts ·{' '}
          <span className="mono">block</span>: a request the engine refuses gets a 403.
        </span>
      </div>
    </Card>
  )
}

// How many requests, and how many rules, show before "Show more".
const REQUESTS_PAGE = 25
const RULES_PAGE = 8

function Matches({ st, saved, mayLogs, poll, requests, canApply, change, setMode }) {
  const [filter, setFilter] = useState('')
  const [shown, setShown] = useState(REQUESTS_PAGE)
  const [allRules, setAllRules] = useState(false)
  const rules = useMemo(() => rankRules(poll.data?.matches), [poll.data])
  const excluded = useMemo(() => (saved && !saved.is_default ? excludedOf(saved.policy) : []), [saved])
  const filtered = useMemo(() => filterRequests(requests, filter), [requests, filter])
  const sum = useMemo(() => summarize(requests), [requests])
  // The requests another policy judged: the one before the last change.
  const changed = st.policy_changed_unix || 0
  const earlier = useMemo(() => new Set(judgedBefore(requests, changed).map((r) => r.id)), [requests, changed])

  if (!mayLogs)
    return (
      <Card title="What the engine matched" icon={History}>
        <p className="small muted" style={{ margin: 0 }}>
          What the engine matched takes the operator role on this node, as reading a service&apos;s log does: what clients sent is in it. The state above, the frontends and the policy are
          a reader&apos;s.
        </p>
      </Card>
    )

  const unseen = excluded.filter((n) => !rules.some((r) => r.rule === n))
  // Requests went on, or got a 503, without the engine's verdict: what it
  // logged of them came too late to be a refusal.
  const late = st.unjudged_requests > 0
  const pick = (text) => {
    setFilter(text)
    setShown(REQUESTS_PAGE)
    document.getElementById('waf-requests')?.scrollIntoView({ block: 'nearest' })
  }
  return (
    <div className="stack">
      {!st.configured ? (
        <div className="notice">
          <strong>No policy: nothing is inspected.</strong> Write one under <a href={`#${BASE}/policy`}>Policy</a>. It starts in detect mode: what the engine finds shows here, and nothing is
          refused.
        </div>
      ) : st.mode === 'detect' ? (
        <div className="notice row waf-flow">
          <div>
            <strong>Detect mode: nothing is refused.</strong> Every request below went on to your servers. Those marked <em>would be refused</em> are what block mode answers with a 403: where
            one is your application&apos;s own, take the rule that matched it out. Once only attacks are left, switch to block.
          </div>
          {canApply && (
            <button className="small" disabled={change.busy} onClick={() => setMode('block')}>
              Switch to block…
            </button>
          )}
        </div>
      ) : st.mode === 'block' ? (
        <div className={`notice row waf-flow${late ? ' warn' : ''}`}>
          <div>
            {late ? (
              <>
                <strong>Block mode: a request marked <em>refused</em> was refused by the engine.</strong> It got its 403 only where the verdict came in time:{' '}
                {plural(st.unjudged_requests, 'inspected request')} got none since the node started, and {st.on_error === 'deny' ? 'got a 503' : 'went on'}. The engine logs what it finds
                whether HAProxy still waited for it or not.{' '}
              </>
            ) : (
              <>
                <strong>Block mode: a request marked <em>refused</em> got a 403.</strong>{' '}
              </>
            )}
            One of your application&apos;s own among them? Take the rule that matched it out - or go back to detect while you look: nothing is refused there.
          </div>
          {canApply && (
            <button className="small" disabled={change.busy} onClick={() => setMode('detect')}>
              Back to detect…
            </button>
          )}
        </div>
      ) : (
        <div className="notice">
          <strong>The mode is off: nothing is inspected.</strong> What is below is what the engine matched before.
        </div>
      )}
      {poll.error && <ErrorBox error={poll.error} />}
      <div className="grid grid-4">
        <Stat label="Requests with a match" value={poll.data ? num(sum.requests) : '–'} sub="among the engine's last matches" />
        <Stat label="Refused" value={poll.data ? num(sum.refused) : '–'} sub="by the engine, among those shown" tone={sum.refused ? 'danger' : undefined} />
        <Stat label="Would be refused" value={poll.data ? num(sum.would) : '–'} sub="went on, in detect mode" tone={sum.would ? 'warn' : undefined} />
        <Stat label="Rules that matched" value={poll.data ? num(rules.length) : '–'} sub={excluded.length ? `${plural(excluded.length, 'rule')} taken out by the policy` : 'none taken out by the policy'} />
      </div>
      <Card title="Rules, by how often they matched" icon={ListFilter}>
        <p className="small muted" style={{ marginTop: 0 }}>
          The rules that found something in the requests below, the one that matched most first. One that keeps matching what your application legitimately does is one to take out:{' '}
          <strong>out for every request the policy inspects</strong>, not for one path. Look at its requests first.
        </p>
        {!poll.data && !poll.error ? (
          <Loading />
        ) : rules.length === 0 ? (
          <div className="empty">No rule has matched since the node started.</div>
        ) : (
          <>
            <div className="table-wrap">
              <table className="waf-rules-table">
                <thead>
                  <tr>
                    <th>Rule</th>
                    <th>What it found</th>
                    <th className="num">Matches</th>
                    <th className="num">Requests</th>
                    <th>Last</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {(allRules ? rules : rules.slice(0, RULES_PAGE)).map((r) => {
                    const out = excluded.includes(r.rule)
                    return (
                      <tr key={r.rule}>
                        <td className="mono">{r.rule}</td>
                        <td>
                          {r.message || <span className="muted">no message</span>}
                          <div className="small muted">
                            {r.kind === 'own'
                              ? 'a rule of the policy’s own'
                              : r.kind === 'engine'
                                ? 'a check of the engine’s own settings'
                                : severityScore(r.severity)
                                  ? `${r.severity}: adds ${severityScore(r.severity)} to a request's score`
                                  : 'adds nothing to a request’s score'}
                            {r.over > 0 && ` · ${plural(r.over, 'request')} over the threshold`}
                          </div>
                        </td>
                        <td className="num mono">{num(r.matches)}</td>
                        <td className="num">
                          <button className="small ghost mono" title={`Show the requests rule ${r.rule} matched`} aria-label={`${plural(r.requests, 'request')}: show them`} onClick={() => pick(String(r.rule))}>
                            {num(r.requests)} <Search size={12} />
                          </button>
                        </td>
                        <td className="nowrap small">{dateTime(r.last_unix * 1000)}</td>
                        <td style={{ textAlign: 'right' }} className="nowrap">
                          {out ? (
                            <>
                              <Badge>taken out</Badge>{' '}
                              {canApply && (
                                <button className="small" disabled={change.busy} onClick={() => change.putBack(r.rule)}>
                                  <Undo2 size={13} /> Put it back…
                                </button>
                              )}
                            </>
                          ) : !canExclude(r) ? (
                            <span className="small muted" title="The policy's exclude takes out the rule set's rules. One of its own directives is changed where it is written: under Policy.">
                              edited under Policy
                            </span>
                          ) : (
                            canApply && (
                              <button className="small" disabled={change.busy} onClick={() => change.takeOut(r)}>
                                <ShieldOff size={13} /> Take this rule out…
                              </button>
                            )
                          )}
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
            {rules.length > RULES_PAGE && (
              <button className="small" style={{ marginTop: '0.6rem' }} onClick={() => setAllRules(!allRules)}>
                {allRules ? `Show the first ${RULES_PAGE}` : `Show all ${rules.length} rules`}
              </button>
            )}
          </>
        )}
        {unseen.length > 0 && (
          <p className="small muted" style={{ marginBottom: 0 }}>
            Taken out by the policy, and so never matching: <span className="mono">{shortList(unseen)}</span> - its <span className="mono">exclude</span>, under{' '}
            <a href={`#${BASE}/policy`}>Policy</a>.
          </p>
        )}
      </Card>
      <Card
        title="Requests"
        icon={History}
        actions={
          <span id="waf-requests" className="muted small">
            {filter ? `${filtered.length} of ${requests.length}` : requests.length} {requests.length === 1 ? 'request' : 'requests'}
          </span>
        }
      >
        <p className="small muted" style={{ marginTop: 0 }}>
          What the engine matched since the node started, a request at a time, newest first: who asked, what, the rules that found something, and what became of it.
          {poll.data?.more && ' Older matches are in the engine’s log (Service logs, or wherever the node’s logs are forwarded).'}
          {earlier.size > 0 && ` ${plural(earlier.size, 'request')} here ${earlier.size === 1 ? 'was' : 'were'} judged before the policy last changed: a line marks where.`}
        </p>
        <div className="row" style={{ marginBottom: '0.6rem' }}>
          <label className="search">
            <Search size={14} />
            <input
              placeholder="Filter…"
              aria-label="Filter the requests: an address, a path, a rule's number, a word"
              value={filter}
              onChange={(e) => {
                setFilter(e.target.value)
                setShown(REQUESTS_PAGE)
              }}
            />
          </label>
          {filter && (
            <button className="small ghost" onClick={() => setFilter('')}>
              <X size={13} /> Clear
            </button>
          )}
        </div>
        {!poll.data && !poll.error ? (
          <Loading />
        ) : requests.length === 0 ? (
          <div className="empty">
            {st.mode === 'off' ? 'Nothing matched since the node started.' : 'Nothing matched since the node started: no request the policy names tripped a rule yet.'}
          </div>
        ) : filtered.length === 0 ? (
          <div className="empty">No request matches “{filter}”.</div>
        ) : (
          <>
            <ul className="waf-requests">
              {filtered.slice(0, shown).map((r, i, list) => (
                <Fragment key={r.id}>
                  {earlier.has(r.id) && (i === 0 || !earlier.has(list[i - 1].id)) && (
                    <li className="waf-changed small muted">
                      The policy changed here ({dateTime(changed * 1000)}): what is below was judged by the one before.
                    </li>
                  )}
                  <Request request={r} />
                </Fragment>
              ))}
            </ul>
            {filtered.length > shown && (
              <button className="small" style={{ marginTop: '0.6rem' }} onClick={() => setShown(shown + REQUESTS_PAGE)}>
                Show {Math.min(REQUESTS_PAGE, filtered.length - shown)} more
              </button>
            )}
          </>
        )}
      </Card>
    </div>
  )
}

// A long query string or matched value is cut where it shows; whole in
// its tooltip.
const clip = (s, n) => (s.length > n ? `${s.slice(0, n)}…` : s)

function Request({ request: r }) {
  const v = VERDICTS[r.verdict] || VERDICTS.other
  return (
    <li className="waf-request">
      <div className="waf-request-head">
        <span className="small muted nowrap">{dateTime(r.at_unix * 1000)}</span>
        <span className="mono">{r.client}</span>
        <span className="mono waf-uri" title={r.uri}>
          {r.path}
          {r.query && <span className="muted">?{clip(r.query, 80)}</span>}
        </span>
        <span className="grow" />
        <span title={v.title}>
          <Badge tone={v.tone}>{verdictText(r)}</Badge>
        </span>
      </div>
      {r.rules.length > 0 && (
        <ul className="waf-request-rules">
          {r.rules.map((x, i) => (
            <li key={`${x.rule} ${i}`}>
              <span className="mono">{x.rule}</span>
              <span>
                {x.message || <span className="muted">no message</span>}
                {x.severity && <span className="small muted"> · {x.severity}</span>}
                {x.kind === 'own' && <span className="small muted"> · the policy&apos;s own</span>}
                {x.data && (
                  <span className="small muted mono waf-data" title={x.data}>
                    {clip(x.data, 160)}
                  </span>
                )}
              </span>
            </li>
          ))}
        </ul>
      )}
      {r.verdict === 'under' && r.threshold != null && r.score != null && (
        <div className="small muted">
          Score {r.score}, under the threshold of {r.threshold}: it went on.
        </div>
      )}
    </li>
  )
}

function Frontends({ st }) {
  const withLines = st.protected_frontends
  const without = st.unprotected_frontends
  const outdated = st.outdated_frontends || []
  return (
    <div className="stack">
      <Card title="HAProxy's frontends" icon={Shuffle}>
        <p className="small muted" style={{ marginTop: 0 }}>
          A frontend with the lines below hands the requests the policy names to the engine, and waits for its verdict before they go on. One without them is never inspected, whatever the
          policy says.
        </p>
        {withLines.length + without.length === 0 ? (
          <span className="muted small">HAProxy&apos;s configuration has no HTTP frontend.</span>
        ) : (
          <dl className="kv">
            <dt>With the lines</dt>
            <dd>
              {withLines.length ? (
                <>
                  <span className="chips">
                    {withLines.map((f) => (
                      <Badge key={f} tone={outdated.includes(f) ? 'warn' : 'ok'}>
                        {f}
                        {outdated.includes(f) && ' · earlier lines'}
                      </Badge>
                    ))}
                  </span>
                  {outdated.length > 0 && (
                    <div className="small muted" style={{ marginTop: '0.35rem' }}>
                      A frontend with an earlier release&apos;s lines is protected, and counts nothing: take the lines below again.
                    </div>
                  )}
                </>
              ) : (
                <span className="muted">none - nothing is inspected</span>
              )}
            </dd>
            <dt>HTTP, without them</dt>
            <dd>
              {without.length ? (
                <>
                  <span className="chips">
                    {without.map((f) => (
                      <Badge key={f} tone="warn">
                        {f}
                      </Badge>
                    ))}
                  </span>
                  <div className="small muted" style={{ marginTop: '0.35rem' }}>
                    Nothing these frontends serve is inspected.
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
          In each frontend to protect, in <a href="#/haproxy/config">HAProxy&apos;s configuration</a>, as they read on this node. They have HAProxy keep a request until its body is there,
          send the ones the policy names to the engine, and refuse what the engine refuses (403) - or, when the policy says <span className="mono">on_error: deny</span>, what it couldn&apos;t
          judge (503). They are the same whatever the policy says: the file the filter names and the backend that reaches the engine are the node&apos;s own.
        </p>
        {st.frontend_lines ? <CopyBlock label="A frontend's lines" text={st.frontend_lines} /> : <span className="muted small">The node didn&apos;t give them.</span>}
        <p className="small muted" style={{ marginBottom: 0 }}>
          A request is judged before the frontend&apos;s own <span className="mono">http-request</span> rules run. With the security extension in the image too, one more line counts what
          the engine holds against a request against its client - the{' '}
          <a href={`${DOCS}#with-the-security-extension`} target="_blank" rel="noreferrer">
            guide
          </a>{' '}
          has it.
        </p>
      </Card>
    </div>
  )
}

function Policy({ poll, draft, setDraft, change }) {
  const saved = poll.data
  const [check, setCheck] = useState(null)
  const [busy, run] = useAction()
  const may = useMay()
  const canApply = may(APPLY)
  // Check is the apply RPC's validate-only call: kept while read-only,
  // and on a member whose cluster manages the policy.
  const canCheck = may(APPLY, 'validate-locked')

  if (!may('HAProxyService/WAFGetPolicy'))
    return (
      <Card className="data-title" title="policy.json" icon={FileCode2}>
        <p className="small muted" style={{ margin: 0 }}>
          Reading the policy takes HAProxy&apos;s domain on this node.
        </p>
      </Card>
    )
  if (poll.error && !saved) return <ErrorBox error={poll.error} />
  if (!saved) return <Loading />

  const original = saved.is_default ? '' : saved.policy
  const text = draft ?? (saved.is_default ? STARTER : saved.policy)
  const dirty = text !== original
  const diff = dirty && !saved.is_default ? hunks(lineDiff(original, text)) : []
  const edit = (v) => {
    // Typed back to the saved policy: the draft follows it again.
    setDraft(v === original && !saved.is_default ? null : v)
    setCheck(null)
  }

  const doCheck = () =>
    run(async () => {
      setCheck(await postJSON('/api/haproxy/waf/policy/check', { policy: text }))
    })

  const apply = async (next) => {
    setCheck(null)
    const toBlock = next && modeOf(next) === 'block' && (saved.is_default || modeOf(original) !== 'block')
    const r = await change.apply({
      next,
      from: original,
      title: next ? 'Apply this policy?' : 'Remove the policy?',
      body: next ? (
        <>
          <p>
            The node checked it. It is saved, given to the engine, and to HAProxy - reloaded only when what it reads of the policy changed: what is inspected, the mode going to or from off,{' '}
            <span className="mono">on_error</span>.
          </p>
          {toBlock && (
            <p>
              <strong>Requests will be refused.</strong> Its mode is block: a request the engine refuses gets a 403.
            </p>
          )}
        </>
      ) : (
        <p>
          <strong>Without a policy nothing is inspected</strong>, and nothing is refused: the engine stops, and HAProxy is reloaded. The frontends&apos; lines stay where they are, and do
          nothing.
        </p>
      ),
      action: next ? 'Apply' : 'Remove the policy',
      danger: !next || !!toBlock,
      done: next ? 'Policy applied and saved' : 'Policy removed - nothing is inspected',
    })
    if (!r) return
    if (r.refused) {
      setCheck({ accepted: false, errors: r.refused })
      return
    }
    setDraft(null)
    setCheck(r.warnings?.length ? { accepted: true, applied: true, warnings: r.warnings } : null)
  }

  const download = () => {
    const a = document.createElement('a')
    a.href = URL.createObjectURL(new Blob([text], { type: 'application/json' }))
    a.download = 'waf-policy.json'
    a.click()
  }
  const importFile = (e) => {
    const f = e.target.files[0]
    if (f) f.text().then(edit)
    e.target.value = ''
  }

  const working = busy || change.busy
  return (
    <div className="stack">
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
          One JSON document: the mode (<span className="mono">off</span>, <span className="mono">detect</span>, <span className="mono">block</span>), what is inspected (
          <span className="mono">inspect.paths</span>, <span className="mono">inspect.methods</span>), how strictly (<span className="mono">paranoia</span>,{' '}
          <span className="mono">threshold</span>), what an inspected request gets when the engine doesn&apos;t answer (<span className="mono">on_error</span>), the rules taken out (
          <span className="mono">exclude</span>) and rules of your own (<span className="mono">directives</span>) - the{' '}
          <a href={`${DOCS}#the-policy`} target="_blank" rel="noreferrer">
            guide
          </a>{' '}
          has every key. {saved.is_default && 'This one detects on two paths: name your own - a sign-in form, an administration area, an API that takes what users type.'}
        </p>
        <Editor label="The WAF policy, as JSON" value={text} onChange={edit} />
        <div className="row" style={{ marginTop: '0.8rem', flexWrap: 'wrap' }}>
          {canCheck && (
            <button disabled={working || !text.trim()} onClick={doCheck}>
              <CheckCircle2 size={15} /> Check
            </button>
          )}
          {canApply && (
            <button className="primary" disabled={working || !dirty || !text.trim()} onClick={() => apply(text)}>
              <Upload size={15} /> Apply…
            </button>
          )}
          <button
            disabled={working || draft == null}
            onClick={() => {
              setDraft(null)
              setCheck(null)
            }}
          >
            <RotateCcw size={15} /> Revert
          </button>
          <span className="grow" />
          {!saved.is_default && canApply && (
            <button className="danger small" disabled={working} onClick={() => apply('')}>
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
            Checking and applying a policy takes the operator role on this node.
          </p>
        )}
        {check && (
          <div className="stack" style={{ marginTop: '0.8rem', gap: '0.5rem' }}>
            {!check.accepted ? (
              <div className="error-box" role="alert">
                {(check.errors?.length ? check.errors : ['refused']).join('\n')}
              </div>
            ) : (
              !check.applied && <div className="notice">Valid: the node and its engine accept this policy.</div>
            )}
            {check.accepted && <Warnings warnings={check.warnings} />}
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
