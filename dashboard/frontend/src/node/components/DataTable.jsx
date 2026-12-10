import { ArrowDown, ArrowUp, Search } from 'lucide-react'
import { useMemo, useRef, useState } from 'react'
import { useOverflows } from '../../shared/overflows.js'

// DataTable: sortable columns, optional text filter across every column.
// columns: [{key, label, get?(row), render?(row), num?, width?, className?}]
// With maxHeight the table scrolls in its own box, which then takes the
// keyboard's focus (arrows scroll it) - a region named label; so does a
// table wider than its box (a narrow window, the assistant's panel
// open beside the page), while it is.
export default function DataTable({ columns, rows, filterable = true, initialSort, empty = 'Nothing to show', maxHeight, toolbar, label }) {
  const [sort, setSort] = useState(initialSort || { key: null, dir: 1 })
  const [q, setQ] = useState('')
  const wrap = useRef(null)
  const focusable = useOverflows(wrap) || !!maxHeight

  const shown = useMemo(() => {
    const value = (col, row) => (col.get ? col.get(row) : row[col.key])
    let out = rows || []
    if (q) {
      const needle = q.toLowerCase()
      out = out.filter((r) => columns.some((c) => String(value(c, r) ?? '').toLowerCase().includes(needle)))
    }
    if (sort.key) {
      const col = columns.find((c) => c.key === sort.key)
      out = [...out].sort((a, b) => {
        const va = value(col, a)
        const vb = value(col, b)
        if (va == null) return 1
        if (vb == null) return -1
        return (typeof va === 'number' && typeof vb === 'number' ? va - vb : String(va).localeCompare(String(vb), undefined, { numeric: true })) * sort.dir
      })
    }
    return out
  }, [rows, columns, q, sort])

  return (
    <div className="stack">
      {(filterable || toolbar) && (
        <div className="row">
          {filterable && (
            <label className="search">
              <Search size={14} />
              <input placeholder="Filter…" value={q} onChange={(e) => setQ(e.target.value)} />
            </label>
          )}
          <span className="muted small">
            {shown.length}
            {rows && shown.length !== rows.length ? ` of ${rows.length}` : ''} rows
          </span>
          <span className="grow" />
          {toolbar}
        </div>
      )}
      <div ref={wrap} className="table-wrap" style={maxHeight ? { maxHeight } : undefined} {...(focusable ? { tabIndex: 0, role: 'region', 'aria-label': label || 'Table' } : {})}>
        <table>
          <thead>
            <tr>
              {columns.map((c) => (
                <th
                  key={c.key}
                  className={`sortable ${c.num ? 'num' : ''} ${c.className || ''}`}
                  style={c.width ? { width: c.width } : undefined}
                  onClick={() => setSort((s) => ({ key: c.key, dir: s.key === c.key ? -s.dir : c.num ? -1 : 1 }))}
                >
                  <span className="row" style={{ gap: '0.2rem', justifyContent: c.num ? 'flex-end' : 'flex-start', flexWrap: 'nowrap' }}>
                    {c.label}
                    {sort.key === c.key && (sort.dir > 0 ? <ArrowUp size={12} /> : <ArrowDown size={12} />)}
                  </span>
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {shown.length === 0 ? (
              <tr>
                <td colSpan={columns.length} className="empty">
                  {empty}
                </td>
              </tr>
            ) : (
              shown.map((r, i) => (
                <tr key={r.__key ?? i}>
                  {columns.map((c) => (
                    <td key={c.key} className={`${c.num ? 'num' : ''} ${c.className || ''}`}>
                      {c.render ? c.render(r) : (c.get ? c.get(r) : r[c.key]) ?? ''}
                    </td>
                  ))}
                </tr>
              ))
            )}
          </tbody>
        </table>
      </div>
    </div>
  )
}
