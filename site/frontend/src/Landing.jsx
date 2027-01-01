import {
  ArrowRight,
  ArrowRightLeft,
  BookOpen,
  Bot,
  Boxes,
  CirclePlay,
  Combine,
  Download,
  Feather,
  Gauge,
  GitBranch,
  Hammer,
  KeyRound,
  Layers,
  LifeBuoy,
  Lock,
  Network,
  RefreshCcw,
  Server,
  ServerCog,
  ShieldCheck,
  SlidersHorizontal,
  Terminal,
  Undo2,
  Users,
  Workflow,
} from 'lucide-react'
import { useEffect, useState } from 'react'
import { Badge, Card } from '@shared/ui.jsx'
import { DOCS, REPO, getJSON } from './api.js'
import { Link } from './App.jsx'
import nodesDark from '@screens/controller-nodes-dark.webp'
import nodesLight from '@screens/controller-nodes-light.webp'
import nodesLight1x from '@screens/controller-nodes-light-1x.webp'
import nodesDark1x from '@screens/controller-nodes-dark-1x.webp'
import configDark from '@screens/node-haproxy-config-dark.webp'
import configLight from '@screens/node-haproxy-config-light.webp'
import configLight1x from '@screens/node-haproxy-config-light-1x.webp'
import configDark1x from '@screens/node-haproxy-config-dark-1x.webp'
import overviewDark from '@screens/node-overview-dark.webp'
import overviewLight from '@screens/node-overview-light.webp'
import overviewLight1x from '@screens/node-overview-light-1x.webp'
import overviewDark1x from '@screens/node-overview-dark-1x.webp'
import tuiDark from '@screens/janusctl-tui-dark.webp'
import tuiLight from '@screens/janusctl-tui-light.webp'
import tuiLight1x from '@screens/janusctl-tui-light-1x.webp'
import tuiDark1x from '@screens/janusctl-tui-dark-1x.webp'

const PILLARS = [
  {
    icon: ShieldCheck,
    title: 'Secure by construction',
    points: [
      'Read-only root verified block by block with dm-verity; the root hash sits in a Secure Boot-signed kernel image.',
      'SELinux enforcing, with a hand-written policy confining janusd, HAProxy and every extension.',
      'The CIS Debian 13 benchmark’s kernel parameters (Level 2 - Server), written at every boot and locked.',
      'No shell, no SSH, no package manager: nothing to log into.',
      'Every API call over mutual TLS, with admin, operator and reader roles.',
      'Updates are installed only when signed with a Janus release key.',
    ],
  },
  {
    icon: Feather,
    title: 'Light',
    points: [
      'A 17 MB root filesystem with 4 binaries - a Go init and its shutdown command, janusd and HAProxy - beside a signed kernel image: nothing else unless you add it.',
      'A 53 MB compressed VM disk, both update slots included; boots straight to a serving HAProxy.',
      'Built from scratch (LFS-style), from a kernel configured symbol by symbol.',
      'Optional software is chosen per image, not installed: an image carries exactly what you picked.',
    ],
  },
  {
    icon: Workflow,
    title: 'Managed through an API',
    points: [
      'A gRPC API for everything: HAProxy configuration, maps, ACLs, certificates, backends, stick tables, network, firewall, kernel tuning, logs, packet capture, connectivity tests, updates.',
      'janusctl on the command line - with a live dashboard of a node or of the fleet in the terminal; the Janus Controller in the browser, for all your nodes.',
      'A/B updates with automatic rollback when HAProxy doesn’t come back healthy.',
      'Network, firewall and kernel changes applied on trial: one that cuts the node off reverts by itself.',
    ],
  },
]

const FEATURES = [
  {
    icon: Server,
    title: 'HAProxy LTS',
    text: 'The LTS branch you choose - 3.4, 3.2 or 3.0 - static, with AWS-LC for fast TLS and the Prometheus exporter. Seamless reloads, runtime maps, ACLs and certificates through the API.',
  },
  { icon: Undo2, title: 'A/B updates', text: 'The new version is written to the idle slot and booted on trial - through kexec, without the firmware, if you ask; if HAProxy isn’t healthy, the node switches back by itself.' },
  { icon: Network, title: 'Network', text: 'Static addressing, 802.1Q VLANs, several interfaces, DNS and NTP - configured through the API, confirmed or reverted.' },
  {
    icon: Terminal,
    title: 'No shell, still observable',
    text: 'Logs, kernel messages, processes, files, packet capture and connectivity tests over the API - read-only or bounded, never a command line. HAProxy’s stick tables, sessions and refused requests at a glance; a diagnostic bundle, without secrets, for an issue. Logs and an audit of every change kept across reboots, and sent to syslog or Elasticsearch.',
  },
  {
    icon: Boxes,
    title: 'Extensions',
    text: 'A firewall (nftables), hostile addresses refused in the kernel (security), a web application firewall on the paths you choose (Coraza and the OWASP Core Rule Set), VRRP (keepalived), BGP (BIRD), Let’s Encrypt certificates - even for a node without the internet, through a proxy or your Controller -, Consul, Prometheus node_exporter and the QEMU guest agent. Pick them in the builder: they are part of the signed image.',
  },
  {
    icon: SlidersHorizontal,
    title: 'Kernel tuning',
    text: 'The kernel parameters HAProxy depends on, tested on trial and kept once applied - with values suggested from what the node observes. The CIS benchmark’s stay locked.',
  },
  { icon: KeyRound, title: 'Provisioning', text: 'Nodes register with your Controller on first boot, or are added by the one-time pairing code they show - no key ever printed. Controller and network settings at install, offline on an image, or from a NoCloud volume.' },
  { icon: ServerCog, title: 'Your own VMs', text: 'The Controller creates, resizes and updates nodes on libvirt and Proxmox VE - and grows them under load, vCPUs and memory plugged in while they run; a Terraform provider drives it as code.' },
  {
    icon: Combine,
    title: 'Clusters',
    text: 'Nodes kept alike: one configuration in versions, applied member by member; stick tables and TLS sessions shared over mutual TLS; certificates carried from member to member, one Let’s Encrypt configuration for all; VRRP and BGP from templates. Members recycled one at a time - keeping their addresses -, on hosts of their own, added and taken out with the load - from the Controller, janusctl or Terraform.',
  },
  {
    icon: ArrowRightLeft,
    title: 'Replacing a node',
    text: 'A node’s state - its HAProxy configuration and history, files, certificates, Let’s Encrypt, settings - carried into a new one, checked file by file, never through the Controller: onto newer hardware, a bigger disk, another hypervisor.',
  },
  {
    icon: Gauge,
    title: 'Metrics',
    text: 'A Prometheus exporter on every node - HAProxy serving, reloads and crashes, certificates, VRRP, BGP, the firewall, the clock, the logs shipped -, a Grafana dashboard and alert rules ready to load; node_exporter as an extension, and HAProxy’s own exporter.',
  },
  {
    icon: LifeBuoy,
    title: 'Recovery',
    text: 'A warm standby for the Controller, a copy every minute, promoted when you say - a witness in Consul or S3 makes the old one step down. With the Controller down, janusctl signs in with the fleet’s recovery kit; a rescue volume takes back a node that trusts nothing.',
  },
  { icon: Users, title: 'Accounts and access', text: 'Controller accounts with roles, MFA (TOTP or passkeys), single sign-on through OpenID Connect (Keycloak, a Synology, others), API tokens and access by node label; janusctl signs in with your SSH key.' },
  {
    icon: Bot,
    title: 'Claude Code',
    text: 'A Claude Code plugin teaches Claude janusctl: ask why a site answers 503 or to drain a server, and Claude reads your nodes and makes the change the way the docs do - validated on the node, on trial, one node at a time, with the role you give it. Nothing that reboots a node, moves its virtual IPs or touches its trust without your yes.',
  },
]

function LatestRelease() {
  const [rel, setRel] = useState(null)
  useEffect(() => {
    getJSON('/api/v1/versions')
      .then((list) => setRel(list?.find((r) => !r.prerelease) || null))
      .catch(() => {})
  }, [])
  if (!rel) return null
  return (
    <a className="release-pill" href={rel.url}>
      <Badge tone="accent">new</Badge> {rel.version} is out <ArrowRight size={14} />
    </a>
  )
}

// The Controller as the docs show it: screenshots of a real Controller
// and real nodes (make docs-screenshots), the one matching the theme.
const SCREENS = [
  {
    light: nodesLight,
    light1x: nodesLight1x,
    dark: nodesDark,
    dark1x: nodesDark1x,
    alt: "The Controller's node list: three nodes online, with their last minutes of CPU, requests and traffic, labels, version, HAProxy health, uptime and fleet trust",
    caption: 'Your fleet at a glance: every node, its release, its HAProxy, its trust.',
  },
  {
    light: overviewLight,
    light1x: overviewLight1x,
    dark: overviewDark,
    dark1x: overviewDark1x,
    alt: "A node's overview: its traffic across the top, gauges of its CPU, memory and storage, HAProxy connections and uptime, with live charts",
    caption: 'Each node live: its system and its traffic.',
  },
  {
    light: configLight,
    light1x: configLight1x,
    dark: configDark,
    dark1x: configDark1x,
    alt: "A node's HAProxy configuration in the Controller's editor",
    caption: 'HAProxy configured from the page - checked by the node before it applies.',
  },
]

// janusctl tui, made the same way (its traffic made up, as the charts').
const TERMINAL = [
  {
    light: tuiLight,
    light1x: tuiLight1x,
    dark: tuiDark,
    dark1x: tuiDark1x,
    alt: 'janusctl tui on a node: graphs of its CPU, memory, network and HAProxy sessions, its frontends and backends, services, processes, VRRP and firewall, and its events and logs',
    caption: 'janusctl tui: a node live in your terminal - or the whole fleet, one line per node.',
  },
]

function Screens({ screens }) {
  return (
    <div className="screens">
      {screens.map((s) => (
        <figure key={s.caption} className="screen">
          <img className="screen-light" src={s.light1x} srcSet={`${s.light1x} 1x, ${s.light} 2x`} alt={s.alt} width="1280" height="800" loading="lazy" decoding="async" />
          <img className="screen-dark" src={s.dark1x} srcSet={`${s.dark1x} 1x, ${s.dark} 2x`} alt={s.alt} width="1280" height="800" loading="lazy" decoding="async" />
          <figcaption className="muted">{s.caption}</figcaption>
        </figure>
      ))}
    </div>
  )
}

export default function Landing() {
  return (
    <>
      <section className="hero">
        <LatestRelease />
        <h1>
          An immutable Linux
          <br />
          for your <span className="accent">HAProxy</span> load balancers
        </h1>
        <p className="lead">
          Janus is a tiny, API-driven operating system built around HAProxy. It boots a verified, read-only image, has no shell to break into, and updates itself atomically - with a
          rollback when something goes wrong.
        </p>
        <div className="row hero-actions">
          <Link to="/builder" className="button primary big">
            <Hammer size={17} /> Build your image
          </Link>
          <Link to="/tour" className="button big">
            <CirclePlay size={17} /> Take the tour
          </Link>
          <a className="button big" href={`${REPO}/releases/latest`}>
            <Download size={17} /> Latest release
          </a>
          <a className="button big ghostish" href={REPO}>
            <GitBranch size={17} /> Source
          </a>
        </div>
        <div className="hero-facts">
          <div>
            <strong>17 MB</strong>
            <span>root filesystem, 4 binaries</span>
          </div>
          <div>
            <strong>0</strong>
            <span>shells, SSH daemons, package managers</span>
          </div>
          <div>
            <strong>mTLS</strong>
            <span>on every API call</span>
          </div>
          <div>
            <strong>A/B</strong>
            <span>updates, signed, with rollback</span>
          </div>
        </div>
      </section>

      <section className="section">
        <div className="grid grid-3">
          {PILLARS.map((p) => (
            <Card key={p.title} className="pillar">
              <div className="pillar-icon">
                <p.icon size={22} />
              </div>
              <h2>{p.title}</h2>
              <ul>
                {p.points.map((pt) => (
                  <li key={pt}>{pt}</li>
                ))}
              </ul>
            </Card>
          ))}
        </div>
      </section>

      <section className="section">
        <h2 className="section-title">Run a fleet from one page</h2>
        <Screens screens={SCREENS} />
      </section>

      <section className="section">
        <h2 className="section-title">Or from your terminal</h2>
        <Screens screens={TERMINAL} />
      </section>

      <section className="section">
        <h2 className="section-title">Everything a load balancer needs, nothing else</h2>
        <div className="grid grid-3">
          {FEATURES.map((f) => (
            <div key={f.title} className="feature">
              <f.icon size={18} className="feature-icon" />
              <div>
                <h3>{f.title}</h3>
                <p className="muted">{f.text}</p>
              </div>
            </div>
          ))}
        </div>
      </section>

      <section className="section">
        <h2 className="section-title">From image to fleet</h2>
        <div className="steps">
          <div className="step">
            <span className="step-n">1</span>
            <h3>Build</h3>
            <p className="muted">
              Choose your platform and extensions in the <Link to="/builder">image builder</Link>. Your choices get a schematic ID - the same choices, the same ID.
            </p>
          </div>
          <div className="step">
            <span className="step-n">2</span>
            <h3>Boot</h3>
            <p className="muted">
              Import the disk in Proxmox or KVM - or let the Controller create the VM on libvirt or Proxmox VE, the two platforms Janus supports. A node given nothing shows a
              one-time pairing code on its console, never a key. VMware, bare metal and Raspberry Pi are experimental,{' '}
              <Link to="/builder">waiting for testers</Link>.
            </p>
          </div>
          <div className="step">
            <span className="step-n">3</span>
            <h3>Manage</h3>
            <p className="muted">
              Add it to the <a href={`${DOCS}/dashboard/README.md`}>Janus Controller</a>, or drive it with <a href={`${DOCS}/janusctl.md#installing-janusctl`}>janusctl</a> (<code>apt install janusctl</code>): HAProxy configuration, certificates, network, firewall, monitoring.
            </p>
          </div>
          <div className="step">
            <span className="step-n">4</span>
            <h3>Update</h3>
            <p className="muted">The Controller finds the update built for the node&apos;s schematic and installs it on the idle slot - extensions included.</p>
          </div>
        </div>
      </section>

      <section className="section">
        <div className="grid grid-2">
          <Card title="Documentation" icon={BookOpen}>
            <ul className="links">
              <li>
                <a href={`${DOCS}/architecture.md`}>Architecture</a> <span className="muted">- immutability, trusted boot, PKI, SELinux</span>
              </li>
              <li>
                <a href={`${DOCS}/provisioning-a-node.md`}>Provisioning a node</a> <span className="muted">- install, Controller registration, NoCloud</span>
              </li>
              <li>
                <a href={`${DOCS}/image-factory.md`}>Image schematics and extensions</a>
              </li>
              <li>
                <a href={`${DOCS}/network-configuration.md`}>Network configuration</a> <span className="muted">- interfaces, VLANs, DNS, NTP</span>
              </li>
              <li>
                <a href={`${DOCS}/guide/kernel-tuning.md`}>Kernel tuning</a> <span className="muted">- HAProxy&apos;s kernel parameters, the CIS benchmark</span>
              </li>
              <li>
                <a href={`${DOCS}/packet-capture.md`}>Packet capture</a> <span className="muted">- and the</span>{' '}
                <a href={`${DOCS}/guide/connectivity-probe.md`}>connectivity test</a>
              </li>
              <li>
                <a href={`${DOCS}/api-routes.md`}>API reference</a>
              </li>
            </ul>
          </Card>
          <Card title="Get Janus" icon={Layers}>
            <ul className="links">
              <li>
                <Link to="/builder">Image builder</Link> <span className="muted">- your platform, your extensions</span>
              </li>
              <li>
                <a href={`${REPO}/releases`}>Releases</a> <span className="muted">- default images, update bundles, release notes</span>
              </li>
              <li>
                <a href="https://hub.docker.com/r/swenske/janus-controller">Janus Controller</a> <span className="muted">- Docker image of the web UI</span>
              </li>
              <li>
                <a href={REPO}>Source code</a> <span className="muted">- kernel config, init, janusd, SELinux policy, build pipeline</span>
              </li>
              <li>
                <a href={`${REPO}/issues`}>Issues</a>
              </li>
            </ul>
            <div className="notice warn" style={{ marginTop: '0.8rem' }}>
              <Gauge size={14} /> Janus is alpha software: expect breaking changes.
            </div>
          </Card>
        </div>
      </section>

      <section className="section cta">
        <Lock size={20} />
        <h2>Ready to try it?</h2>
        <Link to="/builder" className="button primary big">
          <RefreshCcw size={16} /> Open the image builder
        </Link>
      </section>
    </>
  )
}
