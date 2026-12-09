import { Check, Copy } from 'lucide-react'
import { useState } from 'react'
import { parse } from './markdown.js'

// Markdown renders markdown.js's blocks: React elements only, never
// HTML; links (the documentation's sites only) open in a new tab.

function Spans({ spans }) {
  return spans.map((s, i) => {
    switch (s.t) {
      case 'code':
        return <code key={i}>{s.v}</code>
      case 'strong':
        return (
          <strong key={i}>
            <Spans spans={s.c} />
          </strong>
        )
      case 'em':
        return (
          <em key={i}>
            <Spans spans={s.c} />
          </em>
        )
      case 'link':
        return (
          <a key={i} href={s.href} target="_blank" rel="noopener noreferrer">
            <Spans spans={s.c} />
          </a>
        )
      default:
        return <span key={i}>{s.v}</span>
    }
  })
}

function CodeBlock({ text, lang }) {
  const [copied, setCopied] = useState(false)
  const copy = () =>
    navigator.clipboard?.writeText(text).then(() => {
      setCopied(true)
      setTimeout(() => setCopied(false), 1500)
    })
  return (
    <div className="ai-code">
      <div className="ai-code-bar">
        <span className="muted small">{lang}</span>
        <button className="ghost small" onClick={copy} title="Copy">
          {copied ? <Check size={13} /> : <Copy size={13} />}
        </button>
      </div>
      <pre>
        <code>{text}</code>
      </pre>
    </div>
  )
}

function Blocks({ blocks }) {
  return blocks.map((b, i) => {
    switch (b.type) {
      case 'heading': {
        const H = `h${Math.min(6, b.level + 2)}`
        return (
          <H key={i}>
            <Spans spans={b.inline} />
          </H>
        )
      }
      case 'code':
        return <CodeBlock key={i} text={b.text} lang={b.lang} />
      case 'list': {
        const L = b.ordered ? 'ol' : 'ul'
        return (
          <L key={i} start={b.ordered ? b.start : undefined}>
            {b.items.map((it, j) => (
              <li key={j} style={it.depth ? { marginLeft: `${it.depth * 1.1}rem` } : undefined}>
                <Spans spans={it.inline} />
              </li>
            ))}
          </L>
        )
      }
      case 'table':
        return (
          <div key={i} className="ai-table">
            <table>
              <thead>
                <tr>
                  {b.header.map((c, j) => (
                    <th key={j}>
                      <Spans spans={c} />
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {b.rows.map((r, j) => (
                  <tr key={j}>
                    {r.map((c, k) => (
                      <td key={k}>
                        <Spans spans={c} />
                      </td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )
      case 'quote':
        return (
          <blockquote key={i}>
            <Blocks blocks={b.blocks} />
          </blockquote>
        )
      case 'hr':
        return <hr key={i} />
      default:
        return (
          <p key={i}>
            <Spans spans={b.inline} />
          </p>
        )
    }
  })
}

export default function Markdown({ text }) {
  return (
    <div className="ai-md">
      <Blocks blocks={parse(text)} />
    </div>
  )
}
