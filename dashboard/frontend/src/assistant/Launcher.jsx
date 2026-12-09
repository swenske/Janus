import { Sparkles } from 'lucide-react'
import { Suspense, useCallback, useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { lazyView } from '../shared/lazy.jsx'
import { aiFetch } from './api.js'
import { KEYS, tab } from './state.js'

// The assistant's button in both pages' top bars (docs/guide/ai-assistant.md):
// shown only when the assistant is on and the account may use it - the
// page looks as before otherwise. Alt+Shift+A opens and closes it. The
// panel's code comes at its first opening.

const Panel = lazyView(() => import('./Panel.jsx'))

export default function AssistantLauncher() {
  const [status, setStatus] = useState(null)
  const [open, setOpen] = useState(() => tab.get(KEYS.open, false))
  const [loaded, setLoaded] = useState(open)

  const load = useCallback(() => aiFetch('/api/ai/status').then(setStatus, () => setStatus(null)), [])
  useEffect(() => {
    load()
    const onVisible = () => document.visibilityState === 'visible' && load()
    document.addEventListener('visibilitychange', onVisible)
    return () => document.removeEventListener('visibilitychange', onVisible)
  }, [load])

  const toggle = useCallback(() => {
    setOpen((o) => {
      tab.set(KEYS.open, !o)
      return !o
    })
    setLoaded(true)
  }, [])

  const allowed = !!status?.allowed
  useEffect(() => {
    if (!allowed) return
    const onKey = (e) => {
      if (e.altKey && e.shiftKey && !e.ctrlKey && !e.metaKey && e.code === 'KeyA') {
        e.preventDefault()
        toggle()
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [allowed, toggle])

  if (!allowed) return null
  return (
    <>
      <button
        className={`ghost ai-launcher ${open ? 'active' : ''}`}
        onClick={toggle}
        title="The AI assistant (Alt+Shift+A)"
        aria-label="The AI assistant"
        aria-expanded={open}
      >
        <Sparkles size={15} /> Assistant
      </button>
      {loaded &&
        createPortal(
          <Suspense fallback={null}>
            <Panel open={open} status={status} onClose={toggle} onStatus={load} />
          </Suspense>,
          document.body,
        )}
    </>
  )
}
