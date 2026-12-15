import { AlertTriangle, ArrowDown, Bot, Brain, ChevronDown, EyeOff, KeyRound, Lock, MessageSquarePlus, Send, ShieldCheck, Square, Trash2, Wrench, X } from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { aiFetch, aiPost } from './api.js'
import Markdown from './Markdown.jsx'
import Mine from './Mine.jsx'
import ProposalCard from './Proposal.jsx'
import Waiting from './Waiting.jsx'
import { withProposal } from './proposal.js'
import { clampWidth, KEYS, pageOf, questionsOf, recall, secretsIn, shared, tokens, toolTarget } from './state.js'
import './assistant.css'

const GUIDE = 'https://janus.sw-servers.net/docs/guide/ai-assistant.md'

// The assistant's panel: a column on the right of the page - beside the
// page on a wide screen, over it on a narrow one. The conversation shown
// follows from tab to tab; a tab follows a run only while its panel is
// open and the tab is visible.

export default function Panel({ open, status, onClose, onStatus, waiting, onDecided }) {
  const [width, setWidth] = useState(() => clampWidth(shared.get(KEYS.width, 440), window.innerWidth))
  const [list, setList] = useState(null)
  const [current, setCurrent] = useState(() => shared.get(KEYS.current, null))
  const [conv, setConv] = useState(null)
  const [error, setError] = useState(null)
  const [live, setLive] = useState(null) // { text, thinking, tool }
  const [running, setRunning] = useState(false)
  const [showList, setShowList] = useState(false)
  const [showMine, setShowMine] = useState(false)
  const [accepted, setAccepted] = useState(() => shared.get(KEYS.notice(status.user), 0))
  const connectors = useMemo(() => status.connectors || [], [status.connectors])
  const [picked, setNewConnector] = useState(status.default_connector || connectors[0]?.id || '')
  const [newModel, setNewModel] = useState('')
  // A connector the user removed, or none picked yet: the default.
  const newConnector = connectors.some((c) => c.id === picked) ? picked : status.default_connector || connectors[0]?.id || ''
  const es = useRef(null)
  // The list follows a streaming answer only while the user is at its
  // end: scrolled up to read, it stays put (a button brings them back).
  const body = useRef(null)
  const following = useRef(true)
  const [behind, setBehind] = useState(false)

  // Beside the page on a wide screen.
  useEffect(() => {
    const root = document.documentElement
    const apply = () => {
      const push = open && window.innerWidth >= 1200
      root.style.setProperty('--ai-width', `${width}px`)
      document.body.classList.toggle('ai-pushed', push)
    }
    apply()
    window.addEventListener('resize', apply)
    return () => {
      window.removeEventListener('resize', apply)
      document.body.classList.remove('ai-pushed')
    }
  }, [open, width])

  const loadList = useCallback(() => aiFetch('/api/ai/conversations').then(setList, setError), [])

  const stopFollowing = useCallback(() => {
    es.current?.close()
    es.current = null
  }, [])

  const follow = useCallback(
    (id, since) => {
      stopFollowing()
      setRunning(true)
      setLive({ text: '', thinking: '', tool: '' })
      const src = new EventSource(`/api/ai/conversations/${id}/events?since=${since}`)
      es.current = src
      const on = (type, fn) => src.addEventListener(type, (e) => fn(JSON.parse(e.data)))
      on('text', (e) => setLive((l) => ({ ...l, text: l.text + e.text })))
      on('thinking', (e) => setLive((l) => ({ ...l, thinking: l.thinking + e.text })))
      on('tool', (e) => setLive((l) => ({ ...l, tool: e.text })))
      on('proposal', (e) => setConv((c) => (c && c.id === id ? { ...c, entries: withProposal(c.entries, e.proposal) } : c)))
      on('entry', (e) => {
        setConv((c) => (c && c.id === id ? { ...c, entries: [...c.entries, e.entry] } : c))
        if (e.entry.kind === 'assistant') setLive({ text: '', thinking: '', tool: '' })
        if (e.entry.kind === 'tool') setLive((l) => ({ ...l, tool: '' }))
      })
      const end = () => {
        src.close()
        if (es.current === src) es.current = null
        setRunning(false)
        setLive(null)
        aiFetch(`/api/ai/conversations/${id}`).then(setConv, setError)
        loadList()
        onStatus()
      }
      src.addEventListener('end', end)
      src.addEventListener('idle', end)
      src.onerror = () => {
        // The stream broke (the session ended, the Controller restarted):
        // show what was saved.
        if (src.readyState === EventSource.CLOSED) end()
      }
    },
    [loadList, onStatus, stopFollowing],
  )

  const show = useCallback(
    (id) => {
      stopFollowing()
      setLive(null)
      setRunning(false)
      setError(null)
      setCurrent(id)
      shared.set(KEYS.current, id)
      if (!id) {
        setConv(null)
        return
      }
      aiFetch(`/api/ai/conversations/${id}`).then(
        (c) => {
          setConv(c)
          if (c.running && open && document.visibilityState === 'visible') follow(id, c.seq)
        },
        (err) => {
          if (err.status === 404) {
            shared.set(KEYS.current, null)
            setCurrent(null)
            setConv(null)
          } else setError(err)
        },
      )
    },
    [follow, open, stopFollowing],
  )

  useEffect(() => {
    if (!open) {
      stopFollowing()
      return
    }
    loadList()
    show(shared.get(KEYS.current, null))
    return stopFollowing
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open])

  // Other tabs: the conversation shown, a question asked there.
  useEffect(() => {
    const onStorage = (e) => {
      if (!open) return
      if (e.key === KEYS.current) show(shared.get(KEYS.current, null))
      if (e.key === KEYS.ping) {
        const p = shared.get(KEYS.ping, null)
        if (p?.id && p.id === current && document.visibilityState === 'visible') show(p.id)
        loadList()
      }
      if (e.key === KEYS.width) setWidth(clampWidth(shared.get(KEYS.width, 440), window.innerWidth))
      if (e.key === KEYS.notice(status.user)) setAccepted(shared.get(KEYS.notice(status.user), 0))
    }
    window.addEventListener('storage', onStorage)
    return () => window.removeEventListener('storage', onStorage)
  }, [open, current, show, loadList, status.user])

  const toEnd = useCallback(() => {
    following.current = true
    setBehind(false)
    const b = body.current
    if (b) b.scrollTop = b.scrollHeight
  }, [])
  const onScroll = () => {
    const b = body.current
    if (!b) return
    const atEnd = b.scrollHeight - b.scrollTop - b.clientHeight < 48
    following.current = atEnd
    if (atEnd) setBehind(false)
  }
  // Another conversation opens at its end.
  useEffect(() => {
    following.current = true
  }, [current])
  useEffect(() => {
    if (following.current) toEnd()
    else setBehind(true)
  }, [conv?.entries?.length, live?.text, live?.tool, toEnd])

  const ask = async (text, page) => {
    setError(null)
    toEnd()
    try {
      let id = current
      if (!id) {
        const c = await aiPost('/api/ai/conversations', { connector: newConnector, model: newModel })
        id = c.id
        setConv(c)
        setCurrent(id)
        shared.set(KEYS.current, id)
      }
      await aiPost(`/api/ai/conversations/${id}/messages`, { text, page })
      shared.set(KEYS.ping, { id, at: Date.now() })
      follow(id, 0)
      return true
    } catch (err) {
      setError(err)
      return false
    }
  }

  const stop = () => current && aiPost(`/api/ai/conversations/${current}/stop`).catch(setError)
  const remove = (id) =>
    aiFetch(`/api/ai/conversations/${id}`, { method: 'DELETE' }).then(() => {
      if (id === current) show(null)
      loadList()
    }, setError)

  const chosen = connectors.find((c) => c.id === (conv?.connector || newConnector)) || connectors[0]
  const pseudo = conv ? conv.pseudonymized : status.pseudonymize
  const needsNotice = accepted < (status.notice_version || 1)

  const startDrag = (e) => {
    e.preventDefault()
    const move = (ev) => setWidth(clampWidth(window.innerWidth - ev.clientX, window.innerWidth))
    const up = () => {
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', up)
      setWidth((w) => {
        shared.set(KEYS.width, w)
        return w
      })
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', up)
  }

  return (
    <aside className="ai-panel" hidden={!open} style={{ width }} aria-label="The AI assistant">
      <div className="ai-resize" onPointerDown={startDrag} title="Drag to resize" />
      <header className="ai-head">
        <div className="spread">
          <button className="ghost ai-title" onClick={() => setShowList((s) => !s)} title="Your conversations">
            <strong>{conv?.title || 'New conversation'}</strong> <ChevronDown size={14} />
          </button>
          <div className="row">
            {status.personal_connectors && (
              <button
                className={`ghost ${showMine ? 'active' : ''}`}
                onClick={() => setShowMine((s) => !s)}
                title="Your connectors"
                aria-label="Your connectors"
                aria-pressed={showMine}
              >
                <KeyRound size={15} />
              </button>
            )}
            <button
              className="ghost"
              onClick={() => {
                setShowMine(false)
                show(null)
              }}
              title="New conversation"
              aria-label="New conversation"
            >
              <MessageSquarePlus size={15} />
            </button>
            <button className="ghost" onClick={onClose} title="Close (Alt+Shift+A)" aria-label="Close">
              <X size={15} />
            </button>
          </div>
        </div>
        <div className="ai-badges">
          {chosen && (
            <span className="badge info" title={chosen.host ? `Questions and what the tools read go to ${chosen.host}` : chosen.name}>
              {chosen.name}
              {conv?.model ? ` · ${conv.model}` : ''}
              {chosen.host ? ` · ${chosen.host}` : ''}
            </span>
          )}
          {conv?.tools?.some((t) => t.startsWith('propose_')) && status.proposals ? (
            <span className="badge" title="The assistant reads, and may propose changes: each is applied only if you approve it, as you">
              <Lock size={11} /> Proposes, you decide
            </span>
          ) : (
            <span className="badge" title="The assistant reads; it changes nothing">
              <Lock size={11} /> Read-only
            </span>
          )}
          <span className="badge ok" title="Keys, passwords, tokens, credential headers and codes are removed before anything leaves">
            <ShieldCheck size={11} /> Secrets removed
          </span>
          {pseudo && (
            <span className="badge accent" title="Addresses and names are replaced with aliases before anything leaves">
              <EyeOff size={11} /> Pseudonymized
            </span>
          )}
        </div>
      </header>

      {showList && (
        <div className="ai-list">
          {list === null ? (
            <p className="muted small">Loading…</p>
          ) : list.length === 0 ? (
            <p className="muted small">No conversation yet.</p>
          ) : (
            list.map((c) => (
              <div key={c.id} className={`ai-list-item ${c.id === current ? 'active' : ''}`}>
                <button
                  className="ghost grow"
                  onClick={() => {
                    show(c.id)
                    setShowList(false)
                  }}
                >
                  <span className="grow">{c.title || 'Untitled'}</span>
                  <span className="muted small">{new Date(c.updated).toLocaleDateString()}</span>
                </button>
                <button className="ghost" onClick={() => remove(c.id)} title="Delete" aria-label={`Delete ${c.title}`}>
                  <Trash2 size={13} />
                </button>
              </div>
            ))
          )}
          <p className="muted small">Kept {status.retention_days} days after their last message, yours only.</p>
        </div>
      )}

      <div className="ai-body" ref={body} onScroll={onScroll} tabIndex={0} role="region" aria-label="Conversation">
        <Waiting items={waiting} onDecided={onDecided} />
        {showMine ? (
          <Mine onSaved={onStatus} />
        ) : needsNotice ? (
          <Notice
            status={status}
            onAccept={() => {
              shared.set(KEYS.notice(status.user), status.notice_version || 1)
              setAccepted(status.notice_version || 1)
            }}
          />
        ) : (
          <>
            {!conv && (
              <Welcome
                connectors={connectors}
                connector={newConnector}
                setConnector={setNewConnector}
                model={newModel}
                setModel={setNewModel}
                onMine={status.personal_connectors ? () => setShowMine(true) : null}
              />
            )}
            {conv?.entries.map((e, i) => <Entry key={i} e={e} />)}
            {live && (
              <div className="ai-msg assistant live">
                {live.thinking && !live.text && (
                  <p className="muted small">
                    <Brain size={12} /> Thinking…
                  </p>
                )}
                {live.text && <Markdown text={live.text} />}
                {live.tool && (
                  <p className="muted small">
                    <Wrench size={12} /> {live.tool}…
                  </p>
                )}
                {!live.text && !live.tool && !live.thinking && <p className="muted small">Asking {chosen?.name}…</p>}
              </div>
            )}
            {error && (
              <div className="ai-error">
                <AlertTriangle size={14} /> {error.message}
              </div>
            )}
            {behind && (
              <button className="ai-jump" onClick={toEnd}>
                <ArrowDown size={14} /> {running ? 'Follow the answer' : 'To the end'}
              </button>
            )}
          </>
        )}
      </div>

      {!needsNotice && !showMine && (conv || connectors.length > 0) && <Composer running={running} onAsk={ask} onStop={stop} status={status} asked={questionsOf(conv?.entries)} />}
    </aside>
  )
}

function Welcome({ connectors, connector, setConnector, model, setModel, onMine }) {
  const c = connectors.find((x) => x.id === connector) || connectors[0]
  if (connectors.length === 0) {
    return (
      <div className="ai-welcome">
        <p>No connector yet: the assistant needs a model to ask.</p>
        {onMine ? (
          <button className="primary" onClick={onMine}>
            <KeyRound size={14} /> Add your own connector
          </button>
        ) : (
          <p className="muted small">An admin adds one (AI tab).</p>
        )}
      </div>
    )
  }
  return (
    <div className="ai-welcome">
      <p>
        Ask about your nodes: why a backend is down, what a configuration does, where the time goes. The assistant reads what your
        account may read and searches the Janus and HAProxy documentation; it changes nothing.
      </p>
      {(connectors.length > 1 || (c?.models?.length || 0) > 1) && (
        <div className="row">
          {connectors.length > 1 && (
            <select value={connector} onChange={(e) => setConnector(e.target.value)} aria-label="Connector">
              {connectors.map((x) => (
                <option key={x.id} value={x.id}>
                  {x.name}
                  {x.personal ? ' (yours)' : ''}
                </option>
              ))}
            </select>
          )}
          {(c?.models?.length || 0) > 1 && (
            <select value={model || c.model} onChange={(e) => setModel(e.target.value)} aria-label="Model">
              {c.models.map((m) => (
                <option key={m}>{m}</option>
              ))}
            </select>
          )}
        </div>
      )}
      <p className="muted small">
        <a href={GUIDE} target="_blank" rel="noopener noreferrer">
          How the assistant works
        </a>
      </p>
    </div>
  )
}

function Notice({ status, onAccept }) {
  // Where questions go: each connector's host, or its name when it has
  // none (the test connector).
  const hosts = [...new Set((status.connectors || []).map((c) => c.host || c.name).filter(Boolean))]
  const local = (status.connectors || []).every((c) => c.local)
  return (
    <div className="ai-notice">
      <h4>
        <ShieldCheck size={15} /> Before you use the assistant
      </h4>
      <ul>
        <li>
          Your questions, and what the assistant reads to answer them - configurations, statistics, logs, events of the nodes your
          account sees - are sent to <strong>{hosts.join(', ') || 'the connector you add'}</strong>
          {local && hosts.length > 0 ? ' (a model on your network)' : ''}
          {status.personal_connectors && hosts.length > 0 ? ', or to a connector you add' : ''}.
        </li>
        <li>Private keys, passwords, tokens, credential headers and pairing codes are removed first. Don't paste any.</li>
        {status.pseudonymize ? (
          <li>Addresses and names are replaced with aliases before they leave; you see the real ones.</li>
        ) : (
          <li>Addresses, host names and node names are sent as they are.</li>
        )}
        {(status.connectors || [])
          .filter((c) => c.retention)
          .map((c) => (
            <li key={c.id}>
              {c.name}: {c.retention}
            </li>
          ))}
        {status.github && <li>It may read the Janus project on GitHub - releases, issues, pull requests: its search words go there.</li>}
        <li>
          Your conversations are kept on the Controller {status.retention_days} days after their last message, readable by you only,
          and never in a backup. Each read of a node is in the audit.
        </li>
        {status.proposals ? (
          <li>
            The assistant reads, and may propose changes - a haproxy.cfg change, a server's state, kernel parameters on trial - and
            connectivity tests from a node: each is applied or run only if you approve it, as you, once. It can be wrong: read what it
            proposes before you approve it.
          </li>
        ) : (
          <li>The assistant reads; it changes nothing. It can be wrong: check what it says before you act on it.</li>
        )}
      </ul>
      <button className="primary" onClick={onAccept}>
        I understand
      </button>
    </div>
  )
}

function Entry({ e }) {
  if (e.kind === 'user') {
    return (
      <div className="ai-msg user">
        <div className="ai-text">{e.text}</div>
      </div>
    )
  }
  if (e.kind === 'error') {
    return (
      <div className="ai-error">
        <AlertTriangle size={14} /> {e.text}
      </div>
    )
  }
  if (e.kind === 'identity') {
    // Who answers, said by the Controller - not by the model, whose own
    // idea of what it is may be wrong.
    return (
      <div className="ai-identity muted small" title="The model the provider says answered, and the connector it was asked through">
        <Bot size={12} />
        <span>
          Answered by <strong>{e.model}</strong>
          {e.text && e.text.startsWith(e.model) ? e.text.slice(e.model.length) : ''}
        </span>
      </div>
    )
  }
  if (e.kind === 'tool') return <ToolEntry e={e} />
  if (e.kind === 'proposal') return <ProposalCard p={e.proposal} />
  return (
    <div className="ai-msg assistant">
      {e.thinking && (
        <details className="ai-thinking">
          <summary>
            <Brain size={12} /> Reasoning
          </summary>
          <div className="ai-text muted small">{e.thinking}</div>
        </details>
      )}
      {e.text && <Markdown text={e.text} />}
      {e.stop === 'refusal' && <p className="muted small">The model declined to answer this.</p>}
      {e.stop === 'max_tokens' && <p className="muted small">The answer was cut at the model's length limit.</p>}
    </div>
  )
}

function ToolEntry({ e }) {
  const input = useMemo(() => {
    try {
      return typeof e.input === 'string' ? JSON.parse(e.input) : e.input
    } catch {
      return null
    }
  }, [e.input])
  const target = toolTarget(input)
  return (
    <details className={`ai-tool ${e.is_error ? 'failed' : ''}`}>
      <summary>
        <Wrench size={12} /> <code>{e.tool}</code>
        {target && <span className="muted"> · {target}</span>}
        {e.removed > 0 && (
          <span className="badge ok small" title="Secrets removed from this tool's output before it was sent">
            {e.removed} removed
          </span>
        )}
        {e.is_error && <span className="badge warn small">refused</span>}
      </summary>
      {input && Object.keys(input).length > 0 && <pre className="ai-pre small">{JSON.stringify(input, null, 2)}</pre>}
      <p className="muted small">Exactly what was sent:</p>
      <pre className="ai-pre small">{e.sent}</pre>
    </details>
  )
}

// sentHere is what this tab asked, in memory only: recalled in another
// conversation too.
const sentHere = []

function Composer({ running, onAsk, onStop, status, asked: inConv }) {
  const [text, setText] = useState('')
  const [nav, setNav] = useState(null)
  const [withPage, setWithPage] = useState(true)
  const page = pageOf(window.location)
  const warn = secretsIn(text)
  const left = status.daily_tokens ? Math.max(0, status.daily_tokens - (status.used_today || 0)) : null
  // The questions ↑ recalls: this tab's, then the conversation's.
  const asked = [...sentHere.filter((q) => !inConv.includes(q)), ...inConv]
  const send = async () => {
    const t = text.trim()
    if (!t || running) return
    if (await onAsk(t, withPage ? page : '')) {
      setText('')
      setNav(null)
      if (sentHere[sentHere.length - 1] !== t) sentHere.push(t)
      if (sentHere.length > 50) sentHere.shift()
    }
  }
  // ↑ in an empty box, at its very start, or on a question it recalled
  // unchanged; ↓ only on a recalled one; Escape puts the draft back.
  const arrows = (e) => {
    if (e.shiftKey || e.altKey || e.ctrlKey || e.metaKey || e.nativeEvent?.isComposing) return
    const recalled = nav !== null && text === asked[nav.i]
    if (e.key === 'Escape' && nav !== null) {
      e.preventDefault()
      setText(nav.draft)
      setNav(null)
      return
    }
    const ta = e.currentTarget
    const up = e.key === 'ArrowUp' && (text === '' || recalled || (ta.selectionStart === 0 && ta.selectionEnd === 0))
    const down = e.key === 'ArrowDown' && recalled
    if (!up && !down) return
    const r = recall(asked, recalled ? nav : null, text, up ? 'up' : 'down')
    if (!r) return
    e.preventDefault()
    setNav(r.nav)
    setText(r.text)
  }
  return (
    <div className="ai-composer">
      {warn.length > 0 && (
        <p className="ai-warn small">
          <AlertTriangle size={12} /> This looks like it holds {warn.join(', ')}: it will be removed before sending, but better leave it
          out.
        </p>
      )}
      <textarea
        rows={3}
        value={text}
        placeholder={asked.length ? 'Ask about your nodes… (↑ your previous questions)' : 'Ask about your nodes…'}
        onChange={(e) => {
          setText(e.target.value)
          setNav(null)
        }}
        onKeyDown={(e) => {
          if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent?.isComposing) {
            e.preventDefault()
            send()
            return
          }
          arrows(e)
        }}
        aria-label="Your question"
      />
      <div className="spread">
        <label className="row small muted" title="Tell the assistant which page you look at (its route only)">
          <input type="checkbox" checked={withPage} onChange={(e) => setWithPage(e.target.checked)} />
          <span className="ai-chip">This page: {page}</span>
        </label>
        <div className="row">
          {left !== null && (
            <span className="muted small" title="Your tokens left today">
              {tokens(left)} left
            </span>
          )}
          {running ? (
            <button className="ghost" onClick={onStop} title="Stop">
              <Square size={14} /> Stop
            </button>
          ) : (
            <button className="primary" onClick={send} disabled={!text.trim()} title="Send (Enter)">
              <Send size={14} /> Send
            </button>
          )}
        </div>
      </div>
    </div>
  )
}
