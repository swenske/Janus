// The Controller's screenshots for the docs and the landing page (make
// docs-screenshots - hack/docs-screenshots.sh starts the Controller and
// the nodes). The Controller is set up through its own API: the nodes
// added, labelled, in a fleet, running examples/haproxy/web.cfg, a few
// accounts and tokens, a cluster of two of them. Then each shot of shots.yaml is taken in both
// themes and kept as WebP - rewritten only when it changed.
//
// An image mustn't depend on the machine or the moment that took it, or
// every run would rewrite them all:
// - the pages run on a paused clock (shots.yaml's `clock`), and every
//   time the Controller sends is moved with it, to the minute: the
//   setup happened two minutes before, a token made then expires 90
//   days after;
// - what a container shares with its host - CPUs, memory, kernel, boot
//   time - is shown as shots.yaml's small VM, and the charts' counters
//   are a fixed series, sampled every 5 s of the page's clock - HAProxy's
//   own (show stat) too, shared out between web.cfg's proxies, and the
//   node list's curves; a filesystem on the host's disk is a VM's;
// - fingerprints and token IDs, new at every setup, are fixed ones.
// What might still change can be left out of the comparison (a shot's
// `ignore`); images.mjs says what the comparison tolerates.
//
// A `terminal` shot is janusctl tui's: a frame cmd/janusctl drew from
// made-up samples, laid in a terminal window by terminal.mjs.
import { chromium, request } from 'playwright'
import crypto from 'node:crypto'
import fs from 'node:fs'
import https from 'node:https'
import YAML from 'yaml'
import { diff, toWebp } from './images.mjs'
import { terminalPage } from './terminal.mjs'

const CONTROLLER = process.env.CONTROLLER
const NODES = Object.fromEntries(process.env.NODES.split(',').map((kv) => kv.split('=')))
const MODE = process.env.SHOTS_MODE || 'write'
const THRESHOLD = Number(process.env.SHOTS_THRESHOLD || 0.00015)
const ONLY = (process.env.SHOTS_ONLY || '').split(',').filter(Boolean)
const PASSWORD = 'screenshots-admin-password'
const spec = YAML.parse(fs.readFileSync('shots.yaml', 'utf8'))
const T0 = Date.parse(spec.clock)
const LAZY_MS = 400
// The default kernel track's version: what a VM shows (variants.mk picks
// the track, versions.mk pins it).
const TRACK = fs.readFileSync('/variants.mk', 'utf8').match(/^KERNEL_DEFAULT_TRACK\s*:=\s*(\S+)/m)[1]
const KERNEL = fs.readFileSync('/versions.mk', 'utf8').match(new RegExp(`^KERNEL_${TRACK.toUpperCase()}_VERSION\\s*:=\\s*(\\S+)`, 'm'))[1]
const DPR = 2

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

// --- the Controller, set up through its API ---

const api = await request.newContext({ baseURL: CONTROLLER, ignoreHTTPSErrors: true })
async function call(method, path, body) {
  for (let i = 0; ; i++) {
    let resp
    try {
      resp = await api.fetch(path, { method, data: body })
    } catch (err) {
      if (i > 60) throw err
      await sleep(1000)
      continue
    }
    const text = await resp.text()
    if (!resp.ok()) throw new Error(`${method} ${path}: ${resp.status()} ${text}`)
    return text ? JSON.parse(text) : null
  }
}
async function until(what, fn, seconds = 120) {
  for (let i = 0; i < seconds; i++) {
    if (await fn()) return
    await sleep(1000)
  }
  throw new Error(`waited ${seconds} s for ${what}`)
}

const SETUP = Date.now()
await call('POST', '/api/auth/setup', { password: PASSWORD, mfa_required: 'nobody' })
// The pages as they were: read-write, every action shown (the Read-only
// switch, docs/controller-ui.md "Read-only mode").
await call('PUT', '/api/me/preferences', { pages_open: 'read_write' })
// The fleet first: a node is added by its pairing code into it.
const fleet = await call('POST', '/api/fleet/setup')
const kit = await (await api.get('/api/fleet/recovery-kit')).text()
await call('POST', '/api/fleet/confirm', { kit, passphrase: fleet.passphrase })
const ids = {}
const labels = {
  'edge-par-1': { site: 'par', team: 'web' },
  'edge-par-2': { site: 'par', team: 'web' },
  'edge-par-3': { site: 'par', team: 'api' },
}
for (const [name, ip] of Object.entries(NODES)) {
  const code = fs.readFileSync(`/creds/${name}.code`, 'utf8').trim()
  const node = await call('POST', '/api/nodes', { name, address: `${ip}:9505`, code, labels: labels[name] })
  ids[name] = node.id
}
await until('the nodes to trust the fleet', async () => {
  const f = await call('GET', '/api/fleet')
  return Object.values(ids).every((id) => f.nodes?.[id]?.state === 'trusted')
})
const web = fs.readFileSync('/examples/haproxy/web.cfg', 'utf8')
// edge-par-3 - the Traffic flow's shot - a TCP frontend too, and its logs
// sent to app1's syslog (a log-forward section, hack/docs-screenshots.sh).
const TCP = `
frontend postgres
    mode tcp
    option tcplog
    bind :5432
    default_backend db

backend db
    mode tcp
    default-server check inter 2s fall 3 rise 2
    server db1 10.0.10.11:8080
    server db2 10.0.10.12:8080
`
for (const [name, id] of Object.entries(ids)) {
  await call('POST', `/nodes/${id}/api/haproxy/config`, { config: name === 'edge-par-3' ? web + TCP : web })
  await until('the application servers to be up', async () => {
    const b = await call('GET', `/nodes/${id}/api/haproxy/backends`)
    const servers = (b.backends || []).flatMap((x) => x.servers || [])
    return servers.length > 0 && servers.every((s) => s.state.toLowerCase() === 'up')
  })
}
await call('POST', `/nodes/${ids['edge-par-3']}/api/log-forwarding`, {
  targets: [{ name: 'siem', sources: ['janusd', 'haproxy', 'access', 'events', 'audit'], syslog: { address: '10.0.10.11:601', transport: 'tcp' } }],
})
for (const user of [
  { name: 'alice', role: 'operator', password: 'alice-given-password' },
  { name: 'rita', role: 'reader', password: 'rita-given-password' },
  { name: 'web-dev', role: 'none', password: 'web-dev-given-password', grants: [{ role: 'operator', selector: { team: 'web' }, domains: ['haproxy'] }] },
])
  await call('POST', '/api/users', user)
await call('POST', '/api/tokens', { name: 'terraform', expires_in_days: 90, role: 'operator' })
await call('POST', '/api/tokens', { name: 'ci-haproxy', expires_in_days: 30, role: 'operator', scope: { selector: { team: 'web' }, domains: ['haproxy'] } })
await call('POST', '/api/enroll-tokens', { name: 'rack-3', max_uses: 10, expires_in_days: 7, labels: { site: 'par', team: 'web' } })
// A single sign-on provider: only its settings - nobody signs in through
// it here (docs/guide/sso.md).
await call('PUT', '/api/sso/providers/keycloak', {
  id: 'keycloak',
  name: 'Keycloak',
  preset: 'keycloak',
  enabled: true,
  issuer: 'https://sso.example.com/realms/janus',
  client_id: 'janus',
  client_secret: 'shots-client-secret',
  scopes: ['openid', 'profile', 'email'],
  username_claim: 'preferred_username',
  groups_claim: 'groups',
  mfa: 'janus',
  rules: [
    { group: '/janus-admins', role: 'admin' },
    { group: '/janus-ops', role: 'operator' },
    { group: '/web-team', role: 'operator', selector: { team: 'web' }, domains: ['haproxy'] },
  ],
  sign_in_every_days: 7,
})
// A cluster, edge-par: edge-par-1 and edge-par-2, the first's
// configuration its version 1 (docs/guide/clusters.md); edge-par-3 stays
// alone - its TCP frontend, its log target. A shot's `cluster` is one's
// page.
const clusters = {}
{
  const member = (name) => ({ node_id: ids[name], name, address: NODES[name] })
  const c = await call('POST', '/api/clusters', { name: 'edge-par', source: ids['edge-par-1'], members: [member('edge-par-1'), member('edge-par-2')] })
  await until('the cluster edge-par to be made', async () => {
    const got = await call('GET', `/api/clusters/${c.id}`)
    if (!got.busy && got.error) throw new Error(`the cluster edge-par: ${got.error}`)
    return !got.busy && got.desired === 1
  })
  await call('PATCH', `/api/clusters/${c.id}`, { vars: { 'edge-par-1': { priority: '150' }, 'edge-par-2': { priority: '100' } } })
  clusters['edge-par'] = c.id
}
const session = await api.storageState()
const cookie = session.cookies.map((c) => `${c.name}=${c.value}`).join('; ')
console.log(`shots: the Controller is set up - ${Object.keys(ids).join(', ')} in its fleet, running web.cfg`)

// --- what the pages get: the Controller's answers, normalized ---

const ISO = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)$/
const fakeHex = (key) => crypto.createHash('sha256').update(`janus-shots/${key}`).digest('hex')
// moved maps a real time (ms) to the pages' clock: the setup's start is
// two minutes before T0, and what follows keeps its distance to it,
// floored to the minute - a run a few seconds slower changes nothing.
const moved = (ms) => T0 - 120000 + Math.floor((ms - SETUP) / 60000) * 60000

// icelakeMitigations is the relay's cpu.mitigations for the shots' VM.
function icelakeMitigations() {
  const affected = [
    ['gather_data_sampling', 'Mitigation: Microcode'],
    ['indirect_target_selection', 'Mitigation: Aligned branch/return thunks'],
    ['mmio_stale_data', 'Mitigation: Clear CPU buffers; SMT Host state unknown'],
    ['spec_store_bypass', 'Mitigation: Speculative Store Bypass disabled via prctl'],
    ['spectre_v1', 'Mitigation: usercopy/swapgs barriers and __user pointer sanitization'],
    ['spectre_v2', 'Mitigation: Enhanced / Automatic IBRS; IBPB: conditional; RSB filling; PBRSB-eIBRS: SW sequence; BHI: SW loop, KVM: SW loop'],
  ].map(([name, state]) => ({ name, state, kind: 'mitigated' }))
  return { choice: 'on', counts: { mitigated: affected.length, not_affected: 11 }, affected }
}

// normalize rewrites a JSON answer in place: times moved to the pages'
// clock, the host's values replaced by the VM's, fingerprints fixed.
function normalize(v, key = '') {
  if (Array.isArray(v)) return v.map((x) => normalize(x, key))
  if (v && typeof v === 'object') {
    for (const k of Object.keys(v)) v[k] = normalize(v[k], k)
    if (v.boot_time_unix) v.boot_time_unix = Math.round(T0 / 1000) - spec.node.uptime_seconds
    // A cluster member: the containers' HAProxy runs with no peers
    // section (janusd without -manage-host) - shown as a two-member
    // cluster's on nodes, its one peer up and in sync.
    if ('peers_total' in v && 'applied' in v) Object.assign(v, { peers_up: 1, peers_total: 1, tables_synced: true })
    if (v.kernel_version) v.kernel_version = KERNEL
    if (v.models && v.count) {
      v.count = spec.node.cpus
      v.models = [{ name: spec.node.cpu_model, count: spec.node.cpus }]
      v.max_mhz = spec.node.cpu_mhz
      if (v.cores) Object.assign(v, { cores: spec.node.cpus, sockets: 1 })
      // The VM's Icelake has every instruction set Janus looks for
      // (internal/cpufeatures) - the host's may not.
      for (const f of v.features || []) Object.assign(f, { present: true, missing: undefined })
      if (v.features) v.virtual = true
      // Its kernel, mitigations on: Icelake's flaws as a KVM guest sees
      // them - the host's are its own.
      if (v.mitigations) v.mitigations = icelakeMitigations()
    }
    return v
  }
  if (typeof v === 'string') {
    if (ISO.test(v) && key !== 'published_at') return new Date(moved(Date.parse(v))).toISOString()
    if (/fingerprint/i.test(key) && /^[0-9a-f]{64}$/.test(v)) return fakeHex(key)
    return v
  }
  if (typeof v === 'number') {
    if (key === 'time_ns') return moved(v / 1e6) * 1e6
    if (/_unix$/.test(key) && v > 1e9) return moved(v * 1000) / 1000
  }
  return v
}

// The charts' series: a node serving a steady trickle of requests.
// Sample k is at T0 + 5 k s; counters are the running sums of rates.
const SERIES = (() => {
  const out = []
  let ticks = 0
  let idle = 0
  let reqs = 0
  let rx = 0
  let tx = 0
  for (let k = 0; k < 200; k++) {
    const w = (a, p, ph = 0) => a * Math.sin((2 * Math.PI * k) / p + ph)
    const cpu = 0.07 + w(0.025, 17) + w(0.01, 5, 1)
    const rate = 160 + w(35, 23) + w(12, 7, 2)
    ticks += 5 * 100 * spec.node.cpus
    idle += 5 * 100 * spec.node.cpus * (1 - cpu)
    reqs += rate * 5
    rx += rate * 5 * 620
    tx += rate * 5 * 4100
    out.push({ ticks, idle: Math.round(idle), reqs: Math.round(reqs), rx: Math.round(rx), tx: Math.round(tx), conns: Math.round(38 + w(9, 11)) })
  }
  return out
})()

function metrics(m, k) {
  const s = SERIES[Math.min(k, SERIES.length - 1)]
  m.time_ms = T0 + k * 5000
  if (m.system) Object.assign(m.system, { cpu_total_ticks: s.ticks, cpu_idle_ticks: s.idle, context_switches: 1000 * s.ticks, processes_created: 2817 })
  if (m.memory) Object.assign(m.memory, { total_bytes: spec.node.memory_bytes, available_bytes: 3221225472, cached_bytes: 805306368 })
  if (m.load) Object.assign(m.load, { load1: spec.node.load[0], load5: spec.node.load[1], load15: spec.node.load[2] })
  for (const d of m.network?.devices || []) if (d.name !== 'lo') Object.assign(d, { rx_bytes: s.rx, tx_bytes: s.tx })
  for (const p of m.services?.processes || [])
    Object.assign(p, p.id === 'haproxy' ? { cpu_seconds: s.ticks / 4000, memory_bytes: 41943040 } : { cpu_seconds: s.ticks / 9000, memory_bytes: 29360128 })
  if (m.haproxy)
    Object.assign(m.haproxy, { uptime_seconds: spec.node.uptime_seconds - 600, current_connections: s.conns, cumulative_requests: s.reqs, cumulative_connections: Math.round(s.reqs / 3), idle_percent: 97 })
  return m
}

// The node list's curves (/api/nodes/metrics): two minutes of the same
// series ending at T0, a reading every 2 s (each a step of the series,
// its rates per second), each node's a little apart from the next - only
// what's after since, as the Controller answers.
function nodeMetrics(since) {
  const nodes = {}
  const names = Object.keys(ids).sort()
  for (const [n, name] of names.entries()) {
    const sr = { t: [], cpu: [], req: [], rx: [], tx: [] }
    for (let k = 1; k <= 60; k++) {
      const t = T0 - (60 - k) * 2000
      if (t <= since) continue
      const [a, b] = [SERIES[k + 7 * n], SERIES[k + 7 * n + 1]]
      sr.t.push(t)
      sr.cpu.push(100 * (1 - (b.idle - a.idle) / (b.ticks - a.ticks)) * (1 + 0.3 * n))
      sr.req.push(((b.reqs - a.reqs) / 5) * (1 - 0.25 * n))
      sr.rx.push(((b.rx - a.rx) / 5) * (1 - 0.25 * n))
      sr.tx.push(((b.tx - a.tx) / 5) * (1 - 0.25 * n))
    }
    if (sr.t.length) nodes[ids[name]] = sr
  }
  return { interval_ms: 2000, now_ms: T0, nodes }
}

// Mounts: a filesystem on the build host's disk (a container's root and
// files bound into it) as a VM's would be - the gauges' figures fixed.
function mounts(body) {
  for (const m of body?.mounts || []) {
    if (Number(m.size_bytes) > 64 * 2 ** 20) Object.assign(m, { size_bytes: String(8 * 2 ** 30), available_bytes: String(Math.round(5.9 * 2 ** 30)) })
  }
  return body
}

// HAProxy's counters per proxy and server: the same series, all of it
// through web.cfg's frontend web and backend app, app1 and app2 taking
// about half each - the Traffic flow's pulses -, a quarter more through
// edge-par-3's TCP frontend postgres to db.
const SHARES = { 'web/FRONTEND': 1, 'app/BACKEND': 1, 'app/app1': 0.53, 'app/app2': 0.47, 'postgres/FRONTEND': 0.25, 'db/BACKEND': 0.25, 'db/db1': 0.13, 'db/db2': 0.12 }
function stats(t, k) {
  const s = SERIES[Math.min(k, SERIES.length - 1)]
  const col = Object.fromEntries((t.columns || []).map((c, i) => [c, i]))
  for (const r of t.rows || []) {
    const share = SHARES[`${r[col.pxname]}/${r[col.svname]}`]
    if (!share) continue
    const set = (c, v) => col[c] != null && (r[col[c]] = String(Math.round(v)))
    set('bin', s.rx * share)
    set('bout', s.tx * share)
    set('scur', s.conns * share)
    set('smax', 96 * share)
    set('stot', (s.reqs / 3) * share)
    set('rate', 55 * share)
    set('rate_max', 140 * share)
    if (r[col.svname] === 'FRONTEND') set('req_rate', 160)
    set('hrsp_2xx', s.reqs * share)
  }
  return t
}

// The log targets' counters: a record and 240 bytes each, about as many
// as requests.
function logs(body, k) {
  const s = SERIES[Math.min(k, SERIES.length - 1)]
  for (const t of body?.targets || []) Object.assign(t, { sent: String(Math.round(s.reqs * 1.2)), bytes_sent: String(Math.round(s.reqs * 1.2 * 240)) })
  return body
}

// The API's connections: the Controller's alone - this page comes
// through it -, its calls and bytes at the series' pace, the users it
// acts for the shot's own account, times the clock's.
function clients(body, k) {
  const s = SERIES[Math.min(k, SERIES.length - 1)]
  const ns = (ms) => ms * 1e6
  body.connections = (body?.connections || []).filter((c) => c.controller)
  for (const c of body.connections) {
    Object.assign(c, {
      remote_address: (c.remote_address || '').replace(/:\d+$/, ':40000'),
      opened_unix_ns: ns(T0 - 3 * 3600 * 1000),
      last_call_unix_ns: ns(T0),
      calls: Math.round(s.reqs / 40),
      bytes_received: Math.round(s.reqs * 9),
      bytes_sent: Math.round(s.reqs * 110),
      open_streams: 0,
    })
    c.users = (c.users || []).filter((u) => u.self).map((u) => ({ ...u, calls: Math.round(s.reqs / 40), open_streams: 0, last_call_unix_ns: ns(T0) }))
    c.user_count = c.users.length
  }
  return body
}

// A Server-Sent Events stream: what the real one sends in its first
// second, normalized, then the stream ends - with a day's retry, so the
// page doesn't ask again.
function sseBacklog(path) {
  return new Promise((resolve) => {
    const chunks = []
    const req = https.get(CONTROLLER + path, { rejectUnauthorized: false, headers: { cookie, accept: 'text/event-stream' } }, (res) => {
      res.on('data', (c) => chunks.push(c))
      setTimeout(() => req.destroy(), 1200)
    })
    req.on('error', () => {})
    req.on('close', () => {
      const events = Buffer.concat(chunks)
        .toString('utf8')
        .split('\n\n')
        .filter((e) => e.startsWith('data:'))
        .map((e) => {
          try {
            return 'data: ' + JSON.stringify(normalize(JSON.parse(e.slice(5))))
          } catch {
            return e
          }
        })
      resolve('retry: 86400000\n\n' + events.map((e) => e + '\n\n').join(''))
    })
  })
}

async function newContext(browser, theme, size) {
  const ctx = await browser.newContext({
    ignoreHTTPSErrors: true,
    storageState: session,
    colorScheme: theme,
    reducedMotion: 'reduce',
    locale: 'en-US',
    timezoneId: 'UTC',
    viewport: size,
    deviceScaleFactor: DPR,
  })
  // A node page's sidebar pinned open: the docs show its labels (folded,
  // it's a rail of icons that opens under the pointer).
  // Its charts sampled every 5 s, five minutes shown: the fixed series'
  // pace (the default is 1 s, one minute).
  await ctx.addInitScript(() => {
    localStorage.setItem('janus-sidebar', 'pinned')
    localStorage.setItem('janus-refresh', '5000')
    localStorage.setItem('janus-chart-window', '300000')
  })
  // Paused LAZY_MS short of T0: a view loaded when opened (src/shared/
  // lazy.jsx) comes through React's Suspense, which holds a resolved
  // view back behind a 300 ms timer once its fallback has shown - a
  // timer a paused clock never fires. Each shot runs those LAZY_MS
  // after its navigation, landing on T0 exactly.
  await ctx.clock.install({ time: T0 - 1000 })
  await ctx.clock.pauseAt(T0 - LAZY_MS)
  ctx.metricsServed = 0
  ctx.inFlight = 0
  ctx.statsServed = 0
  ctx.logsServed = 0
  ctx.clientsServed = 0
  await ctx.route(/\/api\//, async (route) => {
    const req = route.request()
    const path = new URL(req.url()).pathname
    if ((req.headers().accept || '').includes('text/event-stream')) {
      return route.fulfill({ status: 200, contentType: 'text/event-stream', body: await sseBacklog(path + new URL(req.url()).search) })
    }
    // Counted until answered: a sample waits for the page's polls to be
    // answered before its clock moves on (the shots' loop).
    ctx.inFlight++
    try {
      return await answer(ctx, route, req, path)
    } finally {
      ctx.inFlight--
    }
  })
  return ctx
}

// answer is the Controller's answer to one of a shot's requests, its
// numbers made the fixed series' (newContext's route).
async function answer(ctx, route, req, path) {
  let resp
  try {
    resp = await route.fetch()
  } catch {
    return route.abort()
  }
  if (!(resp.headers()['content-type'] || '').includes('application/json')) return route.fulfill({ response: resp })
  let body = normalize(await resp.json())
  if (path.endsWith('/api/metrics')) body = metrics(body, ctx.metricsServed++)
  if (path.endsWith('/api/haproxy/stats')) body = stats(body, ctx.statsServed++)
  if (path.endsWith('/api/log-forwarding')) body = logs(body, ctx.logsServed++)
  if (path.endsWith('/api/system/clients')) body = clients(body, ctx.clientsServed++)
  if (path.endsWith('/api/nodes/metrics')) body = nodeMetrics(Number(new URL(req.url()).searchParams.get('since')) || 0)
  if (path.endsWith('/api/system/mounts')) body = mounts(body)
  if (/\/api\/(enroll-)?tokens$/.test(path)) for (const t of body || []) t.id = fakeHex(`token/${t.name}`).slice(0, t.id.length)
  return route.fulfill({ response: resp, json: body })
}

// --- the shots ---

// Text at whole pixels: with subpixel positioning, Chromium draws a
// glyph a fraction of a pixel aside from one launch to the next, and
// runs would differ. Each shot gets a browser of its own too: a second
// page in the same browser did the same. The first launch in a
// container builds the font cache - done here, before any shot.
const launch = () => chromium.launch({ args: ['--disable-font-subpixel-positioning'] })
const lab = await (await (await launch()).newContext()).newPage()
await lab.setContent('<p style="font-family: system-ui">Janus</p><code style="font-family: ui-monospace">janus</code>')

let drifted = 0
let written = 0
for (const shot of spec.shots) {
  if (ONLY.length && !ONLY.includes(shot.id)) continue
  for (const theme of ['light', 'dark']) {
    const browser = await launch()
    const ctx = await newContext(browser, theme, shot.size || spec.size)
    const page = await ctx.newPage()
    const problems = []
    page.on('pageerror', (e) => problems.push(e.message))
    page.on('console', (m) => {
      // The account's preferences (a node page's src/node/nodeCharts.js):
      // a Controller without them answers 404, the page goes on with its
      // defaults.
      if (m.text().startsWith('Failed to load resource') && (m.location().url || '').includes('/api/me/preferences')) return
      if (m.type() === 'error') problems.push(m.text())
    })
    if (shot.terminal) {
      await page.setContent(terminalPage(fs.readFileSync(`/terminal/${shot.terminal}`, 'utf8'), { title: shot.title }))
      await page.evaluate(() => document.fonts.ready)
    } else {
      const base = shot.node ? `/nodes/${ids[shot.node]}/` : '/'
      await page.goto(CONTROLLER + base + (shot.cluster ? `#/clusters/${clusters[shot.cluster]}` : shot.page))
      // The splash (dashboard/frontend/src/shared/Splash.jsx) leaves on
      // the browser's own time - the page's clock stays where it is.
      // React mounts it with the page's first render, which may come
      // after goto returned (a node's page renders once the account's
      // display settings came, src/node/main.jsx): waited for detached
      // before it was there, the splash got in the shot, or the clock
      // moved on before the lazy view's chunk was in and its text never
      // showed (#369). So the first render first, the splash in it.
      await page.locator('#root > *').first().waitFor({ state: 'attached', timeout: 15000 })
      await page.locator('.splash').waitFor({ state: 'detached', timeout: 15000 })
      // To T0: the lazy view's chunk is in by now, Suspense's timer fires.
      await page.clock.runFor(LAZY_MS)
      await page.getByText(shot.wait, { exact: false }).first().waitFor({ timeout: 30000 })
      await page.evaluate(() => document.fonts.ready)
    }
    for (let k = 1; k <= (shot.samples || 0); k++) {
      await page.clock.runFor(5000)
      for (let i = 0; ctx.metricsServed <= k && i < 100; i++) await sleep(50)
      // Every poll answered and read before the clock moves on: an answer
      // read later would be dated by the next sample's time (the Traffic
      // flow's rates are over the time between answers).
      for (let i = 0; ctx.inFlight > 0 && i < 100; i++) await sleep(50)
      await sleep(150)
    }
    await page.clock.runFor(100)
    await page.waitForLoadState('networkidle')
    await page.evaluate(() => document.activeElement?.blur())
    // The pointer out of the page's way: the top bar's right padding -
    // (0, 0) is on a node page's sidebar, which opens under it.
    await page.mouse.move((shot.size || spec.size).width - 1, 0)
    await sleep(300)
    if (problems.length) throw new Error(`${shot.id} (${theme}): ${problems.join('; ')}`)

    const target = shot.crop ? page.locator(shot.crop).first() : page
    const origin = shot.crop ? await target.boundingBox() : { x: 0, y: 0 }
    const ignore = []
    for (const sel of shot.ignore || [])
      for (const box of await Promise.all((await page.locator(sel).all()).map((l) => l.boundingBox())))
        if (box) ignore.push({ x: Math.floor((box.x - origin.x) * DPR), y: Math.floor((box.y - origin.y) * DPR), width: Math.ceil(box.width * DPR), height: Math.ceil(box.height * DPR) })
    const png = await target.screenshot({ type: 'png', animations: 'disabled', caret: 'hide' })
    const webp = await toWebp(lab, png)
    // Its 1x variant, for the site's srcset (docs and landing): never
    // compared - it follows the 2x, written with it.
    const webp1x = await toWebp(lab, png, 1 / DPR)
    await browser.close()

    const name = `${shot.id}-${theme}.webp`
    const name1x = `${shot.id}-${theme}-1x.webp`
    const committed = fs.existsSync(`/screenshots/${name}`) ? fs.readFileSync(`/screenshots/${name}`) : null
    const d = committed ? await diff(lab, committed, webp, { ignore }) : { ratio: 1 }
    const pct = (d.ratio * 100).toFixed(3)
    if (d.ratio <= THRESHOLD) {
      console.log(`  ${name}: unchanged (${pct} % of pixels)`)
      if (MODE !== 'check' && !fs.existsSync(`/screenshots/${name1x}`)) {
        fs.writeFileSync(`/screenshots/${name1x}`, webp1x)
        console.log(`  ${name1x}: new (${Math.round(webp1x.length / 1024)} KiB)`)
      }
      continue
    }
    if (MODE === 'check') {
      drifted++
      fs.writeFileSync(`/drift/${name}`, webp)
      if (d.png) fs.writeFileSync(`/drift/${shot.id}-${theme}.diff.png`, Buffer.from(d.png, 'base64'))
      console.log(`  ${name}: ${committed ? `${pct} % of its pixels changed` : 'new'}`)
    } else {
      written++
      fs.writeFileSync(`/screenshots/${name}`, webp)
      fs.writeFileSync(`/screenshots/${name1x}`, webp1x)
      console.log(`  ${name}: ${committed ? `rewritten, ${pct} % of its pixels changed` : 'new'} (${Math.round(webp.length / 1024)} KiB, ${Math.round(webp1x.length / 1024)} KiB at 1x)`)
    }
  }
}
// A shot gone from shots.yaml leaves no image behind.
const wanted = new Set(spec.shots.flatMap((s) => [`${s.id}-light.webp`, `${s.id}-dark.webp`, `${s.id}-light-1x.webp`, `${s.id}-dark-1x.webp`]))
for (const f of fs.readdirSync('/screenshots').filter((f) => f.endsWith('.webp') && !wanted.has(f))) {
  if (MODE === 'check') {
    drifted++
    console.log(`  ${f}: no shot makes it any more`)
  } else if (!ONLY.length) {
    fs.unlinkSync(`/screenshots/${f}`)
    console.log(`  ${f}: removed - no shot makes it any more`)
  }
}
await lab.context().browser().close()
if (MODE === 'check' && drifted) {
  console.log(`shots: ${drifted} screenshot(s) differ from the committed ones - make docs-screenshots, and look at them`)
  process.exit(1)
}
console.log(MODE === 'check' ? 'shots: every screenshot matches the committed one' : `shots: ${written} written`)
// The site's landing page embeds some of them (site/frontend, @screens).
if (written) console.log('shots: the landing page shows some of them - make site-frontend-build, and commit site/backend/static with them')
