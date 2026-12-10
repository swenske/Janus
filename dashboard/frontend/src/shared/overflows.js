import { useEffect, useState } from 'react'

// useOverflows: whether an element scrolls - its content wider or taller
// than its box -, followed as the box or its content change size (a
// narrower window, the assistant's panel opening beside the page, rows
// filtered out). A box that scrolls has to take the keyboard's focus,
// or the keyboard can't scroll it (axe scrollable-region-focusable);
// one that doesn't shouldn't add a stop to the tab order.
export function useOverflows(ref) {
  const [overflows, setOverflows] = useState(false)
  useEffect(() => {
    const el = ref.current
    if (!el || typeof ResizeObserver === 'undefined') return undefined
    const check = () => setOverflows(el.scrollWidth > el.clientWidth + 1 || el.scrollHeight > el.clientHeight + 1)
    const ro = new ResizeObserver(check)
    ro.observe(el)
    for (const child of el.children) ro.observe(child)
    check()
    return () => ro.disconnect()
  }, [ref])
  return overflows
}
