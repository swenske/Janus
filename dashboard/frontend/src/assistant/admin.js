// The AI assistant page's draft: the settings as the API takes them,
// the view's extras (locked, has_key) left out.

export const KINDS = [
  { id: 'anthropic', label: 'Anthropic (Claude)', model: 'claude-opus-5-5', key: 'An API key from the Claude Console' },
  { id: 'openai', label: 'OpenAI-compatible (OpenAI, Mistral, OpenRouter, Ollama, LM Studio, vLLM…)', model: '', key: 'An API key - none for most local servers' },
  { id: 'gemini', label: 'Google Gemini', model: '', key: 'An API key from Google AI Studio' },
]

export function newConnector(existing) {
  let n = 1
  const ids = new Set(existing.map((c) => c.id))
  while (ids.has(`ai-${n}`)) n++
  return { id: `ai-${n}`, name: 'Claude', kind: 'anthropic', base_url: '', api_key: '', model: 'claude-opus-5-5', models: [], effort: '', no_fallbacks: false, tls: {}, proxy: '', allow_http: false, compact: false, retention: '' }
}

// saved says whether a connector's ID is saved already (then it can't
// change). A view without connectors may say null.
export function saved(view, id) {
  return (view.connectors || []).some((x) => x.id === id)
}

export function draftOf(view) {
  return {
    policy: { ...view.policy },
    mcp: !!view.mcp,
    connectors: (view.connectors || []).map((c) => ({ ...c, api_key: '', models: c.models || [], tls: c.tls || {} })),
  }
}

export function settingsOf(draft) {
  return {
    policy: {
      ...draft.policy,
      retention_days: Number(draft.policy.retention_days) || 30,
      max_tool_calls: Number(draft.policy.max_tool_calls) || 30,
      daily_tokens: Number(draft.policy.daily_tokens) || 0,
    },
    mcp: !!draft.mcp,
    connectors: draft.connectors.map((c) => ({
      ...c,
      models: (Array.isArray(c.models) ? c.models : String(c.models).split(',')).map((m) => m.trim()).filter(Boolean),
    })),
  }
}

export function dirty(draft, view) {
  if (!draft || !view) return false
  return JSON.stringify(settingsOf(draft)) !== JSON.stringify(settingsOf(draftOf(view))) || draft.connectors.some((c) => c.api_key)
}

// leaves names what turning the assistant on sends where, for the
// admin's confirmation.
export function leaves(draft) {
  const c = draft.connectors.find((x) => x.id === draft.policy.default_connector) || draft.connectors[0]
  return {
    host: c ? hostOf(c) : '',
    pseudonymize: !!draft.policy.pseudonymize,
    proposals: !!draft.policy.proposals,
    github: !draft.policy.github_off,
    role: draft.policy.min_role,
  }
}

export function hostOf(c) {
  let base = c.base_url
  if (!base) base = { anthropic: 'https://api.anthropic.com', openai: 'https://api.openai.com/v1', gemini: 'https://generativelanguage.googleapis.com' }[c.kind] || ''
  try {
    return new URL(base).host
  } catch {
    return base
  }
}
