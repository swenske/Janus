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

// since is, by "document:key", the release that brought an option a page
// greys on a node whose release doesn't know it - the history's "since"
// (internal/settingscompat/history.json; settings.test.js checks them).
export const since = {
  'network:interfaces.dummy': 'v2026.12.02-2',
}

// needs says which release an option needs, and which one the node runs
// when it says: "Janus v2026.12.02-2 or newer - this node runs
// v2026.12.01-3" - the visible reason for a greyed control (#783), a
// tooltip being nothing on a touch screen.
export function needs(doc, key, running) {
  const v = since[`${doc}:${key}`]
  const want = v ? `Janus ${v} or newer` : 'a newer release'
  return running ? `${want} - this node runs ${running}` : want
}
