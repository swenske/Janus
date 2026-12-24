import { useEffect, useRef, useState } from 'react'
import { apiURL } from './base.js'
import { RETRY_LEAST_MS, nextRetry } from './sseRetry.js'

// useSSE follows a Server-Sent Events stream while enabled; onMessage
// gets each data payload, onFailure a node-side error ("failure" event:
// the stream ends for good). A node gone - rebooting, a power cut - ends
// it "unavailable" (nodeproxy's streamEnded/streamOpenFailed): the
// stream is opened again after RETRY_LEAST_MS, then longer, until the
// node answers, and onReconnect is called before the first message of a
// stream opened again (lab 101, O5: a reboot left Service logs "failed"
// until Follow was pressed).
//
// A node page also says what it knows of the node (#895): down - the
// node doesn't answer its other calls - shows a stream that still looks
// open as reconnecting, and restart - the node's boot time - opens it
// again at once when it changes: a node gone without closing its
// connections leaves the stream looking open until the Controller finds
// that connection dead.
//
// A stream may have events of its own besides (a followed console's
// "closed"): events names them, onEvent gets each (name, data) - the
// stream goes on.
export function useSSE(url, { enabled = true, onMessage, onFailure, onReconnect, events, onEvent, down = false, restart }) {
  const [status, setStatus] = useState('connecting')
  const handlers = useRef({ onMessage, onFailure, onReconnect, events, onEvent })
  handlers.current = { onMessage, onFailure, onReconnect, events, onEvent }
  // A message came on an earlier stream of this url: the first one of a
  // stream opened again is a reconnection.
  const received = useRef({ url: null, any: false })
  // Each new value of restart after the first: one more stream.
  const [boot, setBoot] = useState({ value: restart, generation: 0 })
  if (restart != null && restart !== boot.value) {
    setBoot({ value: restart, generation: boot.value == null ? boot.generation : boot.generation + 1 })
  }

  useEffect(() => {
    if (!enabled || !url) {
      setStatus('paused')
      return undefined
    }
    if (received.current.url !== url) received.current = { url, any: false }
    let es = null
    let timer = null
    let delay = RETRY_LEAST_MS
    let fresh = true // no message yet on this one
    const open = () => {
      fresh = true
      const src = new EventSource(apiURL(url))
      es = src
      src.onopen = () => setStatus('live')
      src.onmessage = (e) => {
        if (fresh) {
          fresh = false
          delay = RETRY_LEAST_MS
          if (received.current.any) handlers.current.onReconnect?.()
          received.current.any = true
        }
        handlers.current.onMessage?.(e.data)
      }
      src.addEventListener('failure', (e) => {
        setStatus('failed')
        handlers.current.onFailure?.(e.data)
        src.close()
      })
      for (const name of handlers.current.events || []) {
        src.addEventListener(name, (e) => handlers.current.onEvent?.(name, e.data))
      }
      src.addEventListener('unavailable', () => {
        src.close()
        setStatus('reconnecting')
        timer = setTimeout(open, delay)
        delay = nextRetry(delay)
      })
      // EventSource retries on its own after a dropped connection (a
      // message after that is a stream opened again too), and gives up
      // on an answer that isn't a stream.
      src.onerror = () => {
        fresh = true
        setStatus(src.readyState === EventSource.CLOSED ? 'failed' : 'reconnecting')
      }
    }
    setStatus('connecting')
    open()
    return () => {
      clearTimeout(timer)
      es?.close()
    }
  }, [url, enabled, boot.generation])

  return down && status === 'live' ? 'reconnecting' : status
}
