// The assistant panel's state across tabs: open or closed is each
// tab's (sessionStorage); the conversation shown, the panel's width and
// the notice a user accepted are the browser's (localStorage), followed
// by the other tabs through storage events.

// Sent on the page when the admin saves the settings: the top bar's
// button asks again whether the assistant is on (otherwise it showed
// only after a reload).
export const SETTINGS_CHANGED = 'janus:ai-settings'

export const KEYS = {
  open: 'janus.ai.open',
  current: 'janus.ai.current',
  width: 'janus.ai.width',
  ping: 'janus.ai.ping', // a tab asked: the others reload that conversation
  notice: (user) => `janus.ai.notice.${user}`,
}

function get(store, key, def) {
  try {
    const v = store.getItem(key)
    return v === null ? def : JSON.parse(v)
  } catch {
    return def
  }
}

function set(store, key, v) {
  try {
    if (v === null || v === undefined) store.removeItem(key)
    else store.setItem(key, JSON.stringify(v))
  } catch {
    // storage blocked: this tab only
  }
}

export const tab = {
  get: (k, d) => get(globalThis.sessionStorage, k, d),
  set: (k, v) => set(globalThis.sessionStorage, k, v),
}

export const shared = {
  get: (k, d) => get(globalThis.localStorage, k, d),
  set: (k, v) => set(globalThis.localStorage, k, v),
}

export const MIN_WIDTH = 340

export function clampWidth(w, viewport) {
  const max = Math.max(MIN_WIDTH, Math.round(viewport * 0.7))
  const n = Number(w)
  return Math.min(max, Math.max(MIN_WIDTH, Number.isFinite(n) ? Math.round(n) : 440))
}

// pageOf is where the question is asked, as the Controller takes it: a
// route, never the page's content - the main page's hash route, or a
// node page's /nodes/<id> and its route.
export function pageOf(loc) {
  const hash = (loc.hash || '').replace(/^#/, '').split('?')[0]
  const m = (loc.pathname || '').match(/^\/nodes\/([A-Za-z0-9_.-]+)\/?/)
  let page = m ? `/nodes/${m[1]}${hash && hash !== '/' ? hash : ''}` : `#${hash || '/'}`
  page = page.replace(/[^A-Za-z0-9/_.=#-]/g, '')
  return page.length > 160 ? page.slice(0, 160) : page
}

// secretsIn names what a message looks like it holds that shouldn't be
// pasted: the Controller removes these before anything leaves, but the
// user is told.
const SECRET_KINDS = [
  ['a private key', /-----BEGIN [A-Z ]*PRIVATE KEY-----/],
  ['a Janus API token', /\bjanus(?:-enroll)?_[0-9a-f]{6,}_[0-9a-f]{16,}\b/],
  ['an API key', /\b(?:sk-(?:ant-)?[A-Za-z0-9_-]{20,}|AIza[0-9A-Za-z_-]{35}|gh[pousr]_[A-Za-z0-9]{36,}|(?:AKIA|ASIA)[A-Z0-9]{16})\b/],
  ['a JSON web token', /\beyJ[A-Za-z0-9_-]{5,}\.eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{8,}/],
  ['a credential header', /\b(?:proxy-)?authorization\s*:\s*\S+/i],
  ['a password', /\b(?:password|passwd|secret|token|api_key)\s*[:=]\s*\S{4,}/i],
  ['a pairing code', /\b(?:[0-9A-HJKMNP-TV-Z]{5}-){3}[0-9A-HJKMNP-TV-Z]{5}\b/],
]

export function secretsIn(text) {
  return SECRET_KINDS.filter(([, re]) => re.test(text || '')).map(([kind]) => kind)
}

// toolTarget is what a tool call names: its node, its query.
export function toolTarget(input) {
  if (!input || typeof input !== 'object') return ''
  return input.node || input.query || input.keyword || input.id || ''
}

// usage formats tokens: 12 345 -> "12.3k".
export function tokens(n) {
  if (!n) return '0'
  if (n < 1000) return String(n)
  if (n < 1e6) return `${(n / 1000).toFixed(n < 10000 ? 1 : 0)}k`
  return `${(n / 1e6).toFixed(1)}M`
}

// questionsOf is what the user asked in a conversation, oldest first, a
// question repeated at once kept once.
export function questionsOf(entries) {
  const out = []
  for (const e of entries || []) {
    if (e.kind === 'user' && e.text && out[out.length - 1] !== e.text) out.push(e.text)
  }
  return out
}

// recall moves through the questions already asked (oldest first), as a
// shell's history does: 'up' an older one, 'down' a newer one, then back
// to what was being written. nav is null while not recalling, else
// { i, draft }. It returns the next { nav, text }, or null when the key
// should do what it does in a text box.
export function recall(asked, nav, text, dir) {
  if (!asked.length) return null
  if (dir === 'up') {
    if (!nav) return { nav: { i: asked.length - 1, draft: text }, text: asked[asked.length - 1] }
    const i = Math.max(0, nav.i - 1)
    return { nav: { ...nav, i }, text: asked[i] }
  }
  if (!nav) return null
  if (nav.i + 1 >= asked.length) return { nav: null, text: nav.draft }
  return { nav: { ...nav, i: nav.i + 1 }, text: asked[nav.i + 1] }
}
