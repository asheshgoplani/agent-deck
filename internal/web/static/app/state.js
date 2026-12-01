// state.js -- Shared signals for vanilla JS <-> Preact bridge
// Vanilla JS imports these and sets .value on SSE updates.
// Preact components import these and read .value reactively.
import { signal } from '@preact/signals'
import { apiFetch } from './api.js'
import { activeTabSignal } from './uiState.js'
import { normalizeOsc52Mode } from './terminalClipboard.js'

// Session data from SSE snapshot
export const sessionsSignal = signal([])

// Archived sessions from GET /api/sessions/archived
export const archivedSessionsSignal = signal([])

// Currently selected session ID
export const selectedIdSignal = signal(null)

// Currently selected group path, or null. MUTUALLY EXCLUSIVE with
// selectedIdSignal: at most one of the two is non-null at any moment.
//
// Two signals rather than one { kind, id } union because selectedIdSignal is
// referenced by 13 modules; a union rewrites all of them plus routing for no
// user-visible gain. The invariant lives in the two setters below — always go
// through them, never assign the raw signals from a component.
export const selectedGroupSignal = signal(null)

export function selectSession(id) {
  selectedGroupSignal.value = null
  selectedIdSignal.value = id
}

export function selectGroup(path) {
  selectedIdSignal.value = null
  selectedGroupSignal.value = path
}

// openTab is what a tab button or a palette tab command does. A selected
// group's stats panel covers every tab pane (AppShell.js Panes), so a tab
// click while a group is selected used to highlight the tab and show nothing.
// Opening a tab leaves the group; a selected session stays selected.
export function openTab(id) {
  selectedGroupSignal.value = null
  activeTabSignal.value = id
}

// SSE connection state: 'connecting' | 'connected' | 'disconnected'
export const connectionSignal = signal('connecting')

// Theme preference: 'light' | 'dark' | 'system'
export const themeSignal = signal(
  localStorage.getItem('theme') || 'system'
)

// Settings from GET /api/settings
export const settingsSignal = signal(null)

// Auth token for API calls (set by app.js after reading from URL)
// Defined in auth.js (leaf module) so api.js can read it without importing
// state.js; re-exported here so existing imports keep working.
export { authTokenSignal } from './auth.js'

// Per-session costs from GET /api/costs/batch (map of sessionId -> costUSD)
export const sessionCostsSignal = signal({})

// Sidebar open state (for tablet/phone responsive toggle)
// LAYT-05: explicit localStorage value wins; otherwise default based on viewport
// (open on tablet/desktop >= 768px, closed on phone < 768px). Prevents the
// mobile sidebar overlay from covering the terminal on cold load.
function initialSidebarOpen() {
  try {
    const stored = localStorage.getItem('agentdeck.sidebarOpen')
    if (stored === 'true') return true
    if (stored === 'false') return false
  } catch (_) {
    // localStorage may throw in incognito/privacy modes; fall through to viewport default.
  }
  return typeof window !== 'undefined' && window.innerWidth >= 768
}
export const sidebarOpenSignal = signal(initialSidebarOpen())

// Sidebar width in pixels, persisted to localStorage. LAYT-01 (BUG #4 + #10).
// Clamped to [200, 480]; default 280. Mobile overlay ignores this (keeps w-72 = 288px).
const SIDEBAR_WIDTH_MIN = 200
const SIDEBAR_WIDTH_MAX = 480
const SIDEBAR_WIDTH_DEFAULT = 280
function clampSidebarWidth(n) {
  if (!Number.isFinite(n)) return SIDEBAR_WIDTH_DEFAULT
  if (n < SIDEBAR_WIDTH_MIN) return SIDEBAR_WIDTH_MIN
  if (n > SIDEBAR_WIDTH_MAX) return SIDEBAR_WIDTH_MAX
  return Math.round(n)
}
function initialSidebarWidth() {
  try {
    const stored = localStorage.getItem('sidebar-width')
    if (stored != null) {
      const n = parseInt(stored, 10)
      return clampSidebarWidth(n)
    }
  } catch (_) {
    // localStorage may throw in incognito/privacy modes; fall through.
  }
  return SIDEBAR_WIDTH_DEFAULT
}
export const sidebarWidthSignal = signal(initialSidebarWidth())
export { SIDEBAR_WIDTH_MIN, SIDEBAR_WIDTH_MAX, SIDEBAR_WIDTH_DEFAULT, clampSidebarWidth }

// Focused session ID for keyboard navigation (NOT array index, stable across SSE updates)
// Lives in state.js (not SessionList.js) so useKeyboardNav.js can import it without a circular dependency.
export const focusedIdSignal = signal(null)

// Dialog open/close signals (Phase 4: mutations)
// Create-session dialog. null = closed; otherwise the group context the
// dialog seeds itself from:
//   { groupPath, groupName, defaultPath, tool, modelId }
// Open it through dataModel.openCreateSessionForGroup(), never by assigning
// here — that helper is what fills the context.
export const createSessionDialogSignal = signal(null)

// confirmDialogSignal: null or
//   { message: string, onConfirm: function,
//     tone?: 'danger'|'warn', confirmLabel?: string, title?: string }
// tone/confirmLabel/title are optional and default to the delete presentation
// ('danger', "Delete", "Are you sure?"). Set them per action so the button
// names what it does — the modal is shared by archive/close/worktree-finish,
// and without them every action rendered as a red "Delete". Severity follows
// the TUI (internal/ui/confirm_dialog.go): 'warn' for reversible actions
// (archive, close), 'danger' for destructive ones (delete, worktree finish).
export const confirmDialogSignal = signal(null)

// groupNameDialogSignal: null or { mode: 'create'|'rename', groupPath: string, currentName: string, onSubmit: function }
export const groupNameDialogSignal = signal(null)

// editSessionDialogSignal: null or { sessionId: string }
// Mirrors the TUI EditSessionDialog (internal/ui/edit_session_dialog.go) —
// opens a modal that PATCHes /api/sessions/{id}. Closes "Edit session
// settings" MISSING row in tests/web/PARITY_MATRIX.md.
export const editSessionDialogSignal = signal(null)

// WebSocket connection state for terminal: 'disconnected' | 'connecting' | 'connected' | 'error'
export const wsStateSignal = signal('disconnected')

// Read-only mode from WebSocket status:connected payload
export const readOnlySignal = signal(false)

// Push notification state (migrated from app.js state object)
export const pushConfigSignal = signal(null)        // null or { enabled, vapidPublicKey }
export const pushSubscribedSignal = signal(false)
export const pushBusySignal = signal(false)
export const pushEndpointSignal = signal('')
export const pushPermissionSignal = signal('default') // Notification.permission

// Info drawer open/close state (Phase 10: replaces showSettings local state in Topbar)
export const infoDrawerOpenSignal = signal(false)

// Sidebar search query (Issue A: search/filter)
export const searchQuerySignal = signal('')
export const searchVisibleSignal = signal(false)

// Global error toasts (Issue F) and toast history (WEB-P0-4 + POL-7) live
// in toasts.js (leaf module) so api.js can raise toasts without importing
// state.js; re-exported here so existing imports keep working.
export { toastsSignal, toastHistorySignal } from './toasts.js'

// Keyboard shortcuts overlay open/close (BUG #14 / UX-03)
export const shortcutsOverlaySignal = signal(false)

// Toast history drawer open/close (WEB-P0-4 + POL-7)
export const toastHistoryOpenSignal = signal(false)

// Mutations gate (WEB-P0-4 prevention layer): when /api/settings returns
// webMutations=false, the UI hides write buttons so users cannot generate
// 403 error spam. Defaults to true (optimistic) until AppShell mount fetches
// /api/settings and assigns the real value.
export const mutationsEnabledSignal = signal(true)

// show_only_installed_tools filter (issue #1259), hydrated from /api/settings
// alongside webMutations. toolFilterSignal: the flag is on. visibleToolsSignal:
// the set of tool names that resolved on PATH; the new-session dialog intersects
// its static tool list against this when the filter is on. toolFilterFallback:
// nothing but shell resolved, so the dialog shows all tools plus a hint. Defaults
// keep the dialog showing every tool until the real values arrive.
export const toolFilterSignal = signal(false)
export const visibleToolsSignal = signal([])
export const toolFilterFallbackSignal = signal(false)
export const hiddenToolsSignal = signal([])
export const pickerToolsSignal = signal([])
// Per-tool model and effort lists from /api/settings `modelCatalog` (#2388).
// Empty until hydrated; the dialog then uses its built-in tables.
export const modelCatalogSignal = signal({})

// Web terminal link-open policy (issue #1682), hydrated from /api/settings.
// trustedDomainsSignal holds the `[web].trusted_domains` hosts whose links
// open without the confirm; confirmLinkOpenSignal is `[web].confirm_link_open`
// and gates the prompt for every other host. Defaults are the safe ones (no
// trusted hosts, confirm on) so the prompt only relaxes once the real config
// arrives.
export const trustedDomainsSignal = signal([])
export const confirmLinkOpenSignal = signal(true)
// `[web].osc52_clipboard` (WUI-1): "off", "gesture" or "on" for OSC 52
// clipboard writes from a pane. Starts at the default, gesture, and stays
// there until GET /api/settings answers: a deck set to "off" therefore gates
// writes like "gesture" while the page loads, and for the whole page life if
// that one fetch fails (it never falls back to "on").
export const osc52ClipboardSignal = signal('gesture')
// `[web].file_link_roots` (issue #2676): file:// links under these open through
// GET /api/files. Empty (the default) keeps the copy-path fallback.
export const fileLinkRootsSignal = signal([])
// The deck machine's hostname, so file://<that host>/path counts as local.
export const fileLinkHostSignal = signal('')

// POL-1 (Phase 9, plan 01): sidebar load state for skeleton render gate.
// Initialized false; flipped to true on the first /api/menu response OR the
// first SSE `menu` snapshot in main.js. Never flips back — once the sidebar
// has seen real data, it is past the skeleton phase forever. Per 06-05 STATE.md
// handoff: new signals are APPENDED AT THE TAIL to preserve clean merges.
export const sessionsLoadedSignal = signal(false)

// Set when the server answers 401 to the boot menu load: the server was
// started with --token/--token-file and this page has no token ('missing') or
// a wrong one ('rejected'). App.js then shows a sign-in screen instead of a
// shell that looks like an empty deck. null = no auth problem seen.
export const authRequiredSignal = signal(null)

// PR-B: profiles list from GET /api/profiles, hydrated once on AppShell mount.
// Shape: { current: string, profiles: string[] }. The Topbar reads this to
// build the profile dropdown (replacing hardcoded options).
export const profilesSignal = signal(null)

// PR-B: system sysinfo block from GET /api/system/stats, polled every 5s.
// Shape: { cpu, memory, disk, load, gpu?, network }. Each block is only
// present when the underlying collector is Available=true. The Footer reads
// this for live CPU / memory / network indicators. Defaults to null until
// the first poll lands; consumers handle the null case.
export const systemStatsSignal = signal(null)

// Command Center snapshot from the /events/command-center SSE feed (the
// embedded live fleet god-view — see COMMAND-CENTER-DESIGN.md). Shape:
// { profile, generatedAt, conductors[], totals, decisionsWaiting[],
//   recentlyCompleted[], askTargets[] }. Defaults to null until the first
// SSE snapshot lands; the pane handles the null case with a skeleton.
export const commandCenterSignal = signal(null)

// Monotonic request token. Six call sites now reach this, one of them driven
// by the menu SSE stream, so overlapping requests are routine -- and without a
// guard an older response completing last would overwrite a newer archived
// snapshot, showing a stale set until something else refetched.
let archivedRequestSeq = 0

export async function loadArchivedSessions() {
  const seq = ++archivedRequestSeq
  try {
    const data = await apiFetch('GET', '/api/sessions/archived')
    if (seq !== archivedRequestSeq) return   // a newer request superseded this one
    archivedSessionsSignal.value = data.sessions || []
  } catch (_) {
    if (seq !== archivedRequestSeq) return
    archivedSessionsSignal.value = []
  }
}

// applySettings copies GET /api/settings into the signals above. AppShell and
// the phone shell both call it, so a phone gets the same mutation gate, tool
// lists and terminal link policy (issue #1682) as the desktop.
export function applySettings(data) {
  if (typeof data.webMutations === 'boolean') {
    mutationsEnabledSignal.value = data.webMutations
  }
  if (typeof data.toolFilter === 'boolean') {
    toolFilterSignal.value = data.toolFilter
  }
  if (Array.isArray(data.visibleTools)) {
    visibleToolsSignal.value = data.visibleTools
  }
  if (typeof data.toolFilterFallback === 'boolean') {
    toolFilterFallbackSignal.value = data.toolFilterFallback
  }
  if (Array.isArray(data.hiddenTools)) {
    hiddenToolsSignal.value = data.hiddenTools
  }
  if (Array.isArray(data.pickerTools) && data.pickerTools.length > 0) {
    pickerToolsSignal.value = data.pickerTools
  }
  if (data.modelCatalog && typeof data.modelCatalog === 'object' && !Array.isArray(data.modelCatalog)) {
    modelCatalogSignal.value = data.modelCatalog
  }
  // Terminal link-open policy (issue #1682).
  if (Array.isArray(data.trustedDomains)) {
    trustedDomainsSignal.value = data.trustedDomains
  }
  if (typeof data.confirmLinkOpen === 'boolean') {
    confirmLinkOpenSignal.value = data.confirmLinkOpen
  }
  if (typeof data.osc52Clipboard === 'string') {
    osc52ClipboardSignal.value = normalizeOsc52Mode(data.osc52Clipboard)
  }
  if (Array.isArray(data.fileLinkRoots)) {
    fileLinkRootsSignal.value = data.fileLinkRoots
  }
  if (typeof data.fileLinkHost === 'string') {
    fileLinkHostSignal.value = data.fileLinkHost
  }
}
