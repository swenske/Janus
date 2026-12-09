// The assistant's answers as blocks for React: the Markdown a model
// writes - headings, paragraphs, lists, code, tables, quotes - and
// nothing else. No HTML (shown as text), no images (their text only),
// and a link only to the documentation's two sites and the project on
// GitHub (its releases, issues, pull requests): an answer is the
// model's, whatever a node's log asked it to write - a same-origin link
// (/nodes/<id>/api/...) would be a request in the user's name.

const ALLOWED = ['https://janus.sw-servers.net/', 'https://docs.haproxy.org/', 'https://github.com/swenske/Janus/']

export function linkAllowed(href) {
  if (typeof href !== 'string') return false
  let u
  try {
    u = new URL(href)
  } catch {
    return false
  }
  if (u.username || u.password) return false
  return ALLOWED.some((a) => u.href.startsWith(a))
}

// inline parses a line's spans: `code`, **strong**, *em* / _em_,
// [text](url), bare https:// URLs.
export function inline(s) {
  const out = []
  let text = ''
  const flush = () => {
    if (text) out.push({ t: 'text', v: text })
    text = ''
  }
  let i = 0
  while (i < s.length) {
    const c = s[i]
    if (c === '\\' && i + 1 < s.length && /[\\`*_[\]()#|<>-]/.test(s[i + 1])) {
      text += s[i + 1]
      i += 2
      continue
    }
    if (c === '`') {
      const n = s.slice(i).match(/^(`+)/)[1].length
      const end = s.indexOf('`'.repeat(n), i + n)
      if (end > 0) {
        flush()
        out.push({ t: 'code', v: s.slice(i + n, end).replace(/^ (.*) $/, '$1') })
        i = end + n
        continue
      }
    }
    if ((c === '*' || c === '_') && s[i + 1] === c) {
      const end = s.indexOf(c + c, i + 2)
      if (end > i + 2) {
        flush()
        out.push({ t: 'strong', c: inline(s.slice(i + 2, end)) })
        i = end + 2
        continue
      }
    }
    if ((c === '*' || c === '_') && s[i + 1] && s[i + 1] !== ' ' && (c === '*' || i === 0 || /\W/.test(s[i - 1]))) {
      const re = c === '*' ? /\*(?!\*)/g : /_(?!_)(?=\W|$)/g
      re.lastIndex = i + 1
      const m = re.exec(s)
      if (m && m.index > i + 1 && s[m.index - 1] !== ' ') {
        flush()
        out.push({ t: 'em', c: inline(s.slice(i + 1, m.index)) })
        i = m.index + 1
        continue
      }
    }
    if (c === '!' && s[i + 1] === '[') {
      // an image: its text only
      const m = s.slice(i).match(/^!\[([^\]]*)\]\(([^)\s]*)[^)]*\)/)
      if (m) {
        text += m[1] ? `[image: ${m[1]}]` : '[image]'
        i += m[0].length
        continue
      }
    }
    if (c === '[') {
      const m = s.slice(i).match(/^\[([^\]]+)\]\(\s*<?([^)\s>]*)>?(?:\s+"[^"]*")?\s*\)/)
      if (m) {
        flush()
        if (linkAllowed(m[2])) out.push({ t: 'link', href: new URL(m[2]).href, c: inline(m[1]) })
        else {
          out.push(...inline(m[1]))
          if (m[2] && m[2] !== m[1]) out.push({ t: 'text', v: ` (${m[2]})` })
        }
        i += m[0].length
        continue
      }
    }
    if (c === 'h' && /^https?:\/\//.test(s.slice(i)) && (i === 0 || /[\s(]/.test(s[i - 1]))) {
      let url = s.slice(i).match(/^https?:\/\/[^\s<>"'`]+/)[0]
      url = url.replace(/[.,;:!?)\]]+$/, '')
      flush()
      out.push(linkAllowed(url) ? { t: 'link', href: new URL(url).href, c: [{ t: 'text', v: url }] } : { t: 'text', v: url })
      i += url.length
      continue
    }
    text += c
    i++
  }
  flush()
  // join neighbouring text spans
  const joined = []
  for (const sp of out) {
    const last = joined[joined.length - 1]
    if (sp.t === 'text' && last?.t === 'text') last.v += sp.v
    else joined.push(sp)
  }
  return joined
}

const tableSep = /^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$/

function cells(line) {
  let l = line.trim()
  if (l.startsWith('|')) l = l.slice(1)
  if (l.endsWith('|') && !l.endsWith('\\|')) l = l.slice(0, -1)
  const out = []
  let cur = ''
  let code = false
  for (let i = 0; i < l.length; i++) {
    const c = l[i]
    if (c === '\\' && l[i + 1] === '|') {
      cur += '|'
      i++
    } else if (c === '`') {
      code = !code
      cur += c
    } else if (c === '|' && !code) {
      out.push(cur.trim())
      cur = ''
    } else cur += c
  }
  out.push(cur.trim())
  return out
}

// parse turns Markdown into blocks.
export function parse(md) {
  const lines = String(md ?? '').replace(/\r\n?/g, '\n').split('\n')
  const blocks = []
  let para = []
  const endPara = () => {
    if (para.length) blocks.push({ type: 'paragraph', inline: inline(para.join(' ')) })
    para = []
  }
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]
    const fence = line.match(/^\s*(```+|~~~+)\s*([\w+-]*)/)
    if (fence) {
      endPara()
      const close = fence[1]
      const body = []
      i++
      while (i < lines.length && !lines[i].trim().startsWith(close)) body.push(lines[i++])
      blocks.push({ type: 'code', lang: fence[2] || '', text: body.join('\n') })
      continue
    }
    if (!line.trim()) {
      endPara()
      continue
    }
    const h = line.match(/^(#{1,6})\s+(.*?)\s*#*\s*$/)
    if (h) {
      endPara()
      blocks.push({ type: 'heading', level: h[1].length, inline: inline(h[2]) })
      continue
    }
    if (/^\s*([-*_])\s*(\1\s*){2,}$/.test(line)) {
      endPara()
      blocks.push({ type: 'hr' })
      continue
    }
    if (line.includes('|') && i + 1 < lines.length && tableSep.test(lines[i + 1])) {
      endPara()
      const header = cells(line).map(inline)
      i += 2
      const rows = []
      while (i < lines.length && lines[i].includes('|') && lines[i].trim()) rows.push(cells(lines[i++]).map(inline))
      i--
      blocks.push({ type: 'table', header, rows })
      continue
    }
    if (/^\s*>/.test(line)) {
      endPara()
      const body = []
      while (i < lines.length && /^\s*>/.test(lines[i])) body.push(lines[i++].replace(/^\s*>\s?/, ''))
      i--
      blocks.push({ type: 'quote', blocks: parse(body.join('\n')) })
      continue
    }
    const li = line.match(/^(\s*)([-*+]|\d{1,9}[.)])\s+(.*)$/)
    if (li) {
      endPara()
      const ordered = /\d/.test(li[2])
      const items = []
      const start = ordered ? parseInt(li[2], 10) : 1
      while (i < lines.length) {
        const m = lines[i].match(/^(\s*)([-*+]|\d{1,9}[.)])\s+(.*)$/)
        if (m) {
          items.push({ depth: Math.min(3, Math.floor(m[1].replace(/\t/g, '  ').length / 2)), text: m[3] })
          i++
        } else if (lines[i].trim() && /^\s{2,}/.test(lines[i]) && items.length) {
          items[items.length - 1].text += ' ' + lines[i].trim()
          i++
        } else break
      }
      i--
      blocks.push({ type: 'list', ordered, start, items: items.map((it) => ({ depth: it.depth, inline: inline(it.text) })) })
      continue
    }
    para.push(line.trim())
  }
  endPara()
  return blocks
}
