import { Sparkles } from 'lucide-react'
import { Suspense, useCallback, useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { lazyView } from '../shared/lazy.jsx'
import { aiFetch } from './api.js'
import { KEYS, SETTINGS_CHANGED, tab } from './state.js'

// The assistant's button in both pages' top bars (docs/guide/ai-assistant.md):
// shown only when the assistant is on and the account may use it - the
// page looks as before otherwise. Alt+Shift+A opens and closes it. The
// panel's code comes at its first opening.

const Panel = lazyView(() => import('./Panel.jsx'))
const ProposalsPanel = lazyView(() => import('./ProposalsPanel.jsx'))

// How often the MCP clients' proposals are asked, while the page is seen.
const WAITING_EVERY = 15000

export default function AssistantLauncher() {
  const [status, setStatus] = useState(null)
  const [open, setOpen] = useState(() => tab.get(KEYS.open, false))
  const [loaded, setLoaded] = useState(open)

  const load = useCallback(() => aiFetch('/api/ai/status').then(setStatus, () => setStatus(null)), [])
  useEffect(() => {
    load()
    const onVisible = () => document.visibilityState === 'visible' && load()
    document.addEventListener('visibilitychange', onVisible)
    window.addEventListener(SETTINGS_CHANGED, load)
    return () => {
      document.removeEventListener('visibilitychange', onVisible)
      window.removeEventListener(SETTINGS_CHANGED, load)
    }
  }, [load])

  const toggle = useCallback(() => {
    setOpen((o) => {
      tab.set(KEYS.open, !o)
      return !o
    })
    setLoaded(true)
  }, [])

  // The proposals the account's MCP clients made (aimcp): asked in the
  // background - they don't keep a session alive.
  const mcp = !!status?.mcp_proposals
  const [waiting, setWaiting] = useState([])
  const loadWaiting = useCallback(() => aiFetch('/api/ai/proposals', { headers: { 'X-Janus-Background': '1' } }).then(setWaiting, () => {}), [])
  useEffect(() => {
    if (!mcp) return
    loadWaiting()
    const t = setInterval(() => document.visibilityState === 'visible' && loadWaiting(), WAITING_EVERY)
    return () => clearInterval(t)
  }, [mcp, loadWaiting])
  const pending = mcp ? waiting.filter((p) => p.state === 'pending').length : 0

  const allowed = !!status?.allowed
  const shown = allowed || mcp
  useEffect(() => {
    if (!shown) return
    const onKey = (e) => {
      if (e.altKey && e.shiftKey && !e.ctrlKey && !e.metaKey && e.code === 'KeyA') {
        e.preventDefault()
        toggle()
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [shown, toggle])

  if (!shown) return null
  return (
    <>
      <button
        className={`ghost ai-launcher ${open ? 'active' : ''}`}
        onClick={toggle}
        title={`The AI assistant (Alt+Shift+A)${pending ? ` - ${pending} proposal${pending > 1 ? 's' : ''} from your MCP clients wait for you` : ''}`}
        aria-label="The AI assistant"
        aria-expanded={open}
      >
        <Sparkles size={15} /> Assistant
        {pending > 0 && <span className="badge warn small ai-count">{pending}</span>}
      </button>
      {loaded &&
        createPortal(
          <Suspense fallback={null}>
            {allowed ? (
              <Panel open={open} status={status} onClose={toggle} onStatus={load} waiting={mcp ? waiting : []} onDecided={loadWaiting} />
            ) : (
              <ProposalsPanel open={open} items={waiting} onClose={toggle} onDecided={loadWaiting} />
            )}
          </Suspense>,
          document.body,
        )}
    </>
  )
}
