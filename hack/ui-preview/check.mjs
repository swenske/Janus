// hack/ui-preview's pages walked in a browser (hack/ui-preview.sh
// check): every palette in both modes - the sign-in screen, the node
// list (cards and rows), the hypervisors tab, the clusters and cluster
// edge, the Consul tab, and pages of edge-1 - with no page or
// console error, no failed request, no CSP report, and nothing serious
// for axe (WCAG 2 A/AA); a screenshot of each in $OUT. Then what the
// appearance and the sidebar do: a palette chosen in one tab followed by
// another, the T shortcut, no animation frame under "reduce motion", the
// charts moving otherwise, the sidebar opening over the page and pinned;
// cluster edge's recycle form (keeping the member's address too) and
// a member's move to another address, its configuration, the change an
// apply would make, its editor, journal and Let's Encrypt, and the
// new-cluster form. Run by
// hack/ui-preview.sh in the browser image, on the preview's network.
import AxeBuilder from '@axe-core/playwright'
import { chromium } from 'playwright'

const { CONTROLLER, PASSWORD, OUT } = process.env
// Every palette (appearance.js's); PALETTES=a,b for a few.
const PALETTES = (process.env.PALETTES || 'janus,abysse,ayu,catppuccin,dracula,everforest,flexoki,github,gruvbox,kanagawa,night-owl,nightfox,nord,one,rose-pine,solarized,tokyo-night,tomorrow').split(',')
const MODES = ['light', 'dark']
const NODE_PAGES = ['/', '/metrics', '/storage', '/flow', '/network', '/logs', '/events', '/kernel', '/haproxy', '/haproxy/config', '/tools/files', '/system/network', '/system/sysctl', '/system/update']
const problems = []
const browser = await chromium.launch()

async function context(opts = {}, palette = 'janus', mode = 'light') {
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 1440, height: 900 }, colorScheme: mode, reducedMotion: 'reduce', ...opts })
  await ctx.addInitScript(([p, m]) => {
    // A new tab's about:blank has no storage of its own (window.open's
    // noopener): nothing to set there.
    try {
      localStorage.setItem('janus-palette', p)
      localStorage.setItem('janus-theme', m)
    } catch {
      // not this document
    }
  }, [palette, mode])
  return ctx
}

async function signIn(ctx) {
  const r = await ctx.request.post(`${CONTROLLER}/api/auth/login`, { data: { name: 'admin', password: PASSWORD } })
  if (!r.ok()) throw new Error(`sign-in: ${r.status()}`)
}

// Answers a page expects may fail: the sign-in state, and the account's
// preferences (a node page's src/node/nodeCharts.js) - a Controller
// without them answers 404, the page goes on with its defaults.
const mayFail = (url) => url.includes('/api/auth/status') || url.includes('/api/me/preferences')

function watch(page, where) {
  page.on('pageerror', (e) => problems.push(`${where()}: ${e.message}`))
  page.on('console', (m) => {
    if (m.type() === 'error' && m.text().startsWith('Failed to load resource') && mayFail(m.location().url || '')) return
    if (m.type() === 'error' || m.text().includes('[Report Only]')) problems.push(`${where()}: console ${m.type()}: ${m.text()}`)
  })
  page.on('response', (r) => {
    if (r.status() >= 400 && !mayFail(r.url())) problems.push(`${where()}: ${r.status()} ${r.url()}`)
  })
  // What the Content Security Policy blocked (dashboard/backend/
  // security_headers.go): the console says it too, the report says it
  // whatever the console's wording.
  page.on('request', (r) => {
    if (new URL(r.url()).pathname === '/csp-report') problems.push(`${where()}: CSP report ${r.postData()}`)
  })
}

async function settle(page) {
  await page.waitForSelector('.splash', { state: 'detached', timeout: 20000 }).catch(() => {})
  await page.evaluate(() => document.fonts.ready)
  await page.waitForTimeout(1200)
}

// axe on the page, or on what selector picks (include).
async function axe(page, where, include) {
  const builder = new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa'])
  if (include) builder.include(include)
  const res = await builder.analyze()
  for (const v of res.violations) {
    if (v.impact === 'serious' || v.impact === 'critical') problems.push(`${where}: axe ${v.impact} ${v.id} - ${v.nodes.map((n) => n.target.join(' ')).slice(0, 4).join(', ')}`)
  }
}

// The pages as setup.mjs left them - read-write -, even after a check that
// stopped in its read-only part (below).
{
  const ctx = await context()
  await signIn(ctx)
  await ctx.request.put(`${CONTROLLER}/api/me/preferences`, { data: { pages_open: 'read_write' } })
  await ctx.close()
}

let edge1
let edge
for (const palette of PALETTES) {
  for (const mode of MODES) {
    const ctx = await context({}, palette, mode)
    const page = await ctx.newPage()
    let at = ''
    watch(page, () => `${palette}/${mode} ${at}`)
    at = 'sign-in'
    await page.goto(`${CONTROLLER}/`)
    await settle(page)
    await axe(page, `${palette}/${mode} sign-in`)
    await page.screenshot({ path: `${OUT}/${palette}-${mode}-signin.png` })
    await signIn(ctx)
    if (!edge1) edge1 = (await (await ctx.request.get(`${CONTROLLER}/api/nodes`)).json()).find((n) => n.name === 'edge-1').id
    if (!edge) edge = (await (await ctx.request.get(`${CONTROLLER}/api/clusters`)).json()).find((c) => c.name === 'edge').id
    for (const [name, url] of [
      ['nodes', '/'],
      ['hypervisors', '/#/hypervisors'],
      ['clusters', '/#/clusters'],
      ['cluster', `/#/clusters/${edge}`],
      ['letsencrypt', '/#/letsencrypt'],
      ['consul', '/#/consul'],
      ...NODE_PAGES.map((p) => [`node${p.replace(/\//g, '-') || '-'}`, `/nodes/${edge1}/#${p}`]),
    ]) {
      at = name
      await page.goto(`${CONTROLLER}${url}`)
      await settle(page)
      await axe(page, `${palette}/${mode} ${name}`)
      await page.screenshot({ path: `${OUT}/${palette}-${mode}-${name}.png` })
    }
    // The node list as rows.
    at = 'nodes-list'
    await page.evaluate(() => localStorage.setItem('janus-nodes-view', 'list'))
    await page.goto(`${CONTROLLER}/`)
    await settle(page)
    await axe(page, `${palette}/${mode} nodes-list`)
    await page.screenshot({ path: `${OUT}/${palette}-${mode}-nodes-list.png` })
    // The pressed Cards/List button under the pointer: a plain button's
    // hover laid --surface-3 behind its --accent-ink, under 4.5:1 in
    // Nord's dark mode (#869). Past the hover's transition.
    at = 'nodes-list, the pressed button hovered'
    await page.hover('.segmented > button.active')
    await page.waitForTimeout(300)
    await axe(page, `${palette}/${mode} ${at}`, '.segmented')
    await page.mouse.move(0, 0)
    await page.evaluate(() => localStorage.removeItem('janus-nodes-view'))
    // The picker, open.
    at = 'picker'
    await page.goto(`${CONTROLLER}/`)
    await settle(page)
    await page.click('.theme-picker > button')
    await page.waitForTimeout(300)
    await axe(page, `${palette}/${mode} picker`)
    await page.screenshot({ path: `${OUT}/${palette}-${mode}-picker.png` })
    await ctx.close()
  }
}

// A palette chosen in one tab: the node page open in another follows.
{
  const ctx = await context()
  await signIn(ctx)
  const main = await ctx.newPage()
  const node = await ctx.newPage()
  await main.goto(`${CONTROLLER}/`)
  await node.goto(`${CONTROLLER}/nodes/${edge1}/#/`)
  await settle(main)
  await settle(node)
  await main.click('.theme-picker > button')
  await main.click('.tp-palette:has-text("Nord")')
  await main.click('.tp-mode:has-text("Dark")')
  await node.waitForTimeout(300)
  const got = await node.evaluate(() => [document.documentElement.dataset.palette, document.documentElement.dataset.theme])
  if (got.join() !== 'nord,dark') problems.push(`another tab: ${got}`)
  await ctx.close()
}

// The palette shortcut: T the next, shift+T back, nothing while typing,
// nothing once turned off.
{
  const ctx = await context()
  await signIn(ctx)
  const page = await ctx.newPage()
  await page.goto(`${CONTROLLER}/nodes/${edge1}/#/`)
  await settle(page)
  const palette = () => page.evaluate(() => document.documentElement.dataset.palette)
  await page.mouse.move(900, 600)
  await page.keyboard.press('t')
  const next = await palette()
  const said = await page.locator('.tp-said').textContent().catch(() => '')
  await page.keyboard.press('Shift+T')
  const back = await palette()
  await page.goto(`${CONTROLLER}/nodes/${edge1}/#/tools/probe`)
  await settle(page)
  const field = page.locator('input:not([type=checkbox]):not([type=radio])').first()
  await field.click()
  await page.keyboard.type('tt')
  const typing = await palette()
  await page.mouse.click(900, 700)
  await page.click('.theme-picker > button')
  await page.click('.tp-shortcut input')
  await page.keyboard.press('Escape')
  await page.mouse.move(900, 600)
  await page.keyboard.press('t')
  const off = await palette()
  const got = { next, said, back, typing, off }
  if (next !== 'abysse' || !/Abysse/.test(said) || back !== 'janus' || typing !== 'janus' || off !== 'janus') problems.push(`shortcut: ${JSON.stringify(got)}`)
  await ctx.close()
}

// haproxy.cfg's history: the setup's apply made a version over the one
// found when it began; the oldest opens with its diff against the
// running configuration, and an admin is offered to go back to it.
{
  const ctx = await context()
  const page = await ctx.newPage()
  watch(page, () => 'config-history')
  await signIn(ctx)
  await page.goto(`${CONTROLLER}/nodes/${edge1}/#/haproxy/config`)
  await settle(page)
  const buttons = page.locator('.card', { has: page.getByText('History', { exact: true }) }).locator('button[aria-pressed]')
  const versions = await buttons.count()
  // Off the rail: the sidebar opens over the page under the pointer.
  await page.mouse.move(900, 600)
  await buttons.last().click()
  const diff = await page.waitForSelector('.diff', { timeout: 10000 }).then(() => true).catch(() => false)
  // edge-1 is a member of cluster edge, which manages HAProxy there: no
  // going back offered - the node would refuse it -, the lock said.
  const apply = await page.getByRole('button', { name: /Apply this version/ }).count()
  const locked = await page.locator('.cluster-lock', { hasText: 'is managed by cluster edge' }).count()
  if (versions < 2 || !diff || apply !== 0 || locked < 1)
    problems.push(`config history: ${versions} versions, a diff ${diff}, Apply offered ${apply} times, the cluster's lock said ${locked} times`)
  await page.screenshot({ path: `${OUT}/config-history.png`, fullPage: true })
  await ctx.close()
}

// A member of cluster edge says so: its top bar names the cluster and the
// member - a link to the cluster's page -, the Nodes page frames the
// cluster's members under its heading, in cards and as a list.
{
  const ctx = await context()
  const page = await ctx.newPage()
  watch(page, () => 'cluster membership')
  await signIn(ctx)
  await page.goto(`${CONTROLLER}/nodes/${edge1}/#/`)
  await settle(page)
  const badge = page.locator('.topbar .cluster-badge a', { hasText: 'edge · edge-1' })
  const href = (await badge.count()) ? await badge.getAttribute('href') : ''
  if (href !== `/#/clusters/${edge}`) problems.push(`edge-1's top bar: the cluster badge links to '${href}'`)
  await page.goto(`${CONTROLLER}/`)
  await settle(page)
  const group = page.locator('.cluster-group', { has: page.locator('.cluster-heading-name', { hasText: /^edge$/ }) })
  const cards = await group.locator('.node-card-name').allTextContents()
  if (cards.sort().join(',') !== 'edge-1,edge-2') problems.push(`the Nodes page: cluster edge frames ${JSON.stringify(cards)}`)
  await page.evaluate(() => localStorage.setItem('janus-nodes-view', 'list'))
  await page.goto(`${CONTROLLER}/`)
  await settle(page)
  const rows = await page.locator('tbody.cluster-rows', { has: page.locator('.cluster-heading-name', { hasText: /^edge$/ }) }).locator('.node-card-name').allTextContents()
  if (rows.sort().join(',') !== 'edge-1,edge-2') problems.push(`the Nodes list: cluster edge's rows ${JSON.stringify(rows)}`)
  await page.evaluate(() => localStorage.removeItem('janus-nodes-view'))
  await ctx.close()
}

// Cluster edge (setup.mjs): its two members; its configuration - version
// 2, not applied, opens with the change an apply would make -, the
// editor, the journal; and the new-cluster form, offering edge-3 alone.
{
  const ctx = await context()
  const page = await ctx.newPage()
  let at = 'cluster'
  watch(page, () => at)
  await signIn(ctx)
  const look = async (name) => {
    at = name
    await page.waitForTimeout(400)
    await axe(page, name)
    await page.screenshot({ path: `${OUT}/${name}.png`, fullPage: true })
  }
  await page.goto(`${CONTROLLER}/#/clusters/${edge}`)
  await settle(page)
  const members = await page.locator('tbody tr').count()
  if (members !== 2) problems.push(`cluster: ${members} members shown`)
  // The preview's nodes are containers, no machines: recycled into a
  // node picked, never a new machine.
  await page.getByRole('button', { name: 'Recycle' }).first().click()
  await page.waitForSelector('.card-title:has-text("Recycle")')
  if (!(await page.getByRole('radio', { name: /A new machine like it/ }).isDisabled())) problems.push('cluster recycle: a new machine offered for a node that is no machine')
  await look('cluster-recycle')
  // Keeping the member's address (#515): said what happens - a node that
  // is no machine is powered off; no temporary address asked for it.
  await page.getByRole('checkbox', { name: /takes .* address/ }).check()
  const said = await page.locator('form p.muted').last().textContent()
  if (!said.includes('is powered off') || (await page.getByPlaceholder('192.0.2.30/24').count()) !== 0) problems.push(`cluster recycle keeping the address: ${JSON.stringify(said)}`)
  await look('cluster-recycle-keep')
  await page.getByRole('button', { name: 'Cancel' }).click()
  // A member moved to another address: the form, refusing an address
  // without its prefix before anything is sent.
  await page.getByRole('button', { name: 'Address' }).first().click()
  await page.waitForSelector('.card-title:has-text("Move")')
  await page.getByPlaceholder('192.0.2.11/24').fill('10.0.30.40')
  await page.getByRole('button', { name: /^Move / }).click()
  const refused = await page.locator('.card:has(.card-title:has-text("Move"))').textContent()
  if (!refused.includes('CIDR')) problems.push(`cluster readdress: an address without its prefix not refused: ${JSON.stringify(refused.slice(0, 300))}`)
  await look('cluster-readdress')
  await page.getByRole('button', { name: 'Cancel' }).click()
  await page.getByRole('tab', { name: 'Configuration' }).click()
  await page.waitForSelector('.version-list button')
  const versions = await page.locator('.version-list button').count()
  await page.locator('.version-list button', { hasText: 'v2' }).click()
  await page.waitForSelector('.config-view')
  await look('cluster-configuration')
  await page.getByRole('button', { name: 'Apply v2…' }).click()
  const change = await page.waitForSelector('.modal .diff', { timeout: 10000 }).then((d) => d.textContent()).catch(() => '')
  if (versions !== 2 || !change.includes('timeout client 45s')) problems.push(`cluster configuration: ${versions} versions, the change to apply: ${JSON.stringify(change.slice(0, 200))}`)
  await look('cluster-apply')
  await page.getByRole('button', { name: 'Cancel' }).click()
  await page.getByRole('button', { name: 'Edit', exact: true }).click()
  await page.waitForSelector('.editor textarea')
  await look('cluster-edit')
  await page.getByRole('button', { name: 'Cancel' }).click()
  await page.getByRole('tab', { name: 'Journal' }).click()
  await page.waitForSelector('tbody tr')
  const entries = await page.locator('tbody tr').count()
  if (entries < 2) problems.push(`cluster journal: ${entries} entries`)
  await look('cluster-journal')
  // Its Let's Encrypt: edge-1 orders, edge-2 follows; the configuration
  // edge-1's own - not the cluster's yet.
  await page.getByRole('tab', { name: "Let's Encrypt" }).click()
  await page.waitForSelector('.cluster-acme tbody tr')
  const acmeRows = await page.locator('.cluster-acme table').first().locator('tbody tr').allTextContents()
  const acmeText = await page.locator('.cluster-acme').textContent()
  if (!acmeRows.some((r) => r.includes('edge-1') && r.includes('orders')) || !acmeRows.some((r) => r.includes('edge-2') && r.includes('follows edge-1')) || !acmeText.includes('www.example.test'))
    problems.push(`cluster Let's Encrypt: ${JSON.stringify(acmeRows)}`)
  await look('cluster-letsencrypt')
  await page.goto(`${CONTROLLER}/#/clusters`)
  await settle(page)
  await page.getByRole('button', { name: 'New cluster' }).click()
  await page.waitForSelector('form tbody tr')
  const offered = await page.locator('form tbody tr').allTextContents()
  if (offered.length !== 1 || !offered[0].includes('edge-3')) problems.push(`new cluster: offered ${JSON.stringify(offered)}`)
  // No hypervisor in the preview: a cluster of new machines isn't offered.
  if (!(await page.getByRole('radio', { name: /New machines/ }).isDisabled())) problems.push('new cluster: new machines offered without a hypervisor')
  await look('cluster-new')
  await ctx.close()
}

// The recycle form keeping the address and the move form, in the dark
// mode too.
{
  const ctx = await context({}, 'janus', 'dark')
  const page = await ctx.newPage()
  let at = 'cluster forms, dark'
  watch(page, () => at)
  await signIn(ctx)
  await page.goto(`${CONTROLLER}/#/clusters/${edge}`)
  await settle(page)
  await page.getByRole('button', { name: 'Recycle' }).first().click()
  await page.getByRole('checkbox', { name: /takes .* address/ }).check()
  at = 'cluster-recycle-keep-dark'
  await axe(page, at)
  await page.screenshot({ path: `${OUT}/${at}.png`, fullPage: true })
  await page.getByRole('button', { name: 'Cancel' }).click()
  await page.getByRole('button', { name: 'Address' }).first().click()
  await page.waitForSelector('.card-title:has-text("Move")')
  at = 'cluster-readdress-dark'
  await axe(page, at)
  await page.screenshot({ path: `${OUT}/${at}.png`, fullPage: true })
  await ctx.close()
}

// Motion: none under "reduce motion"; the charts' transform moving
// otherwise.
for (const reducedMotion of ['reduce', 'no-preference']) {
  const ctx = await context({ reducedMotion })
  await ctx.addInitScript(() => {
    localStorage.setItem('janus-refresh', '1000')
    window.__frames = 0
    const raf = window.requestAnimationFrame.bind(window)
    window.requestAnimationFrame = (fn) => {
      window.__frames++
      return raf(fn)
    }
  })
  await signIn(ctx)
  const page = await ctx.newPage()
  await page.goto(`${CONTROLLER}/nodes/${edge1}/#/metrics`)
  await settle(page)
  await page.waitForTimeout(4000)
  const transform = () => page.evaluate(() => document.querySelector('.chart svg g[clip-path] > g')?.getAttribute('transform'))
  const before = [await page.evaluate(() => window.__frames), await transform()]
  await page.waitForTimeout(1000)
  const after = [await page.evaluate(() => window.__frames), await transform()]
  if (reducedMotion === 'reduce' && after[0] - before[0] > 0) problems.push(`reduce motion: ${after[0] - before[0]} frames in 1 s`)
  if (reducedMotion !== 'reduce' && (after[0] - before[0] < 20 || before[1] === after[1])) problems.push(`motion: ${after[0] - before[0]} frames, transform ${before[1]} -> ${after[1]}`)
  await ctx.close()
}

// The sidebar: a rail opening over the page, folding when left, opened
// by the keyboard, pinned; a phone's drawer.
{
  const ctx = await context()
  await signIn(ctx)
  const page = await ctx.newPage()
  await page.goto(`${CONTROLLER}/nodes/${edge1}/#/`)
  await settle(page)
  const width = () => page.evaluate(() => document.querySelector('.sidebar').getBoundingClientRect().width)
  const mainLeft = () => page.evaluate(() => document.querySelector('.main').getBoundingClientRect().left)
  await page.mouse.move(900, 500)
  await page.waitForTimeout(500)
  const folded = await width()
  await page.mouse.move(25, 300)
  await page.waitForTimeout(700)
  const hovered = [await width(), await mainLeft()]
  await page.click('a.nav-item[href="#/metrics"]')
  await page.mouse.move(900, 500)
  await page.waitForTimeout(700)
  const left = await width()
  await page.keyboard.press('Tab')
  await page.keyboard.press('Tab')
  await page.waitForTimeout(500)
  const keyboard = await width()
  await page.mouse.move(25, 300)
  await page.waitForTimeout(600)
  await page.click('.rail-pin')
  await page.mouse.move(900, 500)
  await page.waitForTimeout(600)
  const pinned = [await width(), await mainLeft()]
  const got = { folded, hovered, left, keyboard, pinned }
  if (folded !== 56 || hovered[0] !== 236 || hovered[1] !== 56 || left !== 56 || keyboard !== 236 || pinned[0] !== 236 || pinned[1] !== 236) problems.push(`sidebar: ${JSON.stringify(got)}`)
  await ctx.close()
  const phone = await context({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true })
  await signIn(phone)
  const p = await phone.newPage()
  await p.goto(`${CONTROLLER}/nodes/${edge1}/#/`)
  await settle(p)
  await p.click('.nav-toggle')
  await p.waitForTimeout(400)
  const drawer = await p.evaluate(() => document.querySelector('.sidebar').getBoundingClientRect().toJSON())
  if (drawer.left !== 0 || drawer.width < 200) problems.push(`phone drawer: ${JSON.stringify(drawer)}`)
  await p.screenshot({ path: `${OUT}/phone-drawer.png` })
  await phone.close()
}

// Settings, the hypervisors' and machines' lists, a long trust error and
// the enrollment tokens' links. What the preview has none of - a
// hypervisor, a machine, a node out of the fleet - comes from stubbed
// answers (page.route); the account's preferences are put back after.
{
  const ctx = await context()
  await signIn(ctx)
  const page = await ctx.newPage()
  watch(page, () => 'settings and lists')
  // Each PUT replaces them all: the pages stay read-write (setup.mjs).
  const prefs = (body) => ctx.request.put(`${CONTROLLER}/api/me/preferences`, { data: { pages_open: 'read_write', ...body } })
  const counted = (path) => {
    let n = 0
    const on = (r) => {
      if (new URL(r.url()).pathname === path) n++
    }
    page.on('request', on)
    return () => {
      page.off('request', on)
      return n
    }
  }
  // The Settings page.
  await page.goto(`${CONTROLLER}/#/settings`)
  await settle(page)
  await axe(page, 'settings')
  await page.screenshot({ path: `${OUT}/settings.png`, fullPage: true })
  if (!(await page.getByText('HTTPS certificate', { exact: false }).count())) problems.push('settings: no HTTPS certificate for an admin')
  // The warm standby's card (HighAvailability.jsx): a token and the
  // command that pairs a standby with it.
  const ha = page.locator('section.card').filter({ has: page.locator('.card-title', { hasText: /^High availability$/ }) })
  if (!(await ha.count())) problems.push('settings: no High availability card')
  else {
    await ha.getByRole('button', { name: /Add a standby/ }).click()
    await page.waitForTimeout(1000)
    const command = (await ha.getByLabel("The standby's command").inputValue().catch(() => '')) || ''
    if (!/^dashboardd standby -data-dir \/data -peer \S+:\d+ -pair janus-standby_[0-9a-f]{64}_\S+$/.test(command)) problems.push(`settings: no pairing command on the High availability card: ${command || (await ha.innerText()).slice(0, 300)}`)
    await axe(page, 'settings with a pairing token')
    await page.screenshot({ path: `${OUT}/settings-ha.png`, fullPage: true })
    // Paired (answers made up): the witness - where it is, its epoch and
    // whose -, or what to set up when there's none, or why it can't be read.
    const now = () => new Date().toISOString()
    const paired = (witness) => ({
      role: 'active',
      epoch: 2,
      version: 'v2026.11.02',
      name: 'ctl-a',
      register_address: '192.0.2.11:8443',
      standby: { name: 'ctl-b', address: '192.0.2.12:8443', paired_at: now(), cert_sha256: 'ab'.repeat(32) },
      last_copy: { at: now(), version: 'v2026.11.02', from: '192.0.2.12' },
      peer: { checked: now(), role: 'standby', epoch: 2, version: 'v2026.11.02' },
      witness,
    })
    for (const [name, witness, want] of [
      ['consul', { state: 'ok', where: 'consul https://consul.example:8501 key janus/controllers/0123abcd/witness', epoch: 2, holder: 'self', name: 'ctl-a', checked: now() }, /epoch 2, held by this Controller[\s\S]*janus\/controllers\/0123abcd\/witness/],
      ['none', { state: 'none', checked: now() }, /none[\s\S]*set up Consul/],
      ['error', { state: 'error', where: 's3://janus/ctl/janus-controller-0123abcd.witness.json', error: 'S3: AccessDenied (403)', checked: now() }, /unreachable[\s\S]*AccessDenied/],
    ]) {
      await page.route('**/api/ha', (r) => r.fulfill({ json: paired(witness) }))
      await page.reload()
      await settle(page)
      const text = await ha.innerText().catch(() => '')
      if (!want.test(text)) problems.push(`settings: the witness (${name}) on the High availability card: ${text.slice(0, 500)}`)
      if (name === 'consul') await axe(page, 'settings with a standby and its witness')
      await page.unroute('**/api/ha')
    }
    await page.screenshot({ path: `${OUT}/settings-ha-witness.png`, fullPage: true })
  }
  // Node figures off: the Nodes page asks for none, draws none; the
  // charts' box can't be ticked.
  await page.getByLabel(/Node figures/).uncheck()
  await page.waitForTimeout(500)
  if (!(await page.getByLabel(/Node charts/).isDisabled())) problems.push('settings: node charts still offered without the figures')
  await page.goto(`${CONTROLLER}/`)
  await settle(page)
  let stop = counted('/api/nodes/metrics')
  await page.waitForTimeout(6000)
  let n = stop()
  const sparks = await page.locator('.sparks').count()
  if (n !== 0 || sparks !== 0) problems.push(`node figures off: ${n} metrics requests in 6 s, ${sparks} figure blocks`)
  // Figures on, charts off: the figures, no curve.
  await prefs({ node_charts: false })
  await page.reload()
  await settle(page)
  await page.waitForTimeout(3000)
  const figures = await page.locator('.sparks .spark-value').count()
  const curves = await page.locator('.sparks .spark-cell svg, .sparks .spark-cell canvas').count()
  if (!figures || curves) problems.push(`node charts off: ${figures} figures, ${curves} curves`)
  await page.screenshot({ path: `${OUT}/nodes-figures-only.png` })
  // The nodes asked every 5 s, then every 60 s.
  await prefs({ nodes_refresh_seconds: 5 })
  await page.reload()
  await settle(page)
  stop = counted('/api/nodes/status')
  await page.waitForTimeout(11500)
  const fast = stop()
  await prefs({ nodes_refresh_seconds: 60 })
  await page.reload()
  await settle(page)
  stop = counted('/api/nodes/status')
  await page.waitForTimeout(11500)
  const slow = stop()
  if (fast < 2 || slow > 0) problems.push(`nodes refreshed: ${fast} status requests in 11.5 s at 5 s, ${slow} at 60 s`)
  // Traffic in bits, times in UTC: the Nodes page's traffic, a node
  // page's events.
  await prefs({ rate_unit: 'bits', time_zone: 'utc' })
  await page.reload()
  await settle(page)
  await page.waitForTimeout(3000)
  const traffic = await page.locator('.sparks .spark-value').nth(2).textContent()
  await page.goto(`${CONTROLLER}/nodes/${edge1}/#/events`)
  await settle(page)
  const eventTimes = (await page.locator('main').textContent()).match(/\d{1,2}:\d{2}(:\d{2})?\s?(AM|PM)? UTC/g) || []
  if (!/bit\/s$/.test(traffic || '') || !eventTimes.length) problems.push(`bits and UTC: the traffic reads '${traffic}', ${eventTimes.length} times in UTC on edge-1's events`)
  // An admin's floor: 30 s at least - the choices start there, an
  // account at 5 s follows it.
  await prefs({ nodes_refresh_seconds: 5 })
  await ctx.request.put(`${CONTROLLER}/api/settings`, { data: { nodes_refresh_floor_seconds: 30 } })
  const floored = await (await ctx.request.get(`${CONTROLLER}/api/me/preferences`)).json()
  await page.goto(`${CONTROLLER}/#/settings`)
  await settle(page)
  const first = await page.getByLabel('Nodes refreshed every').locator('option').first().textContent()
  if (floored.nodes_refresh_seconds !== 30 || !first.startsWith('30 s')) problems.push(`a 30 s floor: the account at ${floored.nodes_refresh_seconds} s, the first choice '${first}'`)
  await page.screenshot({ path: `${OUT}/settings-floor.png`, fullPage: true })
  await ctx.request.put(`${CONTROLLER}/api/settings`, { data: { nodes_refresh_floor_seconds: 0 } })
  await prefs({})

  // A node whose fleet trust failed with a long error, on a phone: the
  // card holds it.
  const edges = (await (await ctx.request.get(`${CONTROLLER}/api/nodes`)).json()).map((x) => x.id)
  const long = 'latest balancer error: connection error: desc = "transport: Error while dialing: dial tcp 172.16.1.78:9505: connect: connection refused" ' + 'x'.repeat(120)
  await page.route('**/api/fleet', async (route) => {
    const r = await route.fetch()
    const f = await r.json()
    f.nodes = { ...(f.nodes || {}), [edges[0]]: { state: 'error', error: long } }
    await route.fulfill({ response: r, json: f })
  })
  await page.setViewportSize({ width: 360, height: 800 })
  await page.goto(`${CONTROLLER}/`)
  await settle(page)
  const spill = await page.evaluate(() =>
    [...document.querySelectorAll('.node-card')].flatMap((card) => {
      const edge = card.getBoundingClientRect().right + 1
      return [...card.querySelectorAll('*')].filter((e) => e.getBoundingClientRect().right > edge).map((e) => `${e.tagName.toLowerCase()}.${e.className}`)
    }),
  )
  const title = await page.locator('.trust-error').first().getAttribute('title')
  if (spill.length || title !== long) problems.push(`a long trust error at 360 px: ${spill.slice(0, 4).join(', ')} out of its card, its title ${title === long ? 'whole' : 'cut'}`)
  await page.screenshot({ path: `${OUT}/nodes-trust-error-phone.png`, fullPage: true })
  await page.unroute('**/api/fleet')
  await page.setViewportSize({ width: 1440, height: 900 })

  // Add a node → an enrollment token: the card comes into view.
  await page.goto(`${CONTROLLER}/`)
  await settle(page)
  await page.getByRole('button', { name: /Add node/ }).click()
  await page.getByRole('link', { name: /with an enrollment token/ }).click()
  await page.waitForTimeout(800)
  const inView = await page.locator('.scroll-anchor').evaluate((e) => {
    const r = e.getBoundingClientRect()
    return r.top >= 0 && r.top < window.innerHeight
  })
  if (!page.url().endsWith('#/enrollment-tokens') || !inView) problems.push(`Add node → enrollment token: ${page.url()}, the card in view ${inView}`)

  // The hypervisors and machines, as cards and as lists.
  const GiB = 2 ** 30
  const hv = { id: 'hv1', name: 'kvm-par-1', kind: 'libvirt', trusted: true, machines: 1, libvirt: { user: 'janus', host: 'kvm-par-1.example.net', networks: ['default'] } }
  const pve = { id: 'hv2', name: 'pve-par-2', kind: 'proxmox', trusted: true, machines: 0, proxmox: { node: 'pve2', token_id: 'janus@pve!controller', networks: ['vmbr0'] } }
  const status = {
    cpu_percent: 12,
    host: {
      hostname: 'kvm-par-1', hypervisor_version: 'QEMU 10.0.2', library_version: 'libvirt 11.3.0', cpus: 16, cpu_mhz: 2900,
      memory_total: 64 * GiB, memory_free: 20 * GiB,
      storage: { name: 'janus', capacity: 900 * GiB, allocated: 300 * GiB, available: 600 * GiB, active: true },
      networks: [{ name: 'default', active: true }], running_machines: 1,
    },
    machines: { m1: { power: 'running' } },
  }
  const machine = {
    id: 'm1', phase: 'ready', vm_name: 'janus-edge-par-9', hypervisor_name: 'kvm-par-1', node_address: '10.0.10.29:9505',
    error: 'resize: the host keeps 512 MiB free - asked for 4096 MiB with 3200 MiB free',
    spec: { name: 'edge-par-9', hypervisor_id: 'hv1', vcpus: 2, memory_mib: 2048, nics: [{ mac: '52:54:00:00:00:09', name: 'eth0', network: 'default', mode: 'static', addresses: ['10.0.10.29/24'] }] },
    events: [{ time: new Date().toISOString(), message: 'ready: registered as edge-par-9' }],
  }
  await page.route('**/api/hypervisors', (r) => (r.request().method() === 'GET' ? r.fulfill({ json: [hv, pve] }) : r.continue()))
  await page.route('**/api/hypervisors/hv1/status', (r) => r.fulfill({ json: status }))
  await page.route('**/api/hypervisors/hv2/status', (r) => r.fulfill({ json: { error: 'Proxmox: 401 authentication failure' } }))
  await page.route('**/api/machines', (r) => (r.request().method() === 'GET' ? r.fulfill({ json: [machine] }) : r.continue()))
  await page.goto(`${CONTROLLER}/#/hypervisors`)
  await settle(page)
  await page.screenshot({ path: `${OUT}/hypervisors-cards.png`, fullPage: true })
  // A machine's Shut down (#868): asked after a confirmation (axe on
  // it), the card follows the machine until its hypervisor says it's
  // off - then Start.
  {
    let asked = null
    machine.vm_uuid = '0c6f5d3e-9a41-4f8e-b2a7-6d1c0e9f4a21' // its power buttons need a virtual machine
    await page.route('**/api/machines/m1/power', (r) => {
      asked = r.request().postDataJSON()
      status.machines.m1.power = 'off'
      return r.fulfill({ status: 204, body: '' })
    })
    await page.reload()
    await settle(page)
    const card = page.locator('section.node-card', { has: page.locator('.node-card-name', { hasText: 'edge-par-9' }) })
    await card.getByTitle('Shut the node down cleanly (hypervisor)').click({ timeout: 10000 })
    const dialog = page.locator('[role="dialog"]')
    await dialog.waitFor({ timeout: 10000 })
    const said = (await dialog.textContent()).replace(/\s+/g, ' ')
    await axe(page, 'shut down confirmation')
    await page.screenshot({ path: `${OUT}/machine-shutdown-confirm.png` })
    await dialog.getByRole('button', { name: 'Shut down' }).click()
    const started = await card
      .getByRole('button', { name: /Start/ })
      .waitFor({ timeout: 15000 })
      .then(() => true)
      .catch(() => false)
    await page.screenshot({ path: `${OUT}/machine-shutdown-off.png` })
    if (asked?.action !== 'shutdown' || !said.includes('HAProxy drained') || !started)
      problems.push(`machine shut down: asked ${JSON.stringify(asked)}, dialog ${JSON.stringify(said.slice(0, 120))}, Start shown ${started}`)
    status.machines.m1.power = 'running'
    delete machine.vm_uuid
    await page.unroute('**/api/machines/m1/power')
  }
  for (const label of ['Show the hypervisors as', 'Show the machines as']) await page.getByRole('group', { name: label }).getByRole('button', { name: 'List' }).click()
  await page.reload()
  await settle(page)
  await axe(page, 'hypervisors as lists')
  const rows = await page.locator('table.node-table .node-card-name').allTextContents()
  const errors = await page.locator('table.node-table .table-detail .error-box').count()
  if (rows.join(',') !== 'kvm-par-1,pve-par-2,edge-par-9' || errors !== 2) problems.push(`hypervisors as lists, remembered: rows ${JSON.stringify(rows)}, ${errors} error rows`)
  await page.screenshot({ path: `${OUT}/hypervisors-lists.png`, fullPage: true })
  await page.evaluate(() => {
    localStorage.removeItem('janus-hypervisors-view')
    localStorage.removeItem('janus-machines-view')
  })
  await ctx.close()
}

// Read-only mode (#527, docs/controller-ui.md "Read-only mode"): pages
// opening read-only show no action - the main page's tabs and a node's
// pages (edge-3: in no cluster, nothing locked) -, diagnosis and Validate
// stay; the switch turns editing on, a node page opened from the main
// one follows it, and editing ends by itself after the delay without
// activity - not while a confirmation is open. axe in both modes.
{
  const ACTIONS = /^(apply|reload|restart|reboot|shut ?down|power off|upgrade|install|remove|destroy|delete|revoke|approve|reject|add node|add hypervisor|add a|create|new |save|rotate|renew|release|drain|undrain|order|run a backup|back up now|disable|enable|start$|stop$|edit|upload|import$|clear|kill|set |use this|update to|prepare|confirm|trust|recycle|replace)/i
  const ctx = await context()
  await signIn(ctx)
  const put = (body) => ctx.request.put(`${CONTROLLER}/api/me/preferences`, { data: body })
  await put({ pages_open: 'read_only', read_only_after_minutes: 5 })
  try {
    const edge3 = (await (await ctx.request.get(`${CONTROLLER}/api/nodes`)).json()).find((n) => n.name === 'edge-3').id
    const page = await ctx.newPage()
    let at = ''
    watch(page, () => `read-only ${at}`)
    const offered = async () =>
      (await page.locator('main button:visible, main [role="button"]:visible, main a.button:visible').allTextContents())
        .map((t) => t.trim().replace(/\s+/g, ' '))
        .filter((t) => ACTIONS.test(t))
    const switchState = async () => {
      const b = page.locator('button.read-only-switch')
      return (await b.count()) ? `${(await b.textContent()).trim()}/${await b.getAttribute('aria-pressed')}` : 'none'
    }
    const pages = [
      ['nodes', '/'],
      ['clusters', '/#/clusters'],
      ['cluster', `/#/clusters/${edge}`],
      ['hypervisors', '/#/hypervisors'],
      ['tokens', '/#/tokens'],
      ['settings', '/#/settings'],
      ['accounts', '/#/accounts'],
      ['log-forwarding', '/#/log-forwarding'],
      ['letsencrypt', '/#/letsencrypt'],
      ['consul', '/#/consul'],
      ['backups', '/#/backups'],
      ...['/', '/haproxy', '/haproxy/config', '/haproxy/maps', '/haproxy/certificates', '/system/network', '/system/sysctl', '/system/services', '/system/update', '/system/access', '/system/power', '/tools/probe', '/tools/capture', '/apps/janus-exporter'].map((p) => [
        `node${p.replace(/\//g, '-') || '-'}`,
        `/nodes/${edge3}/#${p}`,
      ]),
    ]
    for (const [name, url] of pages) {
      at = name
      await page.goto(`${CONTROLLER}${url}`)
      await settle(page)
      const state = await switchState()
      const shown = await offered()
      // The account's own items stay: Settings' Reset to the defaults.
      const left = shown.filter((t) => !(name === 'settings' && /^reset to the defaults/i.test(t)))
      if (state !== 'Read-only/false' || left.length) problems.push(`read-only ${name}: switch ${state}, actions offered ${JSON.stringify(left)}`)
      await page.screenshot({ path: `${OUT}/read-only-${name}.png`, fullPage: true })
    }
    // Diagnosis and Validate stay.
    for (const [name, url, label] of [
      ['validate', `/nodes/${edge3}/#/haproxy/config`, /^Validate/],
      ['probe', `/nodes/${edge3}/#/tools/probe`, /^(Run|Test|Probe)/],
      ['capture', `/nodes/${edge3}/#/tools/capture`, /^(Start|Capture)/],
      ['check now', `/#/clusters/${edge}`, /^Check now/],
    ]) {
      at = name
      await page.goto(`${CONTROLLER}${url}`)
      await settle(page)
      if (!(await page.getByRole('button', { name: label }).count())) problems.push(`read-only ${name}: no ${label} button`)
    }
    for (const mode of MODES) {
      const c = await context({}, 'janus', mode)
      await signIn(c)
      const p = await c.newPage()
      await p.goto(`${CONTROLLER}/nodes/${edge3}/#/haproxy`)
      await settle(p)
      await axe(p, `read-only ${mode}`)
      await c.close()
    }
    // Editing: the actions come back, and a node page opened from the main
    // page - a new tab - is in edit mode too.
    at = 'editing'
    await page.goto(`${CONTROLLER}/`)
    await settle(page)
    await page.click('button.read-only-switch')
    const addNode = await page.getByRole('button', { name: /^Add node/ }).count()
    const [tab] = await Promise.all([ctx.waitForEvent('page'), page.locator('.node-card', { hasText: 'edge-3' }).getByRole('button', { name: /^Open/ }).click()])
    watch(tab, () => 'read-only opened node page')
    await settle(tab)
    const opened = (await tab.locator('button.read-only-switch').textContent()).trim()
    const carried = new URL(tab.url()).searchParams.has('edit')
    await tab.goto(`${CONTROLLER}/nodes/${edge3}/#/haproxy`)
    await settle(tab)
    const reload = await tab.getByRole('button', { name: /^Reload/ }).count()
    if (await switchState() !== 'Editing/true' || !addNode || opened !== 'Editing' || carried || !reload)
      problems.push(`editing: switch ${await switchState()}, Add node ${addNode}, the node page opened ${opened} (address kept: ${carried}), Reload ${reload}`)
    await tab.close()
    // Back to read-only after 5 min without activity - not while a
    // confirmation is open (the clock moved by Playwright).
    {
      const c = await context()
      await signIn(c)
      const p = await c.newPage()
      watch(p, () => 'read-only delay')
      await p.clock.install()
      await p.goto(`${CONTROLLER}/nodes/${edge3}/#/haproxy`)
      await settle(p)
      await p.click('button.read-only-switch')
      // Stop asks first: its confirmation stays open over the delay, then
      // Cancel - HAProxy keeps running.
      await p.getByRole('button', { name: /^Stop/ }).first().click({ timeout: 10000 }).catch(() => {})
      const dialog = await p.locator('[role="dialog"]').count()
      await p.clock.fastForward('06:00')
      await p.waitForTimeout(500)
      const during = (await p.locator('button.read-only-switch').textContent()).trim()
      await p.locator('[role="dialog"]').getByRole('button', { name: 'Cancel' }).click({ timeout: 10000 }).catch(() => {})
      await p.clock.fastForward('04:00')
      await p.waitForTimeout(500)
      const soon = (await p.locator('button.read-only-switch').textContent()).trim()
      await p.clock.fastForward('02:00')
      await p.waitForTimeout(500)
      const after = (await p.locator('button.read-only-switch').textContent()).trim()
      const said = await p.locator('.toast', { hasText: 'Back to read-only after 5 min without activity' }).count()
      const reloadAfter = await p.getByRole('button', { name: /^Reload/ }).count()
      if (!dialog || during !== 'Editing' || soon !== 'Editing' || after !== 'Read-only' || !said || reloadAfter)
        problems.push(`read-only delay: dialog ${dialog}, during it ${during}, 4 min after ${soon}, 6 min after ${after} (said ${said}, Reload ${reloadAfter})`)
      await p.screenshot({ path: `${OUT}/read-only-back.png` })
      await c.close()
    }
  } catch (err) {
    problems.push(`read-only: ${err.message.split('\n')[0]}`)
  } finally {
    await put({ pages_open: 'read_write' })
    await ctx.close()
  }
}

await browser.close()
if (problems.length) {
  console.log(problems.join('\n'))
  process.exit(1)
}
console.log(`ui-preview check: ${PALETTES.length} palettes × 2 modes, ${NODE_PAGES.length + 7} pages each, the appearance, its shortcut, motion, the sidebar, a cluster, Settings and the hypervisors' lists - no problem`)
