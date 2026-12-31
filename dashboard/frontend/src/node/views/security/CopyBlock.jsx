import { Copy } from 'lucide-react'
import { useRef } from 'react'
import { useOverflows } from '../../../shared/overflows.js'
import { useToast } from '../../../shared/ui.jsx'

// CopyBlock shows lines to put in a configuration, with a button that
// copies them: the Security and WAF pages' lines for HAProxy's frontends.
export default function CopyBlock({ label, text }) {
  const toast = useToast()
  // Wider than a narrow window, the lines scroll in their box, which then
  // takes the keyboard's focus.
  const pre = useRef(null)
  const scrolls = useOverflows(pre)
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text + '\n')
      toast(`${label} copied`)
    } catch {
      toast('Copy failed - select the text instead', 'warn')
    }
  }
  return (
    <div className="stack" style={{ gap: '0.3rem' }}>
      <div className="spread">
        <strong>{label}</strong>
        <button className="small" onClick={copy}>
          <Copy size={13} /> Copy
        </button>
      </div>
      <pre ref={pre} className="code" {...(scrolls ? { tabIndex: 0, role: 'region', 'aria-label': label } : {})}>
        {text}
      </pre>
    </div>
  )
}
