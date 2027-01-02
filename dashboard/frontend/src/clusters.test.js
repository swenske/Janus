import assert from 'node:assert/strict'
import { test } from 'node:test'
import { DOMAINS, KEEP, SECRET_MASK, SECURITY_FILE, TEMPLATES, acmeCertStates, acmeInStep, behindLatest, credentialLists, imageChanges, imageRequest, sharedImage, pathCheckSummary, clusterNameError, domainsOf, groupByCluster, health, memberDefaults, memberNameError, parseAddressing, parseVars, pathError, releaseError, securityCredentials, temporaryAddressError, upgradeRows, varsText, versionChanges, versionOf } from './clusters.js'

test('a node gives its member name and address when it can', () => {
  assert.deepEqual(memberDefaults({ name: 'LB-1', address: '192.0.2.11:9505' }), { name: 'lb-1', address: '192.0.2.11' })
  assert.deepEqual(memberDefaults({ name: 'edge par 1', address: '[2001:db8::1]:9505' }), { name: 'edge-par-1', address: '2001:db8::1' })
  // A loopback - a NAT, a test - isn't where the members reach it.
  assert.equal(memberDefaults({ name: 'x', address: '127.0.0.1:19041' }).address, '')
  assert.equal(memberDefaults({ name: 'x', address: '[::1]:9505' }).address, '')
  assert.equal(memberDefaults({ name: '---', address: '' }).name, '')
})

test('names', () => {
  assert.equal(clusterNameError('edge'), '')
  assert.notEqual(clusterNameError('Edge Cluster'), '')
  assert.notEqual(clusterNameError(''), '')
  assert.equal(memberNameError('lb-1'), '')
  assert.notEqual(memberNameError('lb_1'), '')
})

test('a member’s addresses', () => {
  assert.equal(temporaryAddressError('192.0.2.30/24'), '')
  assert.equal(temporaryAddressError('DHCP'), '')
  assert.equal(temporaryAddressError('2001:db8::30/64'), '')
  assert.notEqual(temporaryAddressError('192.0.2.30'), '')
  assert.notEqual(temporaryAddressError(''), '')
  assert.deepEqual(parseAddressing('192.0.2.11/24, 2001:db8::11/64', ' 192.0.2.1 ', ''), { addresses: ['192.0.2.11/24', '2001:db8::11/64'], gateway: '192.0.2.1' })
  assert.deepEqual(parseAddressing('192.0.2.11/24\n', '', '2001:db8::1'), { addresses: ['192.0.2.11/24'], gateway6: '2001:db8::1' })
  assert.throws(() => parseAddressing('', '', ''))
  assert.throws(() => parseAddressing('192.0.2.11', '', ''), /CIDR/)
})

test('a cluster’s health', () => {
  assert.equal(health({ busy: true, phase: 'applying version 2' }).label, 'applying version 2')
  assert.equal(health({ error: 'partially applied' }).tone, 'danger')
  assert.equal(health({ problems: ['a', 'b'] }).label, '2 to look at')
  assert.equal(health({ problems: [] }).tone, 'ok')
})

test('the domains a version configures', () => {
  assert.deepEqual(domainsOf(['keepalived.conf', 'haproxy.cfg', 'files/maps/x.map', 'files/errors/503.http']), ['haproxy', 'files', 'vrrp'])
  assert.deepEqual(domainsOf([]), [])
  assert.deepEqual(domainsOf(['letsencrypt.json', 'haproxy.cfg']), ['haproxy', 'acme'])
  assert.deepEqual(domainsOf(['security.json', 'haproxy.cfg', 'firewall.nft']), ['haproxy', 'firewall', 'security'])
})

test('the domains are the engine’s, in an apply’s order', () => {
  // internal/clusters clusters.go Domains.
  assert.deepEqual(
    DOMAINS.map((d) => d.id),
    ['haproxy', 'files', 'acme', 'firewall', 'security', 'waf', 'vrrp', 'bgp'],
  )
  assert.equal(DOMAINS.find((d) => d.id === 'security').file, SECURITY_FILE)
  // The security policy is the same on every member: never a template.
  assert.ok(!TEMPLATES.includes(SECURITY_FILE))
  assert.equal(pathError(SECURITY_FILE), '')
  assert.match(pathError('security.yaml'), /security\.json/)
  // The WAF policy too: one file, the same on every member.
  assert.equal(DOMAINS.find((d) => d.id === 'waf').file, 'waf.json')
  assert.ok(!TEMPLATES.includes('waf.json'))
  assert.equal(pathError('waf.json'), '')
  assert.deepEqual(domainsOf(['waf.json', 'haproxy.cfg']), ['haproxy', 'waf'])
})

test('the lists of a security policy that take a credential', () => {
  const policy = {
    mode: 'block',
    lists: [
      { name: 'bad', url: 'https://lists.example/bad.txt' },
      { name: 'private', url: 'https://lists.example/private.json', header: { name: 'X-List-Key', value: SECRET_MASK } },
      { name: 'partner', url: 'https://partner.example/feed', header: { name: 'Authorization', value: SECRET_MASK } },
      { name: 'private', url: 'https://lists.example/again.json', header: { name: 'X-List-Key', value: SECRET_MASK } },
    ],
  }
  assert.deepEqual(credentialLists(JSON.stringify(policy)), ['private', 'partner'])
  assert.deepEqual(credentialLists('{"fetch": {"proxy": {"url": "http://p:3128", "username": "u", "password": "********"}}}'), ['fetch.proxy'])
  assert.deepEqual(credentialLists('{"mode": "observe"}'), [])
  assert.deepEqual(credentialLists('{"lists": "none"}'), [])
  assert.deepEqual(credentialLists('{"lists": [null, 3, {"header": {}}]}'), [])
  // Being typed, or not there: nothing - the Controller says what's wrong on save.
  assert.deepEqual(credentialLists('{"mode": '), [])
  assert.deepEqual(credentialLists(undefined), [])
})

test('the credentials of a cluster’s security lists', () => {
  // Nothing held, the version shown asks for one: missing, before any apply.
  assert.deepEqual(securityCredentials({ managed: ['haproxy'] }, ['private']), [{ list: 'private', held: false, shown: true, lacking: false }])
  // Held and asked for; one held that this version no longer asks for.
  assert.deepEqual(securityCredentials({ security_secrets: ['zeta', 'private', 'alpha'] }, ['private']), [
    { list: 'private', held: true, shown: true, lacking: false },
    { list: 'alpha', held: true, shown: false, lacking: false },
    { list: 'zeta', held: true, shown: false, lacking: false },
  ])
  // Taken away while the cluster's version asks for it: the Controller says so, whatever version is shown.
  assert.deepEqual(securityCredentials({ security_secrets_missing: ['private'] }, []), [{ list: 'private', held: false, shown: false, lacking: true }])
  assert.deepEqual(securityCredentials({ security_secrets_missing: ['private'] }, ['private']), [{ list: 'private', held: false, shown: true, lacking: true }])
  assert.deepEqual(securityCredentials({}, []), [])
  assert.deepEqual(securityCredentials(null, undefined), [])
})

test('what a version changes', () => {
  const from = { 'haproxy.cfg': 'global\n    maxconn 100\n', 'files/old.map': 'a\n' }
  const to = { 'haproxy.cfg': 'global\n    maxconn 200\n', 'keepalived.conf': 'vrrp\n' }
  const c = versionChanges(from, to)
  assert.deepEqual(
    c.map((x) => [x.path, x.kind]),
    [
      ['files/old.map', 'removed'],
      ['haproxy.cfg', 'changed'],
      ['keepalived.conf', 'added'],
    ],
  )
  const cfg = c.find((x) => x.path === 'haproxy.cfg').diff
  assert.ok(cfg.some((d) => d.op === '-' && d.text.includes('100')))
  assert.ok(cfg.some((d) => d.op === '+' && d.text.includes('200')))
  assert.deepEqual(versionChanges(to, to), [])
})

test('variables', () => {
  const v = parseVars('priority = 150\n# a comment\n\nrouter_id=192.0.2.1')
  assert.deepEqual(v, { priority: '150', router_id: '192.0.2.1' })
  assert.equal(varsText(v), 'priority=150\nrouter_id=192.0.2.1')
  assert.throws(() => parseVars('priority'), /key=value/)
  assert.throws(() => parseVars('1st=x'), /letters/)
})

test('a version’s file paths', () => {
  for (const ok of ['haproxy.cfg', 'bird.conf', 'letsencrypt.json', 'files/maps/hosts.map', 'files/errors.http']) assert.equal(pathError(ok), '', ok)
  for (const bad of ['etc/passwd', 'files/../x', 'files/a/b/c', 'haproxy.conf']) assert.notEqual(pathError(bad), '', bad)
})

test('the Nodes page groups a cluster\'s members, the others after', () => {
  const nodes = [{ id: 'a' }, { id: 'b' }, { id: 'c' }, { id: 'd' }]
  const edge = { id: 'e', members: [{ node_id: 'c' }, { node_id: 'a' }] }
  const core = { id: 'k', members: [{ node_id: 'x' }] } // no member among the nodes: no group
  const g = groupByCluster(nodes, [edge, core])
  assert.deepEqual(
    g.map((x) => [x.cluster?.id ?? null, x.nodes.map((n) => n.id)]),
    [
      ['e', ['a', 'c']],
      [null, ['b', 'd']],
    ],
  )
  // Every node in a cluster: no empty group of the others.
  assert.deepEqual(groupByCluster([{ id: 'a' }], [edge]).map((x) => x.cluster?.id ?? null), ['e'])
  // No cluster: one group of every node.
  assert.deepEqual(groupByCluster(nodes, []), [{ cluster: null, nodes }])
  assert.deepEqual(groupByCluster([], null), [{ cluster: null, nodes: [] }])
})

test("a cluster's version, against the one it wants", () => {
  assert.deepEqual(versionOf({ desired: 2, members: [{ state: { applied: 2 } }, { state: { applied: 2 } }] }), { label: 'v2', tone: '' })
  assert.deepEqual(versionOf({ desired: 2, members: [{ state: { applied: 1 } }, { state: { applied: 2 } }] }), { label: 'v1/v2 → v2', tone: 'warn' })
  assert.deepEqual(versionOf({ desired: 1, members: [{}] }), { label: 'none → v1', tone: 'warn' })
  assert.equal(versionOf({ members: [] }), '')
})

test('an update in place: the release typed, the members on it, those behind', () => {
  assert.equal(releaseError('v2026.10.29'), '')
  assert.equal(releaseError('v2026.10.29-3'), '')
  assert.notEqual(releaseError('2026.10.29'), '')
  assert.notEqual(releaseError('v2026.10.29-3-g1234abc'), '')
  const c = {
    members: [
      { name: 'lb-1', state: { release: 'v2026.10.28-2' } },
      { name: 'lb-2', state: { release: 'v2026.10.29', stage: 'rebooting' } },
      { name: 'lb-3', state: {} },
    ],
  }
  assert.deepEqual(upgradeRows(c, 'v2026.10.29'), [
    { name: 'lb-1', release: 'v2026.10.28-2', onTarget: false, stage: '' },
    { name: 'lb-2', release: 'v2026.10.29', onTarget: true, stage: 'rebooting' },
    { name: 'lb-3', release: '', onTarget: false, stage: '' },
  ])
  assert.deepEqual(behindLatest(c, 'v2026.10.29'), ['lb-1'])
  assert.deepEqual(behindLatest(c, ''), [])
})

test("a certificate's state on each member, and whether they serve the orderer's", () => {
  const view = {
    orderer: 'lb-1',
    members: [
      { name: 'lb-1', state: 'running', certificates: [{ name: 'site', state: 'valid', serial: '01' }] },
      { name: 'lb-2', state: 'running', ordered_by: 'lb-1', certificates: [{ name: 'site', state: 'valid', serial: '01' }] },
      { name: 'lb-3', state: 'not_enabled', certificates: [] },
    ],
  }
  assert.deepEqual(acmeCertStates(view, 'site'), [
    { member: 'lb-1', state: 'valid', serial: '01' },
    { member: 'lb-2', state: 'valid', serial: '01' },
    { member: 'lb-3', state: '-', serial: '' },
  ])
  assert.equal(acmeInStep(view), true) // lb-3 has no extension: it can't serve them
  view.members[1].certificates[0].serial = '00'
  assert.equal(acmeInStep(view), false)
  assert.equal(acmeInStep(null), true)
})

test("a way to the CA tried on every member, as a node's test reads", () => {
  const ok = pathCheckSummary({ members: [{ member: 'lb-1', result: { ok: true, directory: 'https://ca/dir', via: 'directly', milliseconds: 40 } }, { member: 'lb-2', result: { ok: true, directory: 'https://ca/dir', via: 'directly', milliseconds: 90 } }] })
  assert.equal(ok.ok, true)
  assert.equal(ok.milliseconds, 90)
  assert.equal(ok.directory, 'https://ca/dir')
  const bad = pathCheckSummary({ members: [{ member: 'lb-1', result: { ok: true, directory: 'https://ca/dir', via: 'x' } }, { member: 'lb-2', result: { ok: false, error: 'refused' } }, { member: 'lb-3', error: 'unreachable' }] })
  assert.equal(bad.ok, false)
  assert.equal(bad.error, 'lb-2: refused; lb-3: unreachable')
  assert.deepEqual(bad.members.map((m) => m.ok), [true, false, false])
  assert.equal(pathCheckSummary(null).ok, false)
})

test('another image starts from the one the members run', () => {
  const kluster = [
    { member: 'lb-1', extensions: ['qemu-guest-agent', 'bird', 'consul'] },
    { member: 'lb-2', extensions: ['bird', 'consul', 'qemu-guest-agent'] },
  ]
  const shared = sharedImage(kluster)
  assert.deepEqual(shared, { extensions: ['bird', 'consul', 'qemu-guest-agent'], haproxy: '', kernel: '', cpu_mitigations: '' })
  assert.equal(sharedImage([...kluster, { member: 'lb-3', extensions: ['keepalived'] }]), null)
  assert.equal(sharedImage([...kluster, { member: 'lb-3', extensions: [], error: 'it doesn’t answer' }]), null)
  assert.equal(sharedImage([]), null)
  assert.equal(sharedImage(undefined), null)

  const untouched = { exts: null, haproxy: KEEP, kernel: KEEP, mitigations: KEEP }
  // Nothing touched: nothing sent, every member keeps its own - never an
  // empty list of extensions (the members came back without BGP).
  assert.deepEqual(imageRequest(shared, untouched), {})
  assert.deepEqual(imageRequest(null, untouched), {})
  // Only the mitigations: only them.
  assert.deepEqual(imageRequest(shared, { ...untouched, mitigations: 'off' }), { cpu_mitigations: 'off' })
  assert.deepEqual(imageChanges(shared, { cpu_mitigations: 'off' }), [{ text: 'CPU mitigations off', warn: true }])
  // Already what they run: nothing.
  assert.deepEqual(imageRequest({ ...shared, cpu_mitigations: 'off' }, { ...untouched, mitigations: 'off' }), {})
  assert.deepEqual(imageRequest(shared, { ...untouched, mitigations: 'on' }), {})
  assert.deepEqual(imageRequest({ ...shared, cpu_mitigations: 'off' }, { ...untouched, mitigations: 'on' }), { cpu_mitigations: '' })
  assert.deepEqual(imageRequest(shared, { exts: ['consul', 'qemu-guest-agent', 'bird'], haproxy: '', kernel: '', mitigations: KEEP }), {})
  // The extensions, ticked from what they run.
  const body = imageRequest(shared, { ...untouched, exts: ['bird', 'consul', 'nftables'] })
  assert.deepEqual(body, { extensions: ['bird', 'consul', 'nftables'] })
  assert.deepEqual(imageChanges(shared, body), [
    { text: 'Extensions added: nftables' },
    { text: 'Extensions removed: qemu-guest-agent - their services go, and what they configure', warn: true },
  ])
  // Members on different images: a list picked goes to every member.
  assert.deepEqual(imageChanges(null, imageRequest(null, { ...untouched, exts: [] })), [{ text: 'Extensions, on every member: none', warn: true }])
  // The HAProxy branch and kernel track: kept, followed or pinned.
  assert.deepEqual(imageRequest({ ...shared, haproxy: '3.2' }, { ...untouched, haproxy: '' }), { haproxy: '' })
  assert.deepEqual(imageRequest(shared, { ...untouched, haproxy: '3.2', kernel: 'longterm' }), { haproxy: '3.2', kernel: 'longterm' })
  assert.deepEqual(imageChanges(shared, { haproxy: '', kernel: 'longterm' }), [{ text: 'HAProxy: the newest LTS branch, following it' }, { text: 'The longterm kernel' }])
})
