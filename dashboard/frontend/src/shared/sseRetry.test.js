// node --test (npm test)
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { RETRY_LEAST_MS, RETRY_MOST_MS, nextRetry } from './sseRetry.js'

test('a stream whose node went away is opened again, less and less often', () => {
  const waits = [RETRY_LEAST_MS]
  for (let i = 0; i < 5; i++) waits.push(nextRetry(waits[waits.length - 1]))
  assert.deepEqual(waits, [2000, 4000, 8000, 15000, 15000, 15000])
  assert.equal(nextRetry(RETRY_MOST_MS), RETRY_MOST_MS)
})
