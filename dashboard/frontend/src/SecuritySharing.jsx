import { ArrowUpRight, ExternalLink, ShieldAlert } from 'lucide-react'
import { useCallback, useEffect, useRef, useState } from 'react'
import { call, postJSON } from './call.js'
import { useAct, useCan } from './me.jsx'
import { MAX_PER_HOUR, counts, dirty as isDirty, draftOf, lendChoices, perHourError, settingsOf, whatIsShared } from './securitySharing.js'
import { carryEditing } from './shared/editing.js'
import { Badge, Card, ErrorBox, useAction, useToast } from './shared/ui.jsx'
import { fmtTime } from './shared/units.js'

// The Nodes page's card for the blocks the nodes' security extension
// makes, passed on across the fleet (dashboard/backend/security_share.go,
// internal/secshare; docs/guide/security-extension.md "Across a fleet").
// Every account with a role over everything sees what is shared and what
// each node gives and holds - an operator's block on one node becomes
// every node's -; an admin sets it.

const DOCS = 'https://janus.sw-servers.net/docs/guide/security-extension.md#across-a-fleet'

// Asked every 5 s: the Controller answers from what its last round saw,
// no node is asked for it.
const EVERY = 5000

function openNode(id) {
  window.open(carryEditing(`/nodes/${id}/#/apps/security`), '_blank', 'noopener')
}

// focus: opened by its own address (#/security-sharing) - the card
// scrolls into view once it has something to show.
export default function SecuritySharing({ focus }) {
  const admin = useCan()('admin')
  // An admin's, and not while the page is read-only (#527): the settings
  // are then shown as they are, greyed.
  const edit = useAct()('admin')
  const toast = useToast()
  const ref = useRef(null)
  const [view, setView] = useState(null)
  const [draft, setDraft] = useState(null)
  const [error, setError] = useState(null)
  const [refused, setRefused] = useState(null) // what a save was refused for
  const [busy, run] = useAction()
  const load = useCallback(
    (keepDraft) =>
      call('/api/security-sharing', { background: keepDraft }).then((v) => {
        setView(v)
        setError(null)
        if (!keepDraft) setDraft(draftOf(v.settings))
      }, setError),
    [],
  )
  useEffect(() => {
    load(false)
    const t = setInterval(() => load(true), EVERY) // what each node gives and holds; the draft is kept
    return () => clearInterval(t)
  }, [load])
  const loaded = !!view
  useEffect(() => {
    if (focus && loaded) ref.current?.scrollIntoView({ block: 'start' })
  }, [focus, loaded])
  if (!view || !draft) return error ? <ErrorBox error={error} /> : null

  const saved = view.settings
  const sum = counts(view.nodes)
  const changed = isDirty(draft, saved)
  const set = (change) => {
    setDraft({ ...draft, ...change })
    setRefused(null)
  }
  const perHour = perHourError(draft.per_node_per_hour)
  const save = async () => {
    setRefused(null)
    const v = await run(async () => {
      try {
        return await postJSON('/api/security-sharing', settingsOf(draft), 'PUT')
      } catch (err) {
        // What is wrong with the settings stays on the page, every line of it.
        if (err.status !== 400) throw err
        setRefused(err.data?.errors?.length ? err.data.errors : [err.message])
        return null
      }
    })
    if (!v) return
    toast(v.settings.enabled ? 'Saved - the nodes’ blocks are shared from the next round' : 'Saved - nothing is shared')
    setView(v)
    setDraft(draftOf(v.settings))
  }
  const state = !saved.enabled ? (
    <Badge>off</Badge>
  ) : (
    <Badge tone="ok" dot>
      shared across {saved.scope === 'cluster' ? 'each cluster' : 'the fleet'}
    </Badge>
  )
  const guide = (
    <a href={DOCS} target="_blank" rel="noreferrer">
      guide <ExternalLink size={11} />
    </a>
  )

  // A fleet none of whose nodes has the extension, nothing shared: a line.
  if (!sum.extension && !saved.enabled) {
    return (
      <div ref={ref} className="scroll-anchor">
        <Card title="Blocks shared across the fleet" icon={ShieldAlert} actions={state}>
          <span className="small muted">
            {sum.checked ? 'None of the nodes has the security extension' : 'The nodes haven’t been looked at yet'}: there is nothing to share. With it, a node refuses hostile addresses
            before HAProxy takes them, and the Controller can pass each node&apos;s blocks on to the others - the {guide}.
          </span>
        </Card>
      </div>
    )
  }

  return (
    <div ref={ref} className="scroll-anchor">
      <Card title="Blocks shared across the fleet" icon={ShieldAlert} actions={state}>
        <p className="small muted" style={{ marginTop: 0 }}>
          An address that hammers one node tries the next a moment later. The Controller can pass on to the other nodes the addresses each node with the security extension blocks, so
          that all of them refuse it first. A shared block is lent, not given: it lasts a set time on the nodes that receive it and is renewed while the node that decided it still holds
          it - unblocked there, it lapses everywhere by itself -, and it is never passed on again. The {guide} has the rest.
        </p>
        {error && <ErrorBox error={error} />}
        <fieldset className="plain stack" disabled={busy || !edit} style={{ gap: '0.25rem' }}>
          <label className="check">
            <input type="checkbox" checked={draft.enabled} onChange={(e) => set({ enabled: e.target.checked })} /> Share the nodes&apos; blocks
          </label>
          <div className="settings-grid" style={{ marginTop: '0.9rem' }}>
            <label className="field">
              <span>A node&apos;s blocks go to</span>
              <select value={draft.scope} onChange={(e) => set({ scope: e.target.value })}>
                <option value="fleet">Every node that has the extension</option>
                <option value="cluster">The other members of its cluster</option>
              </select>
              <small className="muted">With the second, a node in no cluster gives and receives nothing.</small>
            </label>
            <label className="field">
              <span>A shared block is lent for</span>
              <select value={draft.lend} onChange={(e) => set({ lend: e.target.value })}>
                {lendChoices(saved.lend).map(([value, label]) => (
                  <option key={value} value={value}>
                    {label}
                  </option>
                ))}
              </select>
              <small className="muted">How long it lasts on the nodes that receive it unless renewed - and so, at most, how long after an unblock it is still refused elsewhere.</small>
            </label>
            <label className="field">
              <span>New blocks one node may give in an hour</span>
              <input className="mono" inputMode="numeric" aria-invalid={!!perHour} value={draft.per_node_per_hour} onChange={(e) => set({ per_node_per_hour: e.target.value })} />
              <small className={perHour ? '' : 'muted'} style={perHour ? { color: 'var(--danger)' } : undefined}>
                {perHour ||
                  `Past it, the rest of its blocks stay its own until the hour has passed: a node that goes wrong can’t have the fleet refuse the world. ${MAX_PER_HOUR.toLocaleString('en-US')} at most.`}
              </small>
            </label>
          </div>
          <div className="stack settings-checks">
            <strong className="small">Which blocks are shared</strong>
            <label className="check">
              <input type="checkbox" checked={draft.manual} onChange={(e) => set({ manual: e.target.checked })} />
              <span>
                <strong>The operators&apos;</strong> - an address blocked by hand on a node, from its page, janusctl or the API.
              </span>
            </label>
            <label className="check">
              <input type="checkbox" checked={draft.detected} onChange={(e) => set({ detected: e.target.checked })} />
              <span>
                <strong>The nodes&apos; own</strong> - what a node&apos;s detection blocked by itself, or the reports made to it.
              </span>
            </label>
          </div>
        </fieldset>
        {refused && (
          <div className="error-box" style={{ marginTop: '0.8rem' }}>
            {refused.join('\n')}
          </div>
        )}
        {edit && (
          <div className="row" style={{ marginTop: '0.9rem' }}>
            <button className="primary" disabled={busy || !changed || !!perHour} onClick={save}>
              Save
            </button>
            <button
              disabled={busy || !changed}
              onClick={() => {
                setDraft(draftOf(saved))
                setRefused(null)
              }}
            >
              Discard
            </button>
            {changed && <span className="small muted">Not saved yet: nothing is shared differently until you save.</span>}
          </div>
        )}
        {!admin && (
          <p className="small muted" style={{ marginBottom: 0 }}>
            Changing what is shared is an admin&apos;s.
          </p>
        )}

        <div className="spread" style={{ marginTop: '1.2rem' }}>
          <strong>What each node gives and holds</strong>
          <span className="small muted">
            {sum.extension} of {sum.nodes} with the extension · {sum.gives} given · {sum.receives} held from the others
            {sum.held_back ? ` · ${sum.held_back} held back` : ''}
            {sum.checked ? ` · looked at ${fmtTime(sum.checked)}` : ''}
          </span>
        </div>
        <p className="small muted" style={{ margin: '0.3rem 0 0.6rem' }}>
          {saved.enabled
            ? `What the Controller saw at its last look, every 15 s: ${whatIsShared(saved)} are given. A node that only observes gives nothing, and records what it receives.`
            : 'Nothing is shared: each node’s blocks stay its own. What a node still holds from the others lapses by itself.'}
        </p>
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Node</th>
                <th className="num" title="Blocks of its own the node passes on to the others">
                  Gives
                </th>
                <th className="num" title="Blocks of the others it holds now">
                  Receives
                </th>
                <th className="num" title="Blocks of its own not passed on: over its hour's bound">
                  Held back
                </th>
                <th>Last error</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {view.nodes.map((n) =>
                n.extension ? (
                  <tr key={n.id}>
                    <td>{n.name}</td>
                    <td className="num">{n.gives || 0}</td>
                    <td className="num">{n.receives || 0}</td>
                    <td className="num">{n.held_back ? <Badge tone="warn">{n.held_back}</Badge> : 0}</td>
                    <td className="small" style={{ overflowWrap: 'anywhere', color: n.error ? 'var(--danger)' : undefined }}>
                      {n.error || <span className="muted">–</span>}
                    </td>
                    <td style={{ textAlign: 'right' }}>
                      <button className="small nowrap" onClick={() => openNode(n.id)} title={`${n.name}'s decisions, on its page`}>
                        Its decisions <ArrowUpRight size={13} />
                      </button>
                    </td>
                  </tr>
                ) : (
                  // Without the extension - or not looked at yet: dimmed, it takes no part.
                  <tr key={n.id} className="muted">
                    <td>{n.name}</td>
                    <td colSpan={5} className="small">
                      {n.checked ? 'no security extension in its image' : 'not looked at yet'}
                    </td>
                  </tr>
                ),
              )}
            </tbody>
          </table>
        </div>
      </Card>
    </div>
  )
}
