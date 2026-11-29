// phoneList.js -- pure helpers for the phone session list: the status
// filters, the search match and the selection key of a remote session.
import { sessionAttention } from './sessionAttention.js'

export const PHONE_FILTERS = [
  ['all', 'All'],
  ['running', 'Running'],
  ['waiting', 'Waiting for input'],
  ['attention', 'Needs attention'],
]

export function filterLabel(key) {
  return (PHONE_FILTERS.find(([k]) => k === key) || PHONE_FILTERS[0])[1]
}

export function statusMatches(session, filter) {
  if (filter === 'running') return session.status === 'running'
  if (filter === 'waiting') return session.status === 'waiting'
  if (filter === 'attention') return !!sessionAttention(session)
  return true
}

// needle is already trimmed and lowercased. extra is more text to search,
// such as the remote's name.
export function searchMatches(session, needle, extra = '') {
  if (!needle) return true
  return `${session.title || ''} ${session.group || ''} ${extra}`.toLowerCase().includes(needle)
}

// A remote session is selected as remote:<name>:<id>, each part URI-encoded,
// so neither part can contain the separator. App.js writes it as /s/<key>.
export function remoteSessionKey(remoteName, sessionId) {
  return 'remote:' + encodeURIComponent(remoteName) + ':' + encodeURIComponent(sessionId)
}

export function parseRemoteSessionKey(key) {
  const match = /^remote:([^:]*):([^:]+)$/.exec(key || '')
  if (!match) return null
  try {
    return { remoteName: decodeURIComponent(match[1]), sessionId: decodeURIComponent(match[2]) }
  } catch (_) {
    return null
  }
}
