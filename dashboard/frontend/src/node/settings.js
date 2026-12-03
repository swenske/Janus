// What a node reads of the settings it keeps (#771): /api/system/
// overview's `settings` - by document ("network"), the keys it knows
// ("interfaces.dummy", "interfaces.mode=ADDRESSING_MODE_STATIC"): its
// own word, else its release's history (internal/settingscompat).

// knows reports whether the node reads key of settings document doc. A
// node that can't tell - or whose overview hasn't come yet - is taken to:
// it refuses what it doesn't know itself, and so does the Controller's
// relay.
export function knows(settings, doc, key) {
  const keys = settings?.[doc]
  return !Array.isArray(keys) || keys.includes(key)
}
