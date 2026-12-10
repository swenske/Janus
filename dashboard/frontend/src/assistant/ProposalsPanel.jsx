import { X } from 'lucide-react'
import { useEffect } from 'react'
import './assistant.css'
import Waiting from './Waiting.jsx'

const WIDTH = 440

// ProposalsPanel is the panel when the assistant's chat is off but MCP
// clients may propose: only their proposals, to decide.
export default function ProposalsPanel({ open, items, onClose, onDecided }) {
  // Beside the page on a wide screen, as the chat's panel.
  useEffect(() => {
    const root = document.documentElement
    const apply = () => {
      root.style.setProperty('--ai-width', `${WIDTH}px`)
      document.body.classList.toggle('ai-pushed', open && window.innerWidth >= 1200)
    }
    apply()
    window.addEventListener('resize', apply)
    return () => {
      window.removeEventListener('resize', apply)
      document.body.classList.remove('ai-pushed')
    }
  }, [open])
  return (
    <aside className="ai-panel" hidden={!open} style={{ width: WIDTH }} aria-label="Proposals from your MCP clients">
      <header className="ai-head">
        <div className="spread">
          <strong>Your MCP clients&apos; proposals</strong>
          <button className="ghost" onClick={onClose} title="Close (Alt+Shift+A)" aria-label="Close">
            <X size={15} />
          </button>
        </div>
        <p className="muted small">An MCP client (janusctl mcp, Claude Code…) only proposes: each change is applied once you approve it, with your rights.</p>
      </header>
      <div className="ai-body" tabIndex={0} role="region" aria-label="Proposals">{items?.length ? <Waiting items={items} onDecided={onDecided} /> : <p className="muted small">Nothing waits for you.</p>}</div>
    </aside>
  )
}
