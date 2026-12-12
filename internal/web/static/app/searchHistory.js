// searchHistory.js -- Persist recent Search-pane queries in localStorage.
// Schema is localStorage-only (same rule as toast history): no SQLite.
const HISTORY_KEY = 'agentdeck.search_history'
const HISTORY_CAP = 20

export function loadSearchHistory() {
  try {
    const raw = localStorage.getItem(HISTORY_KEY)
    if (!raw) return []
    const parsed = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    return parsed
      .filter(s => typeof s === 'string' && s.trim())
      .map(s => s.trim())
      .slice(0, HISTORY_CAP)
  } catch (_) {
    return []
  }
}

export function rememberSearchQuery(query, existing = loadSearchHistory()) {
  const q = (query || '').trim()
  if (!q) return existing
  const lower = q.toLowerCase()
  const next = [q, ...existing.filter(s => s.toLowerCase() !== lower)].slice(0, HISTORY_CAP)
  try {
    localStorage.setItem(HISTORY_KEY, JSON.stringify(next))
  } catch (_) { /* private mode */ }
  return next
}

export { HISTORY_KEY, HISTORY_CAP }
