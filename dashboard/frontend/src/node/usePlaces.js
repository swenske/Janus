import { useEffect, useState } from 'react'
import { backgroundHeaders } from '../shared/activity.js'
import { addressOf } from './security.js'

// Where an address comes from: its country and the operator of its
// network, asked of the Controller itself (/api/geo/lookup, the same
// origin as this page - not the node's API: the node knows nothing of
// it). Off until an admin turns it on in the Controller's Settings; the
// columns and the summary then aren't there at all.

// BATCH addresses go in one request (the Controller takes 200).
const BATCH = 100

// What was answered, kept for the page's life: address -> place, or null
// when nothing is known of it.
const known = new Map()
let dbip = false

// usePlaces asks about addresses (or prefixes) not asked about yet, and
// gives { on, dbip, of(target) } - of is undefined until answered.
export function usePlaces(targets) {
  const [on, setOn] = useState(known.size > 0)
  const [, answered] = useState(0)
  const asked = [...new Set(targets.map(addressOf))].filter((a) => !known.has(a)).slice(0, BATCH).join(',')
  useEffect(() => {
    if (!asked) return undefined
    let cancelled = false
    fetch(`/api/geo/lookup?addresses=${encodeURIComponent(asked)}`, { headers: backgroundHeaders() })
      .then((r) => (r.ok ? r.json() : { enabled: false }))
      .then((d) => {
        if (d.enabled) {
          dbip = d.dbip
          for (const a of asked.split(',')) known.set(a, d.places[a] || null)
        }
        if (cancelled) return
        setOn(d.enabled)
        answered((n) => n + 1)
      })
      .catch(() => {
        // The page does without.
      })
    return () => {
      cancelled = true
    }
  }, [asked])
  return { on, dbip, of: (target) => known.get(addressOf(target)) }
}
