import { Boxes, BrickWallShield, Shield, ShieldAlert, Workflow } from 'lucide-react'
import { Badge, Card, Loading, PageHeader, stateTone } from '../../shared/ui.jsx'
import { usePoll } from '../hooks.jsx'

const MODULES = {
  bgp: {
    title: 'BGP',
    daemon: 'bird',
    icon: Workflow,
    about: 'Announce this node\'s virtual IPs to your routers over BGP, e.g. for anycast or ECMP load balancing across several Janus nodes.',
  },
  vrrp: {
    title: 'VRRP',
    daemon: 'keepalived',
    icon: Boxes,
    about: 'Share a virtual IP between two or more Janus nodes, with automatic failover when the active one goes down.',
  },
  firewall: {
    title: 'Firewall',
    daemon: 'nftables',
    icon: Shield,
    about: 'Filter traffic on the node itself with an nftables ruleset managed through the API.',
  },
  // The security extension has no daemon a user would name: its page's
  // title is its own, and it isn't a network module - its view says
  // what its state is (state), /api/network/modules doesn't list it.
  security: {
    title: 'Security',
    heading: 'Security',
    kind: 'Optional module',
    daemon: 'The security extension',
    icon: ShieldAlert,
    about: 'Refuse the connections of hostile addresses before HAProxy takes them: the ones you block, the ones of lists the node fetches, the ones it finds by itself. It needs the nftables extension in the same image.',
  },
  // The waf extension: an extension's app too, its state said by its
  // own view.
  waf: {
    title: 'WAF',
    heading: 'WAF',
    kind: 'Optional module',
    daemon: 'The waf extension',
    icon: BrickWallShield,
    about: 'Have the requests you choose judged by the OWASP Core Rule Set before HAProxy lets them on to your servers: SQL injection, cross-site scripting, path traversal, known scanners. It detects before it blocks.',
  },
}

export default function Module({ module, state: given }) {
  const m = MODULES[module]
  const { data, loading } = usePoll('/api/network/modules', { every: 0, enabled: !given })
  const state = given || data?.[module]
  return (
    <>
      <PageHeader title={m.heading || `${m.title} · ${m.daemon}`} subtitle={m.kind || 'Optional network module'} />
      <Card
        className="data-title"
        title={m.daemon}
        icon={m.icon}
        actions={state && <Badge tone={stateTone(state.state)}>{state.state === 'not_enabled' ? 'not in this image' : state.state}</Badge>}
      >
        <p style={{ marginTop: 0 }}>{m.about}</p>
        {!given && loading && !data ? (
          <Loading />
        ) : state?.state === 'not_enabled' ? (
          <div className="notice">
            <strong>{m.daemon} isn't part of this node's image.</strong> Janus keeps optional modules out of the image entirely unless they're chosen when the image is
            built - a node without BGP doesn't just have bird disabled, it doesn't have the binary at all. Management from this page arrives with the images that ship
            it.
          </div>
        ) : state?.state === 'error' ? (
          <div className="error-box">{state.message}</div>
        ) : (
          <div className="muted">State: {state?.state}</div>
        )}
      </Card>
    </>
  )
}
