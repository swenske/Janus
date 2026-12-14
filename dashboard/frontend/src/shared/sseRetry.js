// How long a page waits before opening a stream again once its node
// went away (shared/sse.js) - doubling up to the most, back to the least
// once a message arrives.
export const RETRY_LEAST_MS = 2000
export const RETRY_MOST_MS = 15000

// nextRetry is the wait after delay.
export function nextRetry(delay) {
  return Math.min(delay * 2, RETRY_MOST_MS)
}
