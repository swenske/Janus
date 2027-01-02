import { compareRelease } from './releases.js'
import { hunks, lineDiff } from './shared/diff.js'
import { fmtDateTime } from './shared/units.js'

// What the Clusters page (Clusters.jsx) works out by itself - tested in
// clusters.test.js. The clusters' API: docs/guide/clusters.md.

// The domains a cluster may manage on its members, in an apply's order,
// and the file of a version that configures each.
export const DOMAINS = [
  { id: 'haproxy', label: 'HAProxy configuration', file: 'haproxy.cfg' },
  { id: 'files', label: 'HAProxy files', file: null },
  { id: 'acme', label: "Let's Encrypt", file: 'letsencrypt.json' },
  { id: 'firewall', label: 'Firewall', file: 'firewall.nft' },
  { id: 'security', label: 'Security', file: 'security.json' },
  { id: 'waf', label: 'WAF', file: 'waf.json' },
  { id: 'vrrp', label: 'VRRP', file: 'keepalived.conf' },
  { id: 'bgp', label: 'BGP', file: 'bird.conf' },
]

const LABEL = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/
const CLUSTER = /^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$/
const VAR = /^[A-Za-z_][A-Za-z0-9_]{0,63}$/

// memberDefaults are a node's member name and address as far as they can
// be guessed: its name as a label, and the address the Controller reaches
// it at - unless that's a loopback, which the other members can't use.
export function memberDefaults(node) {
  let name = String(node?.name || '')
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 63)
  if (!LABEL.test(name)) name = ''
  let address = ''
  const m = /^\[?([^\]]+?)\]?:\d+$/.exec(node?.address || '')
  if (m && !/^(127\.|0\.0\.0\.0$|::1?$|localhost$)/.test(m[1])) address = m[1]
  return { name, address }
}

// clusterNameError is why name can't be a cluster's, '' when it can.
export function clusterNameError(name) {
  if (!name) return 'a name'
  return CLUSTER.test(name) ? '' : 'lowercase letters, digits and dashes, 32 at most'
}

// memberNameError is why name can't be a member's, '' when it can.
export function memberNameError(name) {
  if (!name) return 'a name'
  return LABEL.test(name) ? '' : 'lowercase letters, digits and dashes'
}

// CIDR is an address with its prefix length, IPv4 or IPv6 - roughly:
// the Controller checks it.
const CIDR = /^(\d{1,3}(\.\d{1,3}){3}\/\d{1,2}|[0-9a-fA-F:]*:[0-9a-fA-F:.]*\/\d{1,3})$/

// temporaryAddressError is why s can't be a recycled machine's address
// until it takes its member's - CIDR, or dhcp -, '' when it can.
export function temporaryAddressError(s) {
  if (!s) return 'a temporary address'
  if (s.toLowerCase() === 'dhcp' || CIDR.test(s)) return ''
  return 'an address in CIDR form (192.0.2.30/24), or dhcp'
}

// parseAddressing is a member's new addressing (POST
// /api/clusters/{id}/members/{name}/address) from the form: addresses
// separated by spaces, commas or lines - the first the member's -, and
// the gateways. It throws what's wrong.
export function parseAddressing(text, gateway, gateway6) {
  const addresses = String(text || '')
    .split(/[\s,]+/)
    .filter(Boolean)
  if (addresses.length === 0) throw new Error('at least the member’s address, in CIDR form (192.0.2.11/24)')
  for (const a of addresses) if (!CIDR.test(a)) throw new Error(`${a}: an address in CIDR form (192.0.2.11/24)`)
  const out = { addresses }
  if (gateway?.trim()) out.gateway = gateway.trim()
  if (gateway6?.trim()) out.gateway6 = gateway6.trim()
  return out
}

// health is a cluster's badge.
export function health(c) {
  if (c.busy || c.phase) return { tone: 'info', label: c.phase || 'working', busy: true }
  if (c.error) return { tone: 'danger', label: 'failed' }
  if (c.problems?.length) return { tone: 'warn', label: `${c.problems.length} to look at` }
  return { tone: 'ok', label: 'in sync' }
}

// domainsOf are the domains a version's files configure.
export function domainsOf(paths) {
  const found = new Set()
  for (const p of paths || []) {
    if (p.startsWith('files/')) found.add('files')
    for (const d of DOMAINS) if (d.file === p) found.add(d.id)
  }
  return DOMAINS.map((d) => d.id).filter((d) => found.has(d))
}

// versionChanges is what to's files change from from's, by path:
// [{path, kind: added | removed | changed, diff}] - each diff hunks of
// lines (DiffView).
export function versionChanges(from, to) {
  const out = []
  const paths = [...new Set([...Object.keys(from || {}), ...Object.keys(to || {})])].sort()
  for (const path of paths) {
    const a = from?.[path]
    const b = to?.[path]
    if (a === b) continue
    const kind = a === undefined ? 'added' : b === undefined ? 'removed' : 'changed'
    out.push({ path, kind, diff: hunks(lineDiff(a ?? '', b ?? '')) })
  }
  return out
}

// varsText is a member's variables as "key=value" lines; parseVars reads
// them back, and throws on what isn't one.
export function varsText(vars) {
  return Object.keys(vars || {})
    .sort()
    .map((k) => `${k}=${vars[k]}`)
    .join('\n')
}

export function parseVars(text) {
  const out = {}
  for (const raw of String(text).split('\n')) {
    const line = raw.trim()
    if (!line || line.startsWith('#')) continue
    const i = line.indexOf('=')
    if (i <= 0) throw new Error(`"${line}": one key=value a line`)
    const key = line.slice(0, i).trim()
    if (!VAR.test(key)) throw new Error(`"${key}": letters, digits and _, starting with a letter`)
    out[key] = line.slice(i + 1).trim()
  }
  return out
}

// pathError is why path can't be a version's file, '' when it can.
export function pathError(path) {
  if (DOMAINS.some((d) => d.file === path)) return ''
  if (/^files\/[A-Za-z0-9_][A-Za-z0-9._-]{0,99}(\/[A-Za-z0-9_][A-Za-z0-9._-]{0,99})?$/.test(path)) return ''
  return 'haproxy.cfg, keepalived.conf, bird.conf, firewall.nft, letsencrypt.json, security.json, waf.json, or files/NAME'
}

// TEMPLATES are the files of a version rendered for each member
// (internal/clusters versions.go): the others are the same on all.
export const TEMPLATES = ['keepalived.conf', 'bird.conf', 'firewall.nft']

// SECURITY_FILE is a version's security policy (the security domain);
// SECRET_MASK what it carries where a list's credential goes - a version
// never holds one (internal/clusters security.go).
export const SECURITY_FILE = 'security.json'
export const SECRET_MASK = '********'

// credentialLists are the lists of a security policy (a version's
// security.json, as text) that take a credential - a header -, in the
// policy's order, each once. None for a text that isn't a policy: the
// Controller says what's wrong with it when the version is saved.
export function credentialLists(text) {
  let policy
  try {
    policy = JSON.parse(text || '')
  } catch {
    return []
  }
  const out = []
  for (const l of Array.isArray(policy?.lists) ? policy.lists : []) {
    if (l && typeof l === 'object' && l.header && typeof l.name === 'string' && l.name && !out.includes(l.name)) out.push(l.name)
  }
  if (policy?.fetch?.proxy?.password) out.push(PROXY_CREDENTIAL)
  return out
}

// PROXY_CREDENTIAL names the password of the proxy the lists come
// through, among the lists' credentials (security.ProxySecret).
export const PROXY_CREDENTIAL = 'fetch.proxy'

// securityCredentials are the credentials of a cluster's security lists
// as its page lists them: the lists the version shown asks one for
// (asked: credentialLists of its security.json), those the Controller
// says the cluster lacks (its view's security_secrets_missing: what its
// newest version asks for - the one the next apply sends -, else the one
// its members run; said once the cluster manages the policy), those it
// holds (security_secrets) - each once, the asked ones first.
// [{list, held, shown, lacking}]: held - the cluster has it; shown - the
// version shown asks for it; lacking - the Controller says it is missing.
export function securityCredentials(cluster, asked) {
  const held = cluster?.security_secrets || []
  const missing = cluster?.security_secrets_missing || []
  const names = [...new Set([...(asked || []), ...missing, ...[...held].sort()])]
  return names.map((list) => ({ list, held: held.includes(list), shown: (asked || []).includes(list), lacking: missing.includes(list) }))
}

// when is a time as the reader reads it, "-" for none.
export function when(t) {
  return t && !String(t).startsWith('0001') ? fmtDateTime(t) : '-'
}

// groupByCluster lays the nodes out by cluster for the Nodes page: each
// cluster that has members among them, in the clusters' order, its
// members in the nodes' order; then the nodes in none (cluster null).
// Without clusters, one group of every node.
export function groupByCluster(nodes, clusters) {
  const of = new Map()
  for (const c of clusters || []) for (const m of c.members || []) if (m.node_id) of.set(m.node_id, c)
  const groups = []
  for (const c of clusters || []) {
    const members = (nodes || []).filter((n) => of.get(n.id) === c)
    if (members.length) groups.push({ cluster: c, nodes: members })
  }
  const rest = (nodes || []).filter((n) => !of.has(n.id))
  if (rest.length || !groups.length) groups.push({ cluster: null, nodes: rest })
  return groups
}

// versionOf says which version a cluster's members run against the one
// it wants: "v2", or "v1 → v2" while some run another.
export function versionOf(c) {
  const applied = [...new Set((c.members || []).map((m) => m.state?.applied).filter((v) => v))]
  if (!c.desired) return ''
  if (applied.length === 1 && applied[0] === c.desired) return { label: `v${c.desired}`, tone: '' }
  return { label: `${applied.length ? applied.map((v) => `v${v}`).join('/') : 'none'} → v${c.desired}`, tone: 'warn' }
}

// RELEASE_RE is a Janus release's version: what an update goes to.
const RELEASE_RE = /^v\d{4}\.\d{2}\.\d{2}(-\d+)?$/

// releaseError says what's wrong with a release typed for an update.
export function releaseError(v) {
  return RELEASE_RE.test(v || '') ? '' : 'a release: vYYYY.MM.DD or vYYYY.MM.DD-N'
}

// upgradeRows are cluster c's members as an update to release target
// shows them: each one's release, whether it runs target already (it is
// skipped), and its update's stage while one runs.
export function upgradeRows(c, target) {
  return c.members.map((m) => ({
    name: m.name,
    release: m.state?.release || '',
    onTarget: !!target && m.state?.release === target,
    stage: m.state?.stage || '',
  }))
}

// KEEP is an update's choice left to each member's own image.
export const KEEP = 'keep'

const sorted = (xs) => [...(xs || [])].sort()
const sameList = (a, b) => a.length === b.length && a.every((x, i) => x === b[i])

// sharedImage is the image every member runs (GET .../upgrade-options'
// images: extensions, haproxy, kernel, cpu_mitigations), or null when
// they differ or one isn't known. The update's choice of another image
// starts from it.
export function sharedImage(images) {
  if (!images?.length || images.some((i) => i.error)) return null
  const of = (i) => ({ extensions: sorted(i.extensions), haproxy: i.haproxy || '', kernel: i.kernel || '', cpu_mitigations: i.cpu_mitigations || '' })
  const first = of(images[0])
  const same = images.every((i) => JSON.stringify(of(i)) === JSON.stringify(first))
  return same ? first : null
}

// imageRequest is what an update sends to change the members' image:
// only what differs from what they run (shared, null when unknown) -
// what it leaves out, each member keeps. exts: the extensions picked,
// null while untouched; haproxy, kernel: KEEP, '' (the release's
// default, followed) or a branch/track; mitigations: KEEP, 'on' or 'off'.
// The page used to send the list as it showed it - empty until ticked:
// every member would have been rebuilt without its extensions.
export function imageRequest(shared, { exts, haproxy, kernel, mitigations }) {
  const body = {}
  if (exts !== null && !(shared && sameList(sorted(exts), shared.extensions))) body.extensions = sorted(exts)
  if (haproxy !== KEEP && !(shared && haproxy === shared.haproxy)) body.haproxy = haproxy
  if (kernel !== KEEP && !(shared && kernel === shared.kernel)) body.kernel = kernel
  if (mitigations === 'off' && !(shared && shared.cpu_mitigations === 'off')) body.cpu_mitigations = 'off'
  if (mitigations === 'on' && !(shared && shared.cpu_mitigations !== 'off')) body.cpu_mitigations = ''
  return body
}

// imageChanges says what an image request does to the members (shared:
// what they run, null when unknown) - the confirmation's lines; warn:
// what they lose.
export function imageChanges(shared, body) {
  const out = []
  if (body.extensions) {
    if (shared) {
      const added = body.extensions.filter((x) => !shared.extensions.includes(x))
      const removed = shared.extensions.filter((x) => !body.extensions.includes(x))
      if (added.length) out.push({ text: `Extensions added: ${added.join(', ')}` })
      if (removed.length) out.push({ text: `Extensions removed: ${removed.join(', ')} - their services go, and what they configure`, warn: true })
    } else {
      out.push({ text: `Extensions, on every member: ${body.extensions.join(', ') || 'none'}`, warn: true })
    }
  }
  if ('haproxy' in body) out.push({ text: body.haproxy ? `HAProxy ${body.haproxy}` : 'HAProxy: the newest LTS branch, following it' })
  if ('kernel' in body) out.push({ text: body.kernel ? `The ${body.kernel} kernel` : 'The release’s default kernel track' })
  if ('cpu_mitigations' in body) out.push(body.cpu_mitigations === 'off' ? { text: 'CPU mitigations off', warn: true } : { text: 'CPU mitigations on' })
  return out
}

// behindLatest are the members of cluster c on a release older than
// latest - an update to offer.
export function behindLatest(c, latest) {
  if (!latest) return []
  return c.members.filter((m) => compareRelease(latest, m.state?.release) === 1).map((m) => m.name)
}

// STAGES says a member's update's stage (internal/clusters Stage*).
export const STAGES = { draining: 'draining', 'handing over': 'serving its connections out', updating: 'updating', rebooting: 'rebooting', 'learning tables': 'learning its tables' }

// ACME_WAYS: how a member reaches the CA (its status's path_mode), in
// the Let's Encrypt tab's words.
export const ACME_WAYS = {
  direct: 'directly',
  proxy: 'through a proxy',
  controller_relay: 'through this Controller',
  controller_ordered: 'ordered by this Controller',
  unspecified: 'directly (an older release)',
}

// acmeCertStates is certificate name's state on each member of a
// cluster's Let's Encrypt view (/api/clusters/<id>/letsencrypt):
// [{member, state, serial}], '-' where a member doesn't have it.
export function acmeCertStates(view, name) {
  return (view?.members || []).map((m) => {
    const c = (m.certificates || []).find((x) => x.name === name)
    return { member: m.name, state: c ? c.state || '-' : '-', serial: c?.serial || '' }
  })
}

// acmeInStep: every member that has the extension serves what the
// orderer does - the same serial for each of its certificates.
export function acmeInStep(view) {
  const orderer = (view?.members || []).find((m) => m.name === view?.orderer)
  if (!orderer) return true
  return (view.members || [])
    .filter((m) => m.state === 'running' && m.name !== orderer.name)
    .every((m) => (orderer.certificates || []).every((c) => !c.serial || (m.certificates || []).some((x) => x.name === c.name && x.serial === c.serial)))
}

// pathCheckSummary is a cluster's way to the CA tried on every member
// (/api/clusters/<id>/letsencrypt/check-path) as a node's test reads:
// ok when every member reached the CA, the first one's directory and
// way, the slowest's time, each failing member's reason - and every
// member's line.
export function pathCheckSummary(r) {
  const members = (r?.members || []).map((m) => ({
    member: m.member,
    ok: !m.error && !!m.result?.ok,
    text: m.error || (m.result?.ok ? `${m.result.milliseconds || 0} ms` : m.result?.error || 'failed'),
  }))
  const first = (r?.members || []).find((m) => m.result?.directory)?.result || {}
  const failing = members.filter((m) => !m.ok)
  return {
    ok: members.length > 0 && failing.length === 0,
    directory: first.directory || '',
    via: first.via || '',
    milliseconds: Math.max(0, ...(r?.members || []).map((m) => m.result?.milliseconds || 0)),
    error: failing.map((m) => `${m.member}: ${m.text}`).join('; '),
    members,
  }
}
