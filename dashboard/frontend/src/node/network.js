// What System › Network's "Start from what's running" puts in the
// configuration form (network.test.js): the node's interfaces as
// NetworkStatus reports them - physical ones first, then VLANs and
// dummies - each in the form's shape.
//
// - Addresses: only the ones the node's configuration put there. A
//   node says which aren't (other_addresses: keepalived's virtual
//   addresses, SLAAC's), and an older node doesn't: then every global
//   address is taken - check the diff before applying.
// - Gateways: the default route through the interface that the node's
//   configuration installed (protocol "static" - not one a router
//   advertised or BIRD learnt); from an older node, which doesn't say,
//   whichever default route goes through it.
// - Link-local addresses never: the kernel gives every interface one.

const DHCP = 'ADDRESSING_MODE_DHCP'
const STATIC = 'ADDRESSING_MODE_STATIC'
const NONE = 'ADDRESSING_MODE_NONE'
const DISABLED = 'ADDRESSING_MODE_DISABLED'

const isV6 = (a) => a.includes(':')

// defaultGateway: the gateway of the default route of the given family
// through interface name, '' when there is none.
export function defaultGateway(routes, name, v6) {
  const r = (routes || []).find(
    (r) => r.destination === 'default' && r.interface === name && r.gateway && isV6(r.gateway) === v6 && (!r.protocol || r.protocol === 'static'),
  )
  return r ? r.gateway : ''
}

// interfacesFromStatus: the form's interfaces for what's running.
export function interfacesFromStatus(status) {
  const all = status?.interfaces || []
  const ifaces = [...all.filter((i) => i.kind === 'physical'), ...all.filter((i) => i.kind === 'vlan' || i.kind === 'dummy')]
  return ifaces.map((i) => {
    const dummy = i.kind === 'dummy'
    const other = new Set(i.other_addresses || [])
    const own = (i.addresses || []).filter((a) => !a.toLowerCase().startsWith('fe80') && !other.has(a))
    const up = i.up || dummy // a dummy is never disabled: static or none
    const mode = i.dhcp ? DHCP : up && own.length ? STATIC : up ? NONE : DISABLED
    const gateways = mode === STATIC && !dummy
    return {
      name: i.name,
      mac: i.kind === 'physical' ? i.mac : '',
      isVlan: i.kind === 'vlan',
      isDummy: dummy,
      vlanParent: i.vlan_parent || '',
      vlanId: i.vlan_id ? String(i.vlan_id) : '',
      mode,
      addresses: mode === STATIC ? own.join('\n') : '',
      gateway: gateways ? defaultGateway(status.routes, i.name, false) : '',
      gateway6: gateways ? defaultGateway(status.routes, i.name, true) : '',
      mtu: '',
      metric: '',
    }
  })
}

// linkSpeed writes a link speed as a NIC's is said: 100 Mb/s, 2.5 Gb/s.
export function linkSpeed(mbps) {
  return mbps >= 1000 ? `${mbps / 1000} Gb/s` : `${mbps} Mb/s`
}

const NEGOTIATION = {
  LINK_NEGOTIATION_NEGOTIATED: { label: 'negotiated', title: 'Auto-negotiation on: speed and duplex agreed with the other end of the link' },
  LINK_NEGOTIATION_FORCED: { label: 'forced', title: 'Auto-negotiation off: speed and duplex forced on this end - the other end must be set the same' },
  LINK_NEGOTIATION_FIXED: { label: 'fixed', title: "The device doesn't negotiate (a virtual NIC): its speed is what its driver or hypervisor states" },
}

// linkSummary: an interface's link as its driver reports it - speed,
// then duplex and how they were settled, and what that means - or null
// when it says nothing: a loopback or dummy interface, a node before
// the fields. A device that can't negotiate and states no speed (a
// virtio NIC its hypervisor gave none, most nodes) has no speed either.
export function linkSummary(i) {
  const n = NEGOTIATION[i?.negotiation]
  if (!n) return null
  const mbps = Number(i.speed_mbps) || 0
  if (!mbps) {
    // No carrier on a NIC that negotiates: nothing agreed (yet).
    if (i.negotiation === 'LINK_NEGOTIATION_NEGOTIATED') return { speed: '', detail: 'auto-negotiation on', title: n.title }
    if (i.negotiation === 'LINK_NEGOTIATION_FORCED') return { speed: '', detail: 'forced', title: n.title }
    return { speed: '', detail: '', title: 'Not reported: a virtual NIC its hypervisor gave no speed' }
  }
  const duplex = { LINK_DUPLEX_FULL: 'full duplex', LINK_DUPLEX_HALF: 'half duplex' }[i.duplex] || ''
  return { speed: linkSpeed(mbps), detail: [duplex, n.label].filter(Boolean).join(' · '), title: n.title }
}
