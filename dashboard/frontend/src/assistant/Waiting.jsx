import ProposalCard from './Proposal.jsx'

// Waiting are the proposals the account's MCP clients made: no
// conversation of this page waits for them - they're decided here,
// in edit mode, like a conversation's.
export default function Waiting({ items, onDecided }) {
  if (!items?.length) return null
  return (
    <section className="ai-waiting stack" aria-label="Proposals from your MCP clients">
      <p className="muted small">From your MCP clients - decided here, as you:</p>
      {items.map((p) => (
        <ProposalCard key={p.id} p={p} onDecided={onDecided} />
      ))}
    </section>
  )
}
