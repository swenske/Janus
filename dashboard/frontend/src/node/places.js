// The words and the counts for where addresses come from (usePlaces.js
// asks): kept apart, without React, for npm test.

const names = new Intl.DisplayNames(['en'], { type: 'region', fallback: 'code' })

// countryName is a country code's name in English, the code when it
// names none.
export function countryName(code) {
  if (!code) return ''
  try {
    return names.of(code) || code
  } catch {
    return code
  }
}

// operatorName is the network's operator, its number when it has no name.
export function operatorName(place) {
  return place?.org || (place?.asn ? `AS${place.asn}` : '')
}

// summary counts hits by country and by operator, the most first: for
// each the matches and the different addresses. What isn't known is
// counted under an empty name.
export function summary(hits, of) {
  const group = (key, label) => {
    const rows = new Map()
    for (const h of hits) {
      const place = of(h.address)
      const k = key(place)
      const row = rows.get(k) || { key: k, name: label(place), matches: 0, seen: new Set() }
      row.matches++
      row.seen.add(h.address)
      rows.set(k, row)
    }
    return [...rows.values()]
      .map(({ seen, ...row }) => ({ ...row, addresses: seen.size }))
      .sort((a, b) => b.matches - a.matches || a.name.localeCompare(b.name))
  }
  return {
    countries: group((p) => p?.country || '', (p) => countryName(p?.country)),
    operators: group((p) => String(p?.asn || ''), operatorName),
  }
}
