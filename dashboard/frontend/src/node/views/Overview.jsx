import { Activity, Archive, Cpu, Gauge, Server, Shuffle } from 'lucide-react'
import { useState } from 'react'
import Chart from '../../shared/chart/Chart.jsx'
import { Badge, Card, PageHeader, Stat, stateTone } from '../../shared/ui.jsx'
import { GaugeStat } from '../../shared/Gauge.jsx'
import { bytes, compact, cpuModels, cpuShape, dateTime, duration, num, percent, rate } from '../format.js'
import { logsTexts, logsVolume } from '../logsVolume.js'
import { CPU_FEATURES_DOCS, CPU_MODEL_DOCS, featureCount, missingNote, modelNote, tlsVerdict } from '../cpuFeatures.js'
import { CPU_MITIGATIONS_DOCS, flawMark, mitigationsSummary } from '../../shared/mitigations.js'
import { useMetrics, useNodeStatus, usePoll, useSSE } from '../hooks.jsx'
import { useMay } from '../may.js'
import { UpdateBadge } from './UpdateBadge.jsx'
import { useChartWindow } from '../chartWindow.js'
import WindowPicker from '../WindowPicker.jsx'
import { variantNote } from '../../variants.js'
import { fmtTime } from '../../shared/units.js'

function netTotal(p, dir) {
  if (!p.net) return undefined
  let sum = 0
  let any = false
  for (const [name, d] of Object.entries(p.net)) {
    if (name === 'lo' || d[dir] == null) continue
    sum += d[dir]
    any = true
  }
  return any ? sum : undefined
}

function RecentEvents() {
  const [events, setEvents] = useState([])
  useSSE('/api/stream/events', {
    onMessage: (data) => {
      try {
        const e = JSON.parse(data)
        // A stream opened again after a reboot sends the events it sent.
        setEvents((all) => (all.some((x) => x.id === e.id && x.time_ns === e.time_ns) ? all : [e, ...all].slice(0, 8)))
      } catch {
        // not an event payload
      }
    },
  })
  if (!events.length) return <div className="muted">No events yet.</div>
  return (
    <div className="stack" style={{ gap: '0.45rem' }}>
      {events.map((e) => (
        <div key={e.id} className="spread" style={{ flexWrap: 'nowrap' }}>
          <span className="event-type">{e.type}</span>
          <span className="muted small nowrap">{fmtTime(e.time_ns / 1e6)}</span>
        </div>
      ))}
    </div>
  )
}

// CPUFeatures: under the processor, what HAProxy's TLS gets from it,
// and folded, each instruction set the node's code looks for - present
// or missing, what it speeds up (cpuFeatures.js). Nothing from a node
// that doesn't say.
function CPUFeatures({ cpu }) {
  const verdict = tlsVerdict(cpu)
  if (!verdict) return null
  return (
    <>
      <div className={`small ${verdict.ok ? 'muted' : 'cpu-warn'}`}>{verdict.text}</div>
      <details className="cpu-features">
        <summary className="muted small">Instruction sets Janus uses: {featureCount(cpu)}</summary>
        <ul>
          {cpu.features.map((f) => (
            <li key={f.id} className={f.present ? '' : 'missing'}>
              <span className="cpu-mark" role="img" aria-label={f.present ? 'present' : 'missing'}>
                {f.present ? '✓' : '✗'}
              </span>
              <div>
                <div>
                  {f.name} <span className="mono small muted">{f.flags.join(' ')}</span>
                </div>
                <div className="muted small">{f.speeds}</div>
                {!f.present && <div className="small cpu-warn">{missingNote(f)}</div>}
              </div>
            </li>
          ))}
        </ul>
        <div className="muted small">
          {modelNote(cpu) && (
            <>
              A virtual machine: it has what its CPU model passes on from the host - <a href={CPU_MODEL_DOCS} target="_blank" rel="noreferrer">the CPU model of Proxmox VE machines</a>.{' '}
            </>
          )}
          <a href={CPU_FEATURES_DOCS} target="_blank" rel="noreferrer">What each one does</a>
        </div>
      </details>
    </>
  )
}

// CPUMitigations: under the processor, what the node's kernel does about
// its known speculative-execution flaws - the image's choice, and folded,
// those the processor is affected by in the kernel's words
// (shared/mitigations.js). Nothing from a node that doesn't say.
function CPUMitigations({ cpu }) {
  const summary = mitigationsSummary(cpu?.mitigations)
  if (!summary) return null
  const affected = cpu.mitigations.affected || []
  return (
    <>
      <div className={`small ${summary.ok ? 'muted' : 'cpu-warn'}`}>{summary.text}</div>
      {affected.length > 0 && (
        <details className="cpu-features">
          <summary className="muted small">What the kernel does about each flaw the processor has</summary>
          <ul>
            {affected.map((v) => (
              <li key={v.name} className={v.kind === 'vulnerable' ? 'missing' : ''}>
                <span className="cpu-mark" role="img" aria-label={flawMark(v.kind).label}>
                  {flawMark(v.kind).mark}
                </span>
                <div>
                  <span className="mono small">{v.name}</span> <span className={`small ${v.kind === 'vulnerable' ? 'cpu-warn' : 'muted'}`}>{v.state}</span>
                </div>
              </li>
            ))}
          </ul>
          <div className="muted small">
            <a href={CPU_MITIGATIONS_DOCS} target="_blank" rel="noreferrer">
              What the mitigations protect, and what they cost
            </a>
          </div>
        </details>
      )}
    </>
  )
}

// The filesystem a node fills: STATE, where its configuration, logs and
// uploads go - or, outside an image (a local-dev container), its root.
function stateMount(mounts) {
  const all = mounts?.mounts || []
  const m = all.find((x) => x.mounted_on === '/etc/.state') || all.find((x) => x.mounted_on === '/')
  const size = Number(m?.size_bytes) || 0
  return m && size ? { name: m.mounted_on === '/' ? '/' : 'STATE', size, used: size - (Number(m.available_bytes) || 0) } : null
}

export default function Overview() {
  const { points, latest, clock } = useMetrics()
  const { overview, check } = useNodeStatus()
  const services = usePoll('/api/system/services')
  const mounts = usePoll('/api/system/mounts', { every: 30000 })
  const disk = stateMount(mounts.data)
  const may = useMay()
  const logBoots = usePoll('/api/log-boots', { every: 30000, enabled: may('SystemService/LogBoots') })
  const logs = logsVolume(logBoots.data)
  const logsText = logs && logsTexts(logs)
  const [windowMs, setWindowMs] = useChartWindow()
  const WINDOW = windowMs || undefined
  const rx = latest && netTotal(latest, 'rx')
  const tx = latest && netTotal(latest, 'tx')

  const v = overview.data?.version
  const cpu = overview.data?.cpu
  const hap = latest?.hap
  const uptime = latest?.bootTime ? Date.now() / 1000 - latest.bootTime : undefined
  const uc = check.data

  return (
    <>
      <PageHeader title="Overview" subtitle="Live state of this node" actions={<WindowPicker value={windowMs} onChange={setWindowMs} />} />
      <Card
        title="Traffic (all interfaces)"
        icon={Activity}
        className="traffic-card"
        actions={
          <div className="traffic-figures">
            <span className="traffic-figure rx">
              <span className="chart-swatch" />
              Received <strong>{rx == null ? '–' : rate(rx)}</strong>
            </span>
            <span className="traffic-figure tx">
              <span className="chart-swatch" />
              Sent <strong>{tx == null ? '–' : rate(tx)}</strong>
            </span>
          </div>
        }
      >
        <Chart
          points={points}
          clock={clock}
          windowMs={WINDOW}
          height={230}
          legend={false}
          format={(x) => rate(x)}
          binary
          series={[
            { label: 'Received', color: 'var(--chart-2)', get: (p) => netTotal(p, 'rx') },
            { label: 'Sent', color: 'var(--chart-4)', get: (p) => netTotal(p, 'tx') },
          ]}
        />
      </Card>
      <div className={`grid ${logs ? 'overview-six' : 'grid-5'}`} style={{ marginBottom: '1rem' }}>
        <GaugeStat
          label="CPU"
          value={latest?.cpu}
          display={percent(latest?.cpu)}
          sub={latest ? `${cpu ? `${cpu.count} CPU${cpu.count === 1 ? '' : 's'} · ` : ''}load ${num(latest.load1, 2)} · ${num(latest.load5, 2)} · ${num(latest.load15, 2)}` : ''}
        />
        <GaugeStat
          label="Memory"
          color="var(--chart-2)"
          value={latest?.memPct}
          display={percent(latest?.memPct)}
          sub={latest?.memTotal ? `${bytes(latest.memUsed)} of ${bytes(latest.memTotal)}` : ''}
        />
        <GaugeStat
          label={disk?.name === '/' ? 'Disk' : 'STATE'}
          color="var(--chart-4)"
          value={disk ? (disk.used / disk.size) * 100 : undefined}
          sub={disk ? `${bytes(disk.used)} of ${bytes(disk.size)}` : mounts.data ? 'not mounted' : ''}
        />
        {logs && (
          // How far back the logs go in its middle, the ring's fill around
          // it - full once it went round, its normal state: never amber or
          // red (logsVolume.js).
          <GaugeStat
            label="LOGS"
            color="var(--chart-3)"
            value={logs.full ? logs.ring : logs.used}
            max={logs.ring}
            display={logsText.display}
            thresholds={[100, 100]}
            sub={
              <span className="logs-sub" title={logsText.title}>
                {logsText.lines.map((l) => (
                  <span key={l}>{l}</span>
                ))}
              </span>
            }
          />
        )}
        <Stat
          label="HAProxy connections"
          value={hap?.up ? num(hap.conns) : '–'}
          sub={hap?.up ? `${hap.reqRate != null ? `${num(hap.reqRate, 1)} req/s · ` : ''}max ${compact(hap.maxConns)}` : hap ? <span title={hap.error}>not answering on its stats socket</span> : ''}
          tone={hap && !hap.up ? 'danger' : undefined}
        />
        <Stat label="Uptime" value={duration(uptime)} sub={latest?.bootTime ? `since ${dateTime(latest.bootTime * 1000)}` : ''} />
      </div>

      <div className="grid grid-2" style={{ marginBottom: '1rem' }}>
        <Card title="CPU & memory" icon={Cpu}>
          <Chart
            points={points}
            clock={clock}
            windowMs={WINDOW}
            yMax={100}
            format={(x) => `${x.toFixed(0)}%`}
            series={[
              { label: 'CPU', color: 'var(--chart-1)', get: (p) => p.cpu },
              { label: 'Memory', color: 'var(--chart-2)', get: (p) => p.memPct },
            ]}
          />
        </Card>
        <Card title="HAProxy traffic" icon={Shuffle}>
          <Chart
            points={points}
            clock={clock}
            windowMs={WINDOW}
            format={(x) => compact(x)}
            series={[
              { label: 'Requests/s', color: 'var(--chart-1)', get: (p) => p.hap?.reqRate },
              { label: 'Connections', color: 'var(--chart-3)', get: (p) => p.hap?.conns },
            ]}
          />
        </Card>
        <Card title="Node" icon={Gauge}>
          <dl className="kv">
            <dt>Hostname</dt>
            <dd className="mono">{overview.data?.hostname || '…'}</dd>
            <dt>Janus</dt>
            <dd>
              <span className="mono">{v?.version || '…'}</span>
            </dd>
            <dt>Boot slot</dt>
            <dd>{v?.active_slot ? <Badge tone="info">slot {v.active_slot}</Badge> : <span className="muted">not an A/B boot</span>}</dd>
            <dt>Kernel</dt>
            <dd>
              <span className="mono">{v?.kernel_version || '…'}</span>
              {v?.kernel?.variant && <span className="muted small"> · {variantNote(v.kernel, 'track')}</span>}
            </dd>
            <dt>CPU</dt>
            <dd>
              {cpu ? (
                <>
                  <div>{cpuModels(cpu)}</div>
                  <div className="muted small">{cpuShape(cpu)}</div>
                  <CPUFeatures cpu={cpu} />
                  <CPUMitigations cpu={cpu} />
                </>
              ) : (
                <span className="muted">{overview.data ? '–' : '…'}</span>
              )}
            </dd>
            <dt>Architecture</dt>
            <dd className="mono">{v ? v.arch || '–' : '…'}</dd>
            <dt>Go</dt>
            <dd className="mono">{v?.go_version || '…'}</dd>
            <dt>HAProxy</dt>
            <dd>
              <span className="mono">{v?.haproxy?.version || hap?.version || '–'}</span>
              {v?.haproxy?.variant && <span className="muted small"> · {variantNote(v.haproxy, 'branch')}</span>}
            </dd>
            <dt>Memory</dt>
            <dd>{latest?.memTotal ? `${bytes(latest.memTotal)} · ${bytes(latest.memUsed)} used` : '…'}</dd>
          </dl>
        </Card>
      </div>

      <div className="grid grid-3">
        <Card title="Services" icon={Server} actions={<a href="#/system/services">Manage</a>}>
          <div className="stack" style={{ gap: '0.5rem' }}>
            {(services.data?.services || []).map((s) => (
              <div key={s.id} className="spread">
                <span className="mono">{s.id}</span>
                <span className="row">
                  <Badge tone={stateTone(s.state)} dot>
                    {s.state}
                  </Badge>
                  <Badge tone={stateTone(s.health)}>{s.health}</Badge>
                </span>
              </div>
            ))}
          </div>
        </Card>
        <Card title="Release" icon={Archive} actions={<a href="#/system/update">Update</a>}>
          {check.error ? (
            <div className="muted small">Update check unavailable: {String(check.error.message)}</div>
          ) : (
            <div className="stack" style={{ gap: '0.5rem' }}>
              <div className="spread">
                <span className="muted">Running</span>
                <span className="mono">{v?.version || '…'}</span>
              </div>
              <div className="spread">
                <span className="muted">Latest</span>
                <span className="mono">{uc ? uc.latest || '–' : '…'}</span>
              </div>
              {uc?.extensions?.length > 0 && (
                <div className="spread">
                  <span className="muted">Extensions</span>
                  <span className="small">{uc.extensions.join(', ')}</span>
                </div>
              )}
              <div>
                <UpdateBadge uc={uc} />
              </div>
            </div>
          )}
        </Card>
        <Card title="Recent events" icon={Activity} actions={<a href="#/events">All events</a>}>
          <RecentEvents />
        </Card>
      </div>
    </>
  )
}
