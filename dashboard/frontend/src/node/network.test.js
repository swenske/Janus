// node --test (npm test)
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { defaultGateway, interfacesFromStatus, linkSpeed, linkSummary } from './network.js'

// A VRRP node's status: eth0 static with keepalived's VIP on it, a
// dummy for an anycast address, eth1 taking DHCP, eth2 down.
const status = {
  managed: true,
  interfaces: [
    { name: 'lo', kind: 'loopback', up: true, addresses: ['127.0.0.1/8', '::1/128'] },
    {
      name: 'eth0',
      kind: 'physical',
      mac: '52:54:00:00:00:01',
      up: true,
      addresses: ['192.0.2.10/24', '192.0.2.100/24', '2001:db8::10/64', '2001:db8::5054:ff:fe00:1/64', 'fe80::5054:ff:fe00:1/64'],
      other_addresses: ['192.0.2.100/24', '2001:db8::5054:ff:fe00:1/64'],
    },
    { name: 'eth1', kind: 'physical', mac: '52:54:00:00:00:02', up: true, addresses: ['198.51.100.7/24'], dhcp: { address: '198.51.100.7/24', router: '198.51.100.1' } },
    { name: 'eth2', kind: 'physical', mac: '52:54:00:00:00:03', up: false },
    { name: 'eth0.20', kind: 'vlan', vlan_parent: 'eth0', vlan_id: 20, up: true, addresses: ['203.0.113.100/24', 'fe80::1/64'], other_addresses: ['203.0.113.100/24'] },
    { name: 'any0', kind: 'dummy', up: true, addresses: ['203.0.113.7/32'] },
  ],
  routes: [
    { destination: 'default', gateway: '198.51.100.1', interface: 'eth1', metric: 100, protocol: 'boot' },
    { destination: 'default', gateway: '192.0.2.1', interface: 'eth0', metric: 0, protocol: 'static' },
    { destination: 'default', gateway: 'fe80::1', interface: 'eth0', metric: 1024, protocol: 'ra' },
    { destination: 'default', gateway: '2001:db8::1', interface: 'eth0', metric: 1024, protocol: 'static' },
    { destination: '192.0.2.0/24', interface: 'eth0', protocol: 'kernel' },
  ],
}

test("the configuration's own addresses and gateways, not keepalived's VIP nor SLAAC's", () => {
  const got = interfacesFromStatus(status)
  assert.deepEqual(
    got.map((i) => i.name),
    ['eth0', 'eth1', 'eth2', 'eth0.20', 'any0'],
  )
  const [eth0, eth1, eth2, vlan, dummy] = got
  assert.equal(eth0.mode, 'ADDRESSING_MODE_STATIC')
  assert.equal(eth0.addresses, '192.0.2.10/24\n2001:db8::10/64')
  assert.equal(eth0.gateway, '192.0.2.1')
  assert.equal(eth0.gateway6, '2001:db8::1') // the static one, not the advertised fe80::1
  assert.equal(eth0.mac, '52:54:00:00:00:01')
  assert.equal(eth1.mode, 'ADDRESSING_MODE_DHCP')
  assert.equal(eth1.addresses, '')
  assert.equal(eth1.gateway, '') // the lease gives it
  assert.equal(eth2.mode, 'ADDRESSING_MODE_DISABLED')
  // A VLAN holding nothing but a VIP: up, no address of its own.
  assert.equal(vlan.mode, 'ADDRESSING_MODE_NONE')
  assert.equal(vlan.addresses, '')
  assert.equal(vlan.isVlan, true)
  assert.equal(vlan.vlanParent, 'eth0')
  assert.equal(vlan.vlanId, '20')
  assert.equal(vlan.mac, '')
  assert.equal(dummy.mode, 'ADDRESSING_MODE_STATIC')
  assert.equal(dummy.addresses, '203.0.113.7/32')
  assert.equal(dummy.isDummy, true)
  assert.equal(dummy.gateway, '') // a dummy has none
})

test("an older node says neither: every global address, whichever default route", () => {
  const old = structuredClone(status)
  for (const i of old.interfaces) delete i.other_addresses
  for (const r of old.routes) delete r.protocol
  const eth0 = interfacesFromStatus(old)[0]
  assert.equal(eth0.addresses, '192.0.2.10/24\n192.0.2.100/24\n2001:db8::10/64\n2001:db8::5054:ff:fe00:1/64')
  assert.equal(eth0.gateway, '192.0.2.1')
  assert.equal(eth0.gateway6, 'fe80::1') // the first one listed
})

test('defaultGateway: by family and interface, none when absent', () => {
  assert.equal(defaultGateway(status.routes, 'eth0', false), '192.0.2.1')
  assert.equal(defaultGateway(status.routes, 'eth1', false), '')
  assert.equal(defaultGateway(status.routes, 'eth2', true), '')
  assert.equal(defaultGateway(undefined, 'eth0', false), '')
  // A route BIRD learnt isn't the configuration's.
  assert.equal(defaultGateway([{ destination: 'default', gateway: '192.0.2.254', interface: 'eth0', protocol: 'bird' }], 'eth0', false), '')
})

test('nothing running: no interface', () => {
  assert.deepEqual(interfacesFromStatus({}), [])
  assert.deepEqual(interfacesFromStatus(null), [])
})

test('a link as its driver reports it', () => {
  const e1000 = { speed_mbps: 1000, duplex: 'LINK_DUPLEX_FULL', negotiation: 'LINK_NEGOTIATION_NEGOTIATED' }
  assert.equal(linkSummary(e1000).speed, '1 Gb/s')
  assert.equal(linkSummary(e1000).detail, 'full duplex · negotiated')
  const forced = { speed_mbps: 100, duplex: 'LINK_DUPLEX_HALF', negotiation: 'LINK_NEGOTIATION_FORCED' }
  assert.equal(linkSummary(forced).detail, 'half duplex · forced')
  // virtio given a speed by QEMU's speed=, and given none (most nodes)
  const virtio = { speed_mbps: 10000, duplex: 'LINK_DUPLEX_FULL', negotiation: 'LINK_NEGOTIATION_FIXED' }
  assert.deepEqual([linkSummary(virtio).speed, linkSummary(virtio).detail], ['10 Gb/s', 'full duplex · fixed'])
  const plain = { speed_mbps: 0, duplex: 'LINK_DUPLEX_UNSPECIFIED', negotiation: 'LINK_NEGOTIATION_FIXED' }
  assert.deepEqual([linkSummary(plain).speed, linkSummary(plain).detail], ['', ''])
  // no carrier yet on a NIC that negotiates
  assert.equal(linkSummary({ speed_mbps: 0, negotiation: 'LINK_NEGOTIATION_NEGOTIATED' }).detail, 'auto-negotiation on')
  // a dummy, a node before the fields (the relay sends their zero values)
  assert.equal(linkSummary({ speed_mbps: 0, duplex: 'LINK_DUPLEX_UNSPECIFIED', negotiation: 'LINK_NEGOTIATION_UNSPECIFIED' }), null)
  assert.equal(linkSummary({}), null)
  assert.equal(linkSpeed(2500), '2.5 Gb/s')
  assert.equal(linkSpeed(25000), '25 Gb/s')
  assert.equal(linkSpeed(100), '100 Mb/s')
})
