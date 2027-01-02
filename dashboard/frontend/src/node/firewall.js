// What the Firewall page says of the node's state: the operator's saved
// ruleset, and beside it the security extension's own table - loaded in
// nftables too, but no firewall: it closes no port. Saying "no firewall"
// or "Active" of it alone would both mislead.

// securityRules is the mode the security extension's rules are loaded in -
// 'observe', 'block' - or '' when they aren't: no extension, no policy,
// its mode off, a boot that skipped them. The live ruleset decides: the
// module's own word comes from another call, a moment apart.
export function securityRules(firewall, security) {
  if (!/^table inet janus_security\b/m.test(firewall?.ruleset || '')) return ''
  return security?.mode === 'observe' || security?.mode === 'block' ? security.mode : ''
}

const SECURITY = {
  observe: { pill: 'observing', tone: 'info', text: "The security extension's own rules are loaded: they count what matches, and refuse nothing." },
  block: { pill: 'blocking', tone: 'ok', text: "The security extension's own rules are loaded: they refuse the addresses it blocks." },
}

// firewallState is the State card's badge (label, tone, dot) and its
// sentences, a ruleset on trial aside. security: its text, '' without its
// rules.
export function firewallState(firewall, security) {
  const sec = SECURITY[securityRules(firewall, security)]
  if (firewall.configured) {
    return { label: 'Active', tone: 'ok', dot: true, text: 'The saved ruleset is applied - at every boot too.', security: sec?.text || '' }
  }
  return {
    label: sec ? `Security only · ${sec.pill}` : 'No ruleset',
    tone: sec?.tone || '',
    dot: !!sec,
    text: 'No ruleset is saved: the node closes no port. Write one in the editor below.',
    security: sec?.text || '',
  }
}
