import { Copy, ExternalLink, FileCode2, Fingerprint, OctagonAlert, Unlock } from 'lucide-react'
import { useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { deleteJSON, postJSON } from '../../api.js'
import DataTable from '../../components/DataTable.jsx'
import { dateTime, num } from '../../format.js'
import { usePoll } from '../../hooks.jsx'
import { useMay } from '../../may.js'
import { DURATIONS, POLL_MS, TCP_FINGERPRINT_LINES, TLS_FINGERPRINT_GLOBAL, TLS_FINGERPRINT_LINES, durationLabel, isFingerprint } from '../../security.js'
import { useHold } from '../../../shared/holds.js'
import { Badge, Card, ErrorBox, Loading, useAction, useToast } from '../../../shared/ui.jsx'
import CopyBlock from './CopyBlock.jsx'

// Apps › Security › Fingerprints: the TLS fingerprints HAProxy counted on
// the frontends that have the lines for it (SecurityFingerprints) - the
// busiest first -, refused for a time or let in again
// (SecurityFingerprintDecide). docs/guide/security-extension.md
// "Fingerprints".

const DOCS = 'https://janus.sw-servers.net/docs/guide/security-extension.md#fingerprints'

// Lines is what a frontend takes to count its clients by fingerprint.
function Lines() {
  return (
    <div className="stack">
      <p className="small muted" style={{ margin: 0 }}>
        In a frontend of <a href="#/haproxy/config">HAProxy&apos;s configuration</a>, with the lines of the Frontends tab. The table they name, <span className="mono">janus_security_fp</span>, is the
        node&apos;s own.
      </p>
      <CopyBlock label="A frontend that ends TLS" text={TLS_FINGERPRINT_LINES} />
      <p className="small muted" style={{ margin: 0 }}>
        It needs <span className="mono">{TLS_FINGERPRINT_GLOBAL}</span> in the <span className="mono">global</span> section: HAProxy keeps nothing of how a client greets it otherwise.
      </p>
      <CopyBlock label="TCP passed through" text={TCP_FINGERPRINT_LINES} />
      <p className="small muted" style={{ margin: 0 }}>
        HAProxy 3.2 or later, which reads how a client greets the server without ending TLS.
      </p>
    </div>
  )
}

export default function Fingerprints({ mode }) {
  const list = usePoll('/api/security/fingerprints', { every: POLL_MS })
  const may = useMay()
  const canDecide = may('SecurityService/SecurityFingerprintDecide')
  const [dialog, setDialog] = useState(null) // { fingerprint }: '' to type one
  const [busy, run] = useAction()
  const toast = useToast()
  const fps = list.data?.fingerprints || []
  const tracked = list.data?.tracked

  const copy = async (fp) => {
    try {
      await navigator.clipboard.writeText(fp)
      toast('Fingerprint copied')
    } catch {
      toast('Copy failed - select the text instead', 'warn')
    }
  }
  const letIn = (f) =>
    run(async () => {
      await deleteJSON(`/api/security/fingerprints?fingerprint=${encodeURIComponent(f.fingerprint)}`)
      list.reload()
    }, `${f.fingerprint} is let in again`)

  // A node whose release is from before the fingerprints.
  if (list.error?.status === 501) return <div className="notice">This node&apos;s Janus doesn&apos;t count TLS fingerprints yet: update it (System › Update) to see them here.</div>

  return (
    <div className="stack">
      <Card
        title="TLS fingerprints"
        icon={Fingerprint}
        actions={
          canDecide && (
            <button className="small primary" onClick={() => setDialog({ fingerprint: '' })}>
              <OctagonAlert size={14} /> Refuse a fingerprint…
            </button>
          )
        }
      >
        <p className="small muted" style={{ marginTop: 0 }}>
          A fingerprint is how a client&apos;s software greets a server - the ciphers it offers, in which order, with which extensions: the same from every address it uses. HAProxy counts
          them on the frontends that have the lines for it, and refuses the ones refused here - the{' '}
          <a href={DOCS} target="_blank" rel="noreferrer">
            guide <ExternalLink size={11} />
          </a>{' '}
          says what a fingerprint is good for, and what it isn&apos;t.
        </p>
        {list.error && <ErrorBox error={list.error} />}
        {list.data && !tracked && (
          <div className="notice warn">
            <strong>No frontend counts fingerprints.</strong> None of HAProxy&apos;s frontends has the lines for it: nothing is counted, and a fingerprint refused here is refused nowhere
            until one has them - they are below.
          </div>
        )}
        {mode !== 'block' && fps.some((f) => f.refused) && (
          <div className="notice">The module&apos;s mode is {mode}: the refusals are recorded, and refuse nothing until the policy&apos;s mode is block.</div>
        )}
        {!list.data && !list.error ? (
          <Loading />
        ) : (
          <DataTable
            label="TLS fingerprints"
            rows={fps.map((f) => ({ ...f, __key: f.fingerprint }))}
            filterable={fps.length > 8}
            maxHeight="60vh"
            empty={tracked ? 'No fingerprint yet: no TLS client came since HAProxy started.' : 'No fingerprint.'}
            columns={[
              {
                key: 'fingerprint',
                label: 'Fingerprint',
                render: (f) => (
                  <span className="row" style={{ gap: '0.3rem', flexWrap: 'nowrap' }}>
                    <span className="mono nowrap">{f.fingerprint}</span>
                    <button className="ghost icon small" aria-label={`Copy ${f.fingerprint}`} title="Copy" onClick={() => copy(f.fingerprint)}>
                      <Copy size={13} />
                    </button>
                  </span>
                ),
              },
              { key: 'seen', label: 'Seen', num: true, render: (f) => num(f.seen) },
              { key: 'rate', label: 'Last minute', num: true, render: (f) => (f.rate ? num(f.rate) : <span className="muted">0</span>) },
              { key: 'refused', label: 'State', get: (f) => (f.refused ? 'refused' : ''), render: (f) => (f.refused ? <Badge tone="danger">refused</Badge> : <span className="muted">–</span>) },
              {
                key: 'until_unix',
                label: 'Until',
                get: (f) => (f.refused ? f.until_unix || Number.MAX_SAFE_INTEGER : 0),
                render: (f) =>
                  !f.refused ? <span className="muted">–</span> : f.until_unix ? <span className="nowrap">{dateTime(f.until_unix * 1000)}</span> : <span className="muted nowrap">until let in again</span>,
              },
              { key: 'by', label: 'By', className: 'nowrap', render: (f) => f.by || <span className="muted">–</span> },
              { key: 'note', label: 'Note', render: (f) => <span className="small">{f.note}</span> },
              {
                key: 'actions',
                label: '',
                get: () => '',
                render: (f) =>
                  canDecide && (
                    <span className="row" style={{ justifyContent: 'flex-end', flexWrap: 'nowrap' }}>
                      {f.refused ? (
                        <button className="small nowrap" disabled={busy} onClick={() => letIn(f)}>
                          <Unlock size={13} /> Let in again
                        </button>
                      ) : (
                        <button className="small danger nowrap" disabled={busy} onClick={() => setDialog({ fingerprint: f.fingerprint })}>
                          <OctagonAlert size={13} /> Refuse…
                        </button>
                      )}
                    </span>
                  ),
              },
            ]}
          />
        )}
      </Card>
      {list.data && (
        <Card title="The lines to add" icon={FileCode2}>
          {tracked ? (
            <details>
              <summary className="small">What a frontend takes to count its clients by fingerprint</summary>
              <div style={{ marginTop: '0.8rem' }}>
                <Lines />
              </div>
            </details>
          ) : (
            <Lines />
          )}
        </Card>
      )}
      {dialog && (
        <RefuseDialog
          fingerprint={dialog.fingerprint}
          mode={mode}
          onClose={() => setDialog(null)}
          onDone={() => {
            setDialog(null)
            list.reload()
          }}
        />
      )}
    </div>
  )
}

// RefuseDialog refuses a fingerprint - a row's, or one typed: a value
// published elsewhere - for a time or until it is let in again.
function RefuseDialog({ fingerprint, mode, onClose, onDone }) {
  const [typed, setTyped] = useState(fingerprint)
  const [seconds, setSeconds] = useState(12 * 3600)
  const [note, setNote] = useState('')
  const [busy, run] = useAction()
  const toast = useToast()
  // An open dialog: the page stays in edit mode.
  useHold(true)
  useEffect(() => {
    const onKey = (e) => e.key === 'Escape' && onClose()
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  })
  const fp = typed.trim().toLowerCase()

  const send = async () => {
    const r = await run(() => postJSON('/api/security/fingerprints', { fingerprint: fp, duration_seconds: seconds, note: note.trim() }))
    if (!r) return
    if (mode === 'block') toast(`${fp} refused`)
    else toast(`${fp} recorded as refused - nothing is refused while the module's mode is ${mode}`, 'warn')
    onDone()
  }

  return createPortal(
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal card" role="dialog" aria-modal="true" aria-labelledby="security-refuse-title" onClick={(e) => e.stopPropagation()}>
        <h2 id="security-refuse-title" style={{ marginBottom: '0.4rem' }}>
          Refuse a fingerprint
        </h2>
        <p className="muted small" style={{ marginTop: 0 }}>
          HAProxy refuses its clients on the frontends that count fingerprints - 403 where TLS ends, the connection closed on TCP passed through -, whatever address they come from. A
          fingerprint names a program, not a person: every copy of one browser version shares one.
        </p>
        <div className="stack" style={{ gap: '0.8rem' }}>
          <label className="field">
            <span>Fingerprint - 32 hexadecimal digits</span>
            <input
              className="mono"
              autoFocus={!fingerprint}
              readOnly={!!fingerprint}
              aria-label="Fingerprint"
              placeholder="7587a1ac9a4f17b4e4e5fe226716f4df"
              spellCheck={false}
              value={typed}
              onChange={(e) => setTyped(e.target.value)}
            />
          </label>
          <div className="field">
            <span className="field-label">For how long</span>
            <div className="segmented" role="group" aria-label="For how long">
              {DURATIONS.map((d) => (
                <button key={d.seconds} type="button" className={seconds === d.seconds ? 'active' : ''} aria-pressed={seconds === d.seconds} onClick={() => setSeconds(d.seconds)}>
                  {durationLabel(d, 'refuse')}
                </button>
              ))}
            </div>
          </div>
          <label className="field">
            <span>Note - why, kept with the refusal</span>
            <input aria-label="Note" autoFocus={!!fingerprint} maxLength={500} value={note} onChange={(e) => setNote(e.target.value)} placeholder="the scraper of last night" />
          </label>
          {mode !== 'block' && <div className="notice">The module&apos;s mode is {mode}: the refusal is recorded, and refuses nothing until the policy&apos;s mode is block.</div>}
          <div className="row" style={{ justifyContent: 'flex-end' }}>
            <button onClick={onClose}>Cancel</button>
            <button className="primary" disabled={busy || !isFingerprint(fp)} onClick={send}>
              Refuse
            </button>
          </div>
        </div>
      </div>
    </div>,
    document.body,
  )
}
