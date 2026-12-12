// usageMeter.js -- the footer's per-account usage meter.
//
// /api/system/stats carries an "accounts" block: each Claude account slot's
// 5h and 7d windows as the provider reported them (percent used, reset time,
// level ok|warn|critical computed server side at 80% / 95%). This turns that
// block into short footer labels. Pure: no signals, no DOM, so it is tested
// directly (tests/web/unit/usageMeter.test.js).
import { humanizeSince } from './timeFmt.js'

const LEVEL_RANK = { ok: 0, warn: 1, critical: 2 }

const UNKNOWN_TEXT = {
  no_feed: 'usage feed not wired (run: agent-deck hooks install)',
  no_data: 'no usage data yet',
  unreadable: 'usage file unreadable',
}

// resetIn renders the provider's own reset as "resets in 1h20m"; nothing
// when the provider reported none (no invented promise).
export function resetIn(resetsAt, nowSec) {
  if (typeof resetsAt !== 'number') return ''
  const left = resetsAt - nowSec
  if (left <= 0) return 'window has reset'
  const d = Math.floor(left / 86400)
  const h = Math.floor((left % 86400) / 3600)
  const m = Math.floor((left % 3600) / 60)
  if (d > 0) return `resets in ${d}d${h}h`
  if (h > 0) return `resets in ${h}h${m}m`
  return `resets in ${Math.max(m, 1)}m`
}

function windowPart(label, w, nowSec) {
  if (!w || typeof w.percent !== 'number') return null
  const level = LEVEL_RANK[w.level] !== undefined ? w.level : 'ok'
  const reset = resetIn(w.resets_at, nowSec)
  return {
    text: `${label} ${Math.round(w.percent)}%`,
    detail: `${label} ${w.percent.toFixed(1)}%${reset ? ' ' + reset : ''}`,
    level,
  }
}

// accountMeters returns one item per account: {name, text, title, level}.
// level is the worst window's level, or 'unknown' when no window is known.
// A stale snapshot keeps its numbers but is marked, never shown as current.
export function accountMeters(accounts, nowSec) {
  if (!Array.isArray(accounts)) return []
  return accounts.filter(a => a && typeof a.name === 'string').map(a => {
    const parts = [windowPart('5h', a.five_hour, nowSec), windowPart('7d', a.seven_day, nowSec)].filter(Boolean)
    if (!a.known || parts.length === 0) {
      const why = a.known ? 'no current window' : (UNKNOWN_TEXT[a.unknown_reason] || 'usage unknown')
      return { name: a.name, text: `${a.name} —`, title: `${a.name}: ${why}`, level: 'unknown' }
    }
    let level = 'ok'
    for (const p of parts) if (LEVEL_RANK[p.level] > LEVEL_RANK[level]) level = p.level
    const updated = typeof a.updated_at === 'number' && a.updated_at > 0
      ? `updated ${humanizeSince((nowSec - a.updated_at) * 1000)}` : 'updated at an unknown time'
    const stale = a.stale ? ' (stale)' : ''
    return {
      name: a.name,
      text: `${a.name} ${parts.map(p => p.text).join(' · ')}${stale}`,
      title: `${a.name}: ${parts.map(p => p.detail).join(' · ')} · ${updated}${stale}`,
      level,
      stale: !!a.stale,
    }
  })
}
