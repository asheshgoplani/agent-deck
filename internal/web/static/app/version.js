// version.js -- Version display helpers and the "What's new" panel.
//
// Contract (notes/CONTRACT.md, shared with the phone, Mac and TUI clients):
//   - GET /api/settings carries version, buildDate, latestVersion,
//     updateAvailable. Older servers may send only `version` (or nothing);
//     every caller here degrades to showing less, never to an error.
//   - GET /api/whats-new[?since=v] returns { version, entries: [{version,
//     date, items[]}] } from the changelog embedded in the binary.
//   - A machine is "outdated" when its version is known and older than the
//     newest version this client knows of; dev/unknown versions are never
//     marked. Mark text: "update available: X".
//   - "What's new" once per version: localStorage `agentdeck.whatsNew.seen`.
//     First visit stores silently; a different stored version gets one
//     dismissible toast; dismiss or open stores the current version.
import { html } from 'htm/preact'
import { signal } from '@preact/signals'
import { apiFetch } from './api.js'
import { addToast, removeToast } from './toasts.js'

export const WHATS_NEW_SEEN_KEY = 'agentdeck.whatsNew.seen'

function clean(v) {
  return typeof v === 'string' ? v.trim().replace(/^v/i, '') : ''
}

// isReleaseVersion: a plain dotted-number release ("1.16.41"). "dev", empty
// and Go pseudo versions ("0.0.0-2026...-abc") are not.
export function isReleaseVersion(v) {
  return /^\d+(\.\d+)*$/.test(clean(v))
}

// shownVersion: the version to label the top bar and footer with, without a
// leading "v": a release, a pre-release ("1.17.0-rc1") or a "+local" release
// build. '' for "dev", free text and local builds (Go pseudo, git describe,
// dirty), which stay out of the always-visible spots (Settings shows the raw
// string).
export function shownVersion(v) {
  const c = clean(v)
  if (!/^\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?(\+local[0-9A-Za-z.]*)?$/.test(c)) return ''
  if (/\d{14}-[0-9a-f]{12}|-\d+-g[0-9a-f]{4,}|dirty/.test(c)) return ''
  return c
}

// compareVersions: <0, 0, >0 like a sort comparator, numeric per part.
export function compareVersions(a, b) {
  const pa = clean(a).split('.').map(n => parseInt(n, 10) || 0)
  const pb = clean(b).split('.').map(n => parseInt(n, 10) || 0)
  const len = Math.max(pa.length, pb.length)
  for (let i = 0; i < len; i++) {
    const d = (pa[i] || 0) - (pb[i] || 0)
    if (d !== 0) return d
  }
  return 0
}

// newestKnownVersion: max release version across this server's settings
// (version, latestVersion) and every remote's version/latestVersion.
export function newestKnownVersion(settings, remotes) {
  const all = []
  if (settings) all.push(settings.version, settings.latestVersion)
  for (const r of remotes || []) {
    if (r) all.push(r.version, r.latestVersion)
  }
  let best = ''
  for (const v of all) {
    if (!isReleaseVersion(v)) continue
    if (!best || compareVersions(v, best) > 0) best = clean(v)
  }
  return best
}

// remoteVersionMark: '' when current or unknown; "update available: X" when
// the remote's known version is older than `newest`; "older" when only the
// server's `outdated` flag says so.
export function remoteVersionMark(remote, newest) {
  if (!remote || !isReleaseVersion(remote.version)) return ''
  if (isReleaseVersion(newest) && compareVersions(remote.version, newest) < 0) {
    return `update available: ${clean(newest)}`
  }
  return remote.outdated === true ? 'older' : ''
}

// displayVersion: "v1.16.41" for releases, the raw string otherwise ("dev").
export function displayVersion(v) {
  if (isReleaseVersion(v)) return 'v' + clean(v)
  return typeof v === 'string' ? v.trim() : ''
}

// ---- What's new ---------------------------------------------------------

// { open, loading, entries, error }
export const whatsNewSignal = signal({ open: false })

function readSeen() {
  try { return localStorage.getItem(WHATS_NEW_SEEN_KEY) || '' } catch (_) { return '' }
}
function writeSeen(v) {
  try { localStorage.setItem(WHATS_NEW_SEEN_KEY, v) } catch (_) { /* private mode */ }
}

// pendingToast is the "Updated to X" toast still on screen: { id, version }.
// Opening What's new any way (toast, Settings, top bar, footer) counts as
// seen: it stores the version and closes that toast (CONTRACT: open -> store).
let pendingToast = null
// openedSinceLoad: What's new was opened while the load check was still
// fetching; the check then stores the version and shows no toast.
let openedSinceLoad = false

// __resetWhatsNewForTests clears the module state between unit tests.
export function __resetWhatsNewForTests() {
  pendingToast = null
  openedSinceLoad = false
}

function markPendingSeen() {
  if (!pendingToast) return
  const { id, version } = pendingToast
  pendingToast = null
  writeSeen(version)
  removeToast(id)
}

async function fetchWhatsNew(since) {
  const path = since ? '/api/whats-new?since=' + encodeURIComponent(since) : '/api/whats-new'
  const data = await apiFetch('GET', path)
  return Array.isArray(data?.entries) ? data.entries : []
}

// openWhatsNew opens the panel. With `since`, it lists every release after
// that version; without, the running version's notes. `entries` may be
// passed when already fetched.
export async function openWhatsNew(since, entries) {
  markPendingSeen()
  openedSinceLoad = true
  if (Array.isArray(entries)) {
    whatsNewSignal.value = { open: true, loading: false, entries }
    return
  }
  whatsNewSignal.value = { open: true, loading: true, entries: [] }
  try {
    const list = await fetchWhatsNew(since)
    if (whatsNewSignal.value.open) whatsNewSignal.value = { open: true, loading: false, entries: list }
  } catch (_) {
    // Older server without /api/whats-new: an empty list reads as "no notes".
    if (whatsNewSignal.value.open) whatsNewSignal.value = { open: true, loading: false, entries: [] }
  }
}

export function closeWhatsNew() {
  whatsNewSignal.value = { open: false }
}

// checkWhatsNewOnLoad runs once per page load with the /api/settings body.
export async function checkWhatsNewOnLoad(settings) {
  const current = settings && settings.version
  if (!isReleaseVersion(current)) return
  const version = clean(current)
  const seen = readSeen()
  if (!seen) { writeSeen(version); return }
  if (clean(seen) === version) return
  openedSinceLoad = false
  let entries
  try {
    entries = await fetchWhatsNew(isReleaseVersion(seen) ? clean(seen) : '')
  } catch (_) {
    return // older server: try again next load, show nothing now
  }
  if (openedSinceLoad) { writeSeen(version); return } // opened while fetching: seen
  if (entries.length === 0) { writeSeen(version); return }
  const id = addToast(`Updated to ${version} · `, 'info', {
    key: 'whats-new',
    sticky: true,
    action: {
      label: "What's new",
      onClick: () => { pendingToast = null; writeSeen(version); openWhatsNew(seen, entries) },
    },
    onDismiss: () => { pendingToast = null; writeSeen(version) },
  })
  pendingToast = { id, version }
}

export function WhatsNewPanel() {
  const st = whatsNewSignal.value
  if (!st.open) return null
  const entries = st.entries || []
  return html`
    <div class="overlay" onClick=${closeWhatsNew}>
      <div class="dialog whats-new" data-testid="whats-new-panel" role="dialog" aria-label="What's new"
           onClick=${e => e.stopPropagation()}>
        <div class="dh">
          <div class="t">What's new</div>
          <button class="icon-btn" data-testid="whats-new-close" aria-label="Close" onClick=${closeWhatsNew}>✕</button>
        </div>
        <div class="db">
          ${st.loading
            ? html`<div class="wn-muted">Loading…</div>`
            : entries.length === 0
              ? html`<div class="wn-muted" data-testid="whats-new-empty">No release notes for this version.</div>`
              : entries.map(e => html`
                  <section key=${e.version} class="wn-entry" data-testid="whats-new-entry">
                    <div class="wn-head">${e.version}${e.date ? html`<span class="wn-date"> · ${e.date}</span>` : null}</div>
                    <ul class="wn-items">
                      ${(e.items || []).map((it, i) => html`<li key=${i} data-testid="whats-new-item">${it}</li>`)}
                    </ul>
                  </section>
                `)}
        </div>
      </div>
    </div>
  `
}
