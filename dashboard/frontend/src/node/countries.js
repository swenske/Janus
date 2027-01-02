// The rules by country of the security extension's page (views/security/
// Countries.jsx, docs/guide/security-extension.md "By country"): the
// codes, a rule's words, the policy a form's rule makes, the lines a
// frontend takes - pure, held by npm test (countries.test.js).
import { countryName } from './places.js'

// The codes of ISO 3166-1, what the default source has files for.
export const CODES = (
  'ad ae af ag ai al am ao aq ar as at au aw ax az ba bb bd be bf bg bh bi bj bl bm bn bo bq br bs bt bv bw by bz ca cc cd cf cg ch ci ck cl cm cn co cr cu cv cw cx cy cz ' +
  'de dj dk dm do dz ec ee eg eh er es et fi fj fk fm fo fr ga gb gd ge gf gg gh gi gl gm gn gp gq gr gs gt gu gw gy hk hm hn hr ht hu id ie il im in io iq ir is it je jm jo jp ' +
  'ke kg kh ki km kn kp kr kw ky kz la lb lc li lk lr ls lt lu lv ly ma mc md me mf mg mh mk ml mm mn mo mp mq mr ms mt mu mv mw mx my mz na nc ne nf ng ni nl no np nr nu nz om ' +
  'pa pe pf pg ph pk pl pm pn pr ps pt pw py qa re ro rs ru rw sa sb sc sd se sg sh si sj sk sl sm sn so sr ss st sv sx sy sz tc td tf tg th tj tk tl tm tn to tr tt tv tw tz ' +
  'ua ug um us uy uz va vc ve vg vi vn vu wf ws ye yt za zm zw'
).split(' ')

export const nameOf = (code) => countryName(String(code).toUpperCase())

// named is countries by name, in the names' order: "Belgium, France", the
// first ones and how many more past max.
export function named(codes, max = 8) {
  const names = codes.map(nameOf).sort((a, b) => a.localeCompare(b))
  return names.length > max ? `${names.slice(0, max).join(', ')} and ${names.length - max} more` : names.join(', ')
}

// matching are the countries a typed text names, but the ones chosen: by
// code, or by any part of the name.
export function matching(text, chosen) {
  const q = text.trim().toLowerCase()
  return CODES.filter((c) => !chosen.includes(c) && (!q || c === q || nameOf(c).toLowerCase().includes(q))).sort((a, b) => (b === q) - (a === q) || nameOf(a).localeCompare(nameOf(b)))
}

// parsePorts reads "443, 6690": null when something isn't a port.
export function parsePorts(text) {
  const out = []
  for (const t of String(text || '').split(/[\s,;]+/).filter(Boolean)) {
    const n = Number(t)
    if (!Number.isInteger(n) || n < 1 || n > 65535) return null
    if (!out.includes(n)) out.push(n)
  }
  return out.sort((a, b) => a - b)
}

export const EMPTY = { name: '', scope: 'node', only: false, countries: [], ports: '', every: false, block: false }

// formOf is a policy's rule as the form edits it.
export function formOf(rule) {
  return {
    name: rule.name,
    scope: rule.scope,
    only: !!rule.only?.length,
    countries: [...(rule.only?.length ? rule.only : rule.refuse || [])],
    ports: (rule.ports || []).join(', '),
    every: !!rule.every_port,
    block: rule.action === 'block',
  }
}

// ruleOf is the policy's rule a form makes, its keys in the node's order.
export function ruleOf(form) {
  const ports = form.scope === 'node' ? parsePorts(form.ports) || [] : []
  const codes = [...form.countries].sort()
  return {
    name: form.name.trim(),
    scope: form.scope,
    ...(form.only ? { only: codes } : { refuse: codes }),
    ...(ports.length ? { ports } : {}),
    ...(form.scope === 'node' && form.only && !ports.length && form.every ? { every_port: true } : {}),
    action: form.block ? 'block' : 'observe',
  }
}

// missing says what a form lacks before the node can be asked; '' when
// nothing. The node checks everything else, in its own words.
export function missing(form) {
  if (!/^[a-z0-9][a-z0-9-]{0,31}$/.test(form.name.trim())) return 'a name: lowercase letters, digits and dashes'
  if (!form.countries.length) return 'at least one country'
  if (form.scope !== 'node') return ''
  const ports = parsePorts(form.ports)
  if (!ports) return 'ports from 1 to 65535, separated by commas'
  if (form.only && !ports.length && !form.every) return 'the ports the rule is for, or that every port is meant'
  return ''
}

const write = (policy) => JSON.stringify(policy, null, 2) + '\n'

// rulesOf are a policy's rules, as written; [] for a text that isn't one.
export function rulesOf(text) {
  try {
    return JSON.parse(text)?.countries?.rules || []
  } catch {
    return []
  }
}

// withRule is a policy's text with a rule put in place of the one named
// was ('' for a new one, at the end).
export function withRule(text, was, rule) {
  const policy = JSON.parse(text)
  const rules = [...(policy.countries?.rules || [])]
  const at = was ? rules.findIndex((r) => r.name === was) : -1
  if (at >= 0) rules[at] = rule
  else rules.push(rule)
  return write({ ...policy, countries: { ...policy.countries, rules } })
}

// withoutRule takes a rule out; the last one leaves no section - unless
// it says where the addresses come from, which is kept.
export function withoutRule(text, name) {
  const policy = JSON.parse(text)
  const { rules = [], ...others } = policy.countries || {}
  const left = rules.filter((r) => r.name !== name)
  const { countries: _, ...rest } = policy
  if (left.length) return write({ ...policy, countries: { ...others, rules: left } })
  return write(Object.keys(others).length ? { ...policy, countries: { ...others, rules: [] } } : rest)
}

// reach says what a rule applies to.
export function reach(rule) {
  if (rule.scope === 'frontend') return rule.frontends?.length ? rule.frontends.join(', ') : ''
  return rule.ports?.length ? `port${rule.ports.length > 1 ? 's' : ''} ${rule.ports.join(', ')}` : 'every service'
}

// byCountry pairs the two families of each country the node has data of.
export function byCountry(data) {
  const rows = new Map()
  for (const d of data || []) {
    const row = rows.get(d.country) || { code: d.country, name: nameOf(d.country), lists: [] }
    row[d.family === 6 ? 'six' : 'four'] = d
    row.lists.push(d.list)
    rows.set(d.country, row)
  }
  return [...rows.values()].sort((a, b) => a.name.localeCompare(b.name))
}

// countryState is a country's state in a word: its first failure, what it
// waits for, or ok.
export function countryState(row) {
  const both = [row.four, row.six].filter(Boolean)
  const error = both.find((d) => d.error)
  if (error) return { text: `IPv${error.family}: ${error.error}`, tone: 'danger', error: true }
  if (both.some((d) => d.wanted)) return { text: 'waiting to be given it', tone: 'warn' }
  if (both.some((d) => !d.fetched_at_unix)) return { text: 'not fetched yet', tone: 'warn' }
  return { text: 'ok', tone: 'ok' }
}

const COUNTRIES_MAP = '/etc/haproxy/janus-security/countries.map'
const RULES_MAP = '/etc/haproxy/janus-security/country-rules.map'

// httpLines and tcpLines are the lines of examples/security/
// haproxy-countries.cfg, for a rule - and for one host name, when given.
export function httpLines(rule, host) {
  const count = `proc.janus_country_${rule.replaceAll('-', '_')}`
  return `# security: the client's country, and what the rule "${rule}" says of it.
http-request set-var-fmt(txn.janus_country) "${rule}:%[src,map_ip(${COUNTRIES_MAP},--)]"${host ? ` if { req.hdr(host),field(1,:) -i ${host} }` : ''}
http-request set-var(txn.janus_country) var(txn.janus_country),map_beg(${RULES_MAP},pass)
# security: counted, then refused when the rule blocks.
http-request set-var(${count}) var(${count},0),add(1) if { var(txn.janus_country) -m str observe refuse }
http-request deny deny_status 403 if { var(txn.janus_country) -m str refuse }`
}

export function tcpLines(rule, event = 'connection') {
  const count = `proc.janus_country_${rule.replaceAll('-', '_')}`
  return `# security
tcp-request ${event} set-var-fmt(sess.janus_country) "${rule}:%[src,map_ip(${COUNTRIES_MAP},--)]"
tcp-request ${event} set-var(sess.janus_country) var(sess.janus_country),map_beg(${RULES_MAP},pass)
tcp-request ${event} set-var(${count}) var(${count},0),add(1) if { var(sess.janus_country) -m str observe refuse }
tcp-request ${event} reject if { var(sess.janus_country) -m str refuse }`
}
