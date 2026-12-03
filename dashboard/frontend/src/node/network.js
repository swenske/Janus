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
