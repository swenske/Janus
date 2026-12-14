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
export function useSSE(url, { enabled = true, onMessage, onFailure, onReconnect }) {
  const [status, setStatus] = useState('connecting')
  const handlers = useRef({ onMessage, onFailure, onReconnect })
  handlers.current = { onMessage, onFailure, onReconnect }

  useEffect(() => {
    if (!enabled || !url) {
      setStatus('paused')
      return undefined
    }
    let es = null
    let timer = null
    let delay = RETRY_LEAST_MS
    let received = false // a message came on an earlier stream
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
          if (received) handlers.current.onReconnect?.()
          received = true
        }
        handlers.current.onMessage?.(e.data)
      }
      src.addEventListener('failure', (e) => {
        setStatus('failed')
        handlers.current.onFailure?.(e.data)
        src.close()
      })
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
  }, [url, enabled])

  return status
}
