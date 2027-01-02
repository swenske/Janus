import { Globe } from 'lucide-react'
import { Card } from '../../../shared/ui.jsx'
import { num } from '../../format.js'
import { countryName, operatorName, summary } from '../../places.js'

// How many countries and operators the summary names.
const TOP = 6

export function Country({ place }) {
  return place?.country ? <span title={place.country}>{countryName(place.country)}</span> : <span className="muted">–</span>
}

export function Operator({ place }) {
  const name = operatorName(place)
  return name ? <span title={place.asn ? `AS${place.asn}` : undefined}>{name}</span> : <span className="muted">–</span>
}

// Credit is what DB-IP's licence asks of a page that shows its data.
export function Credit({ places }) {
  if (!places.on || !places.dbip) return null
  return (
    <p className="small muted" style={{ margin: '0.6rem 0 0' }}>
      Countries and operators are approximate:{' '}
      <a href="https://db-ip.com" target="_blank" rel="noreferrer">
        IP Geolocation by DB-IP
      </a>
    </p>
  )
}

function Top({ label, rows }) {
  const more = rows.length - TOP
  return (
    <div className="grow" style={{ minWidth: '17rem' }}>
      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              <th>{label}</th>
              <th className="num">Matches</th>
              <th className="num">Addresses</th>
            </tr>
          </thead>
          <tbody>
            {rows.slice(0, TOP).map((r) => (
              <tr key={r.key}>
                <td>{r.name || <span className="muted">not known</span>}</td>
                <td className="num">{num(r.matches)}</td>
                <td className="num">{num(r.addresses)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {more > 0 && <div className="small muted">and {num(more)} more</div>}
    </div>
  )
}

// WhereFrom sums up the matches shown, by country and by operator.
export function WhereFrom({ hits, places }) {
  if (!places.on || !hits.length) return null
  const s = summary(hits, places.of)
  return (
    <Card title="Where they come from" icon={Globe}>
      <p className="small muted" style={{ marginTop: 0 }}>
        The matches listed below, by the country and the operator of their addresses. Nothing is refused for its country.
      </p>
      <div className="row" style={{ alignItems: 'flex-start', gap: '1.2rem', flexWrap: 'wrap' }}>
        <Top label="Country" rows={s.countries} />
        <Top label="Operator" rows={s.operators} />
      </div>
    </Card>
  )
}
