// AppShell.js -- Five-zone layout shell for the redesigned WebUI.
//
// .app grid: [topbar / sidebar . main . rightrail / footer]. Panes switch
// inside .main via activeTabSignal. Overlays (CommandPalette, TweaksPanel,
// CreateSession/Confirm/GroupName dialogs, toasts) mount as siblings.
//
// Preserves existing dialog + toast components (still Tailwind-classed) so
// no functional regression. Restyling those is a follow-up.
import { lifecycleActions } from './sessionLive.js'
import { html } from 'htm/preact'
import { useEffect } from 'preact/hooks'
import { Topbar } from './Topbar.js'
import { Sidebar } from './Sidebar.js'
import { Footer } from './Footer.js'
import { RightRail } from './RightRail.js'
import { MobileTabs } from './MobileTabs.js'
import { CommandPalette } from './CommandPalette.js'
import { TweaksPanel } from './TweaksPanel.js'
import { PANES, resolvePane } from './paneRegistry.js'
import { Icon, ICONS } from './icons.js'
import {
  menuModelSignal, sidebarNavRowsSignal, sidebarRemoteSectionsSignal, isGroupOpen, toggleGroupOpen,
  openCreateSessionForGroup, openCreateSessionForRemote, openRenameGroupDialog, currentGroupPath,
} from './dataModel.js'
import { parseRemoteSessionKey, remoteSessionKey } from './phoneList.js'
import {
  selectedIdSignal, selectedGroupSignal, selectSession, selectGroup, createSessionDialogSignal, confirmDialogSignal,
  groupNameDialogSignal, mutationsEnabledSignal, infoDrawerOpenSignal, editSessionDialogSignal, toastHistoryOpenSignal,
  profilesSignal, systemStatsSignal, sessionsLoadedSignal, settingsSignal, remoteFleetSignal,
  remoteControlEnabledSignal, applySettings, remoteFleetVersion, applyRemoteFleetSnapshot, noteRemoteSessionDeleted,
} from './state.js'
import {
  activeTabSignal, paletteOpenSignal, tweaksOpenSignal,
  railSignal, profileSignal, groupExpandedSignal, remotePendingSignal,
} from './uiState.js'
import { ConfirmDialog } from './ConfirmDialog.js'
import { GroupNameDialog } from './GroupNameDialog.js'
import { ToastContainer, addToast } from './Toast.js'
import { ToastHistoryDrawer } from './ToastHistoryDrawer.js'
import { SettingsPanel } from './SettingsPanel.js'
import { WhatsNewPanel, checkWhatsNewOnLoad } from './version.js'
import { KeyboardShortcuts } from './KeyboardShortcuts.js'
import { apiFetch, authHeaders } from './api.js'
import { shortcutsOverlaySignal } from './state.js'
import { installViewportInsets } from './viewportInsets.js'
import { useLazyComponent } from './lazyModule.js'
import { noteSessionStarted } from './terminalReconnect.js'

function WorkHead() {
  const { sessions, groups } = menuModelSignal.value
  const selected = selectedIdSignal.value
  const selectedGroup = selectedGroupSignal.value
  const profile = profileSignal.value || ''
  const canMutate = mutationsEnabledSignal.value

  // A selected group owns the head: never fall through to sessions[0], which
  // would render an unrelated session's controls above the group stats.
  if (selectedGroup) {
    const group = groups.find(g => g.path === selectedGroup)
    return html`
      <div class="work-head" data-testid="work-head-group">
        <div class="path">
          <span class="kind">GROUP</span>
          ${profile && html`<span class="seg">${profile} /</span>`}
          <span class="cur">${group ? group.name : selectedGroup}</span>
        </div>
        <span class="spacer"/>
      </div>
    `
  }

  // Only the session the user selected owns the head. With nothing selected
  // (or a /s/{id} link to an id that is not in the list) the head must not
  // borrow sessions[0]: its Start/Stop/Restart would act on a session the
  // user never chose.
  const session = selected ? sessions.find(s => s.id === selected) : null
  const remote = !session && selected ? parseRemoteSessionKey(selected) : null
  if (remote) {
    const canControlRemote = remoteControlEnabledSignal.value
    const showBack = activeTabSignal.value !== 'fleet'
    const remoteHost = (remoteFleetSignal.value?.remotes || []).find(r => r.name === remote.remoteName)
    const remoteSess = remoteHost?.sessions?.find(s => s.id === remote.sessionId)
    const remoteAction = (verb) => {
      if (!canMutate || !canControlRemote) return
      const base = `/api/remotes/${encodeURIComponent(remote.remoteName)}/sessions/${encodeURIComponent(remote.sessionId)}`
      if (verb === 'delete') {
        const deletedKey = selected
        confirmDialogSignal.value = {
          tone: 'danger',
          confirmLabel: 'Delete',
          title: 'Delete remote session?',
          message: `Delete "${remoteSess?.title || remote.sessionId}" on ${remote.remoteName}? This stops the remote tmux session and removes its metadata.`,
          onConfirm: () => apiFetch('DELETE', base)
            .then(() => {
              noteRemoteSessionDeleted(remote.remoteName, remote.sessionId)
              if (selectedIdSignal.peek() === deletedKey) {
                selectSession(null)
                if (window.location.pathname.startsWith('/s/')) history.replaceState(null, '', '/')
              }
            })
            .catch(() => {}),
        }
        return
      }
      const targetKey = selected
      return apiFetch('POST', `${base}/${verb}`)
        .then(() => {
          if (verb === 'start' || verb === 'restart') noteSessionStarted(targetKey)
        })
        .catch(() => {})
    }
    return html`
      <div class="work-head" data-testid="work-head-remote">
        ${showBack && html`
          <button type="button" class="mob-back" data-testid="mobile-back-to-list"
                  aria-label="Back to session list" title="Back to session list"
                  onClick=${() => { activeTabSignal.value = 'fleet' }}>
            <${Icon} d=${ICONS.chevL} size=${14}/><span>Sessions</span>
          </button>
        `}
        <div class="path">
          <span class="kind">REMOTE</span>
          <span class="seg">${remote.remoteName} /</span>
          ${remoteSess?.group && html`<span class="seg">${remoteSess.group} /</span>`}
          <span class="cur">${remoteSess?.title || remote.sessionId}</span>
        </div>
        ${remoteSess?.status && html`<span class=${`status-chip ${remoteSess.status}`}><span class="d"/>${remoteSess.status}</span>`}
        <span class="spacer"/>
        ${canMutate && canControlRemote && html`
          <div class="actions">
            ${(remoteSess?.status === 'running' || remoteSess?.status === 'waiting')
              ? html`<button class="btn ghost" onClick=${() => remoteAction('stop')}><${Icon} d=${ICONS.stop} size=${12}/>Stop</button>`
              : html`<button class="btn ghost" onClick=${() => remoteAction('start')}><${Icon} d=${ICONS.play} size=${12}/>Start</button>`}
            <button class="btn ghost" onClick=${() => remoteAction('restart')}><${Icon} d=${ICONS.restart} size=${12}/>Restart</button>
            <button class="btn ghost" onClick=${() => remoteAction('delete')}><${Icon} d=${ICONS.trash} size=${12}/>Delete</button>
            <button class="btn primary" onClick=${() => openCreateSessionForRemote(remote.remoteName)}>
              <${Icon} d=${ICONS.plus} size=${12}/>New <span class="kbd">n</span>
            </button>
          </div>
        `}
      </div>
    `
  }
  if (!session) {
    return html`
      <div class="work-head" data-testid="work-head-empty">
        <div class="path">
          <span class="cur">No session selected</span>
          ${selected && sessionsLoadedSignal.value && html`<span class="seg">· "${selected}" not found</span>`}
        </div>
        <span class="spacer"/>
        ${canMutate && html`
          <div class="actions">
            <button class="btn primary" onClick=${() => openCreateSessionForGroup(currentGroupPath())}>
              <${Icon} d=${ICONS.plus} size=${12}/>New <span class="kbd">n</span>
            </button>
          </div>
        `}
      </div>
    `
  }

  const kindLabel = (session.kind || 'agent').toUpperCase()
  const modelLabel = session.model
    ? `${session.model}${session.modelVersion ? ` ${session.modelVersion}` : ''}`
    : ''

  const action = (verb) => {
    if (!canMutate) return
    if (verb === 'fork') return apiFetch('POST', `/api/sessions/${session.id}/fork`, { title: session.title + '-fork' }).catch(() => {})
    return apiFetch('POST', `/api/sessions/${session.id}/${verb}`)
      .then(() => { if (verb === 'start' || verb === 'restart') noteSessionStarted(session.id) })
      .catch(() => {})
  }

  // #2680: phones hide the sidebar, so while a session is open the work head
  // carries a visible way back to the Fleet session list (CSS shows it only
  // at <=720px). It switches the tab and keeps the selection, so the
  // terminal stays attached and the Session tab returns to it.
  const showBack = !!selected && activeTabSignal.value !== 'fleet'

  return html`
    <div class="work-head">
      ${showBack && html`
        <button type="button" class="mob-back" data-testid="mobile-back-to-list"
                aria-label="Back to session list" title="Back to session list"
                onClick=${() => { activeTabSignal.value = 'fleet' }}>
          <${Icon} d=${ICONS.chevL} size=${14}/><span>Sessions</span>
        </button>
      `}
      <div class="path">
        <span class=${`kind ${session.kind || ''}`}>${kindLabel}</span>
        ${profile && html`<span class="seg">${profile} /</span>`}
        <span class="seg">${session.group || 'default'} /</span>
        <span class="cur">${session.title}</span>
      </div>
      <span class=${`status-chip ${session.status}`}><span class="d"/>${session.status}</span>
      ${modelLabel && html`<span class="status-chip model" title=${session.modelId || modelLabel}>${modelLabel}</span>`}
      <span class="spacer"/>
      ${canMutate && html`
        <div class="actions">
          ${lifecycleActions(session).stop && html`<button class="btn ghost" onClick=${() => action('stop')}><${Icon} d=${ICONS.stop} size=${12}/>Stop</button>`}
          ${lifecycleActions(session).start && html`<button class="btn ghost" onClick=${() => action('start')}><${Icon} d=${ICONS.play} size=${12}/>Start</button>`}
          <button class="btn ghost" onClick=${() => action('restart')}><${Icon} d=${ICONS.restart} size=${12}/>Restart</button>
          ${session.canFork && html`<button class="btn" onClick=${() => action('fork')}><${Icon} d=${ICONS.fork} size=${12}/>Fork</button>`}
          <button class="btn primary" onClick=${() => openCreateSessionForGroup(session.group || '')}>
            <${Icon} d=${ICONS.plus} size=${12}/>New <span class="kbd">n</span>
          </button>
        </div>
      `}
    </div>
  `
}

// Pane switcher — TerminalPane is ALWAYS rendered and only hidden via CSS
// when another tab is active. This preserves the xterm.js + WebSocket lifecycle
// across tab switches; unmounting would trigger a reconnect storm and lose
// scrollback. Other panes are cheap enough to mount/unmount on demand.
//
// Which tab panes exist, and what each renders, lives in paneRegistry.js.
// The group stats panel is not a tab pane -- it takes over the work area
// whenever a group is selected, regardless of which tab is active -- so it
// stays wired here rather than in the registry.

// The group stats panel and its data module are only reachable once a viewer
// selects a group, so they are fetched on demand rather than shipped in the
// initial payload -- the page is under a hard total-byte-weight budget
// (.lighthouserc.json) that this feature crossed (PR #2047 review, item 5).
// Same approach the Costs route already uses for chart.umd (issue #1022).
// The loader itself (useLazyComponent) lives in lazyModule.js.
function useLazyGroupStatsPanel(needed) {
  return useLazyComponent(needed, () => import('./GroupStatsPanel.js'), 'groupPanel', m => m.GroupStatsPanel)
}

// Keys that still work while an overlay is open. `?` toggles the shortcuts
// overlay, so it must be able to close the thing it opens; `q` exists to
// dismiss modals; `]` toggles the rail. Escape is handled earlier, before the
// in-field guard. Everything else is blocked -- see the gate in onKey.
const OVERLAY_PASSTHROUGH_KEYS = new Set(['?', 'q', ']'])

// Focused elements that act on Enter themselves; the Enter shortcuts leave them alone.
const NATIVE_ENTER_TARGETS = 'button, a[href], summary'

function Panes({ tab }) {
  // A selected GROUP takes over the work area regardless of which tab is
  // active. The group panel is not a tab, and housing it inside the terminal
  // pane meant a /g/{path} link had to mutate activeTabSignal just to be
  // visible -- which then stomped session-scoped pane choices like Skills
  // (PR #2047 review, item 1). Nulling the tab here hides every tab pane,
  // including the terminal, without unmounting TerminalPane: xterm and its
  // WebSocket stay alive behind the panel, so returning to a session does not
  // reconnect or lose scrollback.
  const groupPath = selectedGroupSignal.value
  const t = groupPath ? null : tab
  const GroupPanel = useLazyGroupStatsPanel(!!groupPath)
  const terminal = resolvePane('terminal')
  return html`
    <div style=${{ display: t === 'terminal' ? 'flex' : 'none', flex: 1, minHeight: 0, flexDirection: 'column' }}>
      <${terminal.component} ...${terminal.props}/>
    </div>
    ${groupPath && GroupPanel && html`<${GroupPanel} path=${groupPath}/>`}
    ${Object.keys(PANES).map(id => {
      if (id === 'terminal' || id !== t) return null
      const pane = resolvePane(id)
      return html`<${pane.component} key=${id} ...${pane.props}/>`
    })}
  `
}

export function AppShell() {
  const activeTab = activeTabSignal.value
  const showCreateSession = createSessionDialogSignal.value
  // Dialog code is never needed at first paint -- fetched when first opened.
  const CreateSessionDialogLazy = useLazyComponent(
    !!showCreateSession, () => import('./CreateSessionDialog.js'), 'createDialog', m => m.CreateSessionDialog)
  // Same case: EditSessionDialog is dialog-only and was eagerly imported.
  // Deferring it keeps this PR's net first-paint weight comfortably under the
  // budget rather than sitting on the line (PR #2047 review, item 5).
  const EditSessionDialogLazy = useLazyComponent(
    !!editSessionDialogSignal.value, () => import('./EditSessionDialog.js'), 'editDialog', m => m.EditSessionDialog)
  const confirmData = confirmDialogSignal.value
  const groupNameData = groupNameDialogSignal.value
  const drawerOpen = infoDrawerOpenSignal.value

  // Publish the visible viewport into --app-height / --keyboard-inset, which
  // styles.src.css already consumes on `.app`. Without a producer the grid is
  // sized by `100vh` -- the iOS large viewport -- so the mobile tab bar sits
  // below the fold whenever Safari's toolbars show, and nothing moves when the
  // software keyboard opens over the terminal.
  useEffect(() => {
    const controller = new AbortController()
    installViewportInsets(window, document.documentElement, controller.signal)
    return () => controller.abort()
  }, [])

  // WEB-P0-4 prevention layer: hydrate the settings signals (applySettings in
  // state.js) from /api/settings.
  useEffect(() => {
    fetch('/api/settings', { headers: authHeaders() })
      .then(r => r.ok ? r.json() : null)
      .then(data => {
        if (!data) return
        // Footer version + Settings read this; the what's-new check runs
        // once per load (version.js).
        settingsSignal.value = data
        checkWhatsNewOnLoad(data)
        applySettings(data)
      })
      .catch(() => {})
  }, [])

  // Hydrate profilesSignal once. The Topbar reads this for the profile
  // dropdown options and uses the `current` field to seed profileSignal
  // (UI-side selection) on first load.
  useEffect(() => {
    fetch('/api/profiles', { headers: authHeaders() })
      .then(r => r.ok ? r.json() : null)
      .then(data => {
        if (data && Array.isArray(data.profiles)) {
          profilesSignal.value = data
          if (data.current) profileSignal.value = data.current
        }
      })
      .catch(() => {})
  }, [])

  // Poll /api/system/stats every 5s for the Footer indicators. Stops on
  // unmount; the Footer treats absent fields as "unavailable" so the user
  // sees nothing rather than zeros when a collector is offline.
  useEffect(() => {
    let cancelled = false
    const fetchStats = () => {
      fetch('/api/system/stats', { headers: authHeaders() })
        .then(r => r.ok ? r.json() : null)
        .then(data => { if (!cancelled && data) systemStatsSignal.value = data })
        .catch(() => {})
    }
    fetchStats()
    const id = setInterval(fetchStats, 5000)
    return () => { cancelled = true; clearInterval(id) }
  }, [])

  // Poll /api/remotes every 10s when [web] remote_control is enabled so the
  // Sidebar, WorkHead, EmptyStateDashboard, and CreateSessionDialog stay in
  // sync with configured remote hosts. Off by default, matching main.
  const remoteControlEnabled = remoteControlEnabledSignal.value
  useEffect(() => {
    if (!remoteControlEnabled) return
    let cancelled = false
    const fetchRemotes = () => {
      if (document.hidden) return
      const reqVer = remoteFleetVersion()
      fetch('/api/remotes', { headers: authHeaders(), cache: 'no-store' })
        .then(r => r.ok ? r.json() : null)
        .then(data => { if (!cancelled && data) applyRemoteFleetSnapshot(data, reqVer) })
        .catch(() => {})
    }
    fetchRemotes()
    const id = setInterval(fetchRemotes, 10000)
    return () => { cancelled = true; clearInterval(id) }
  }, [remoteControlEnabled])

  // Global keyboard shortcuts — TUI parity, issue #780.
  // Top-10 bindings combined with the existing Web-only ones (Ctrl+K, ]).
  // Guard: any key that isn't a modal-bound modifier combo must NOT fire
  // while the user is typing in an input/textarea/select/contenteditable.
  useEffect(() => {
    // Scroll the newly selected row into view. Rows carry data-row-key
    // matching sidebarNavRowsSignal keys (Sidebar.js).
    const revealRow = (key) => {
      const el = document.querySelector(`[data-row-key="${CSS.escape(key)}"]`)
      if (el && typeof el.scrollIntoView === 'function') {
        el.scrollIntoView({ block: 'nearest' })
      }
    }

    // Move the selection by `delta` through the sidebar's RENDERED rows —
    // group headers and remote sessions included, collapse state and filters
    // honored. Walking the raw session array (the previous behavior) could
    // land on a row hidden inside a collapsed group or filtered off screen.
    const moveFocus = (delta) => {
      const rows = sidebarNavRowsSignal.value
      if (rows.length === 0) return
      // j/k moved on, so a button an earlier click left focused no longer owns Enter.
      const focused = document.activeElement
      if (focused && focused.closest?.(NATIVE_ENTER_TARGETS)) focused.blur()

      const groupPath = selectedGroupSignal.value
      const sessionId = selectedIdSignal.value
      let idx = -1
      if (groupPath) idx = rows.findIndex(r => r.type === 'group' && r.path === groupPath)
      else if (sessionId) idx = rows.findIndex(r => r.type === 'session' && r.id === sessionId)
      if (idx === -1) idx = delta > 0 ? -1 : rows.length

      const next = rows[Math.max(0, Math.min(rows.length - 1, idx + delta))]
      if (!next) return
      // Clamped at the list end: re-selecting would mark an open remote row pending.
      if (next.type === 'group' ? next.path === groupPath : next.id === sessionId) {
        revealRow(next.key)
        return
      }
      // Only move the selection; do NOT switch to the terminal tab. Activating
      // the terminal hands focus to xterm.js, which swallows later keypresses
      // (issue #780 review). Enter is what opens.
      if (next.type === 'group') selectGroup(next.path)
      else selectSession(next.id)
      // A remote row's terminal waits for Enter (selectSession just cleared this).
      if (next.type === 'session' && parseRemoteSessionKey(next.id)) remotePendingSignal.value = next.id
      revealRow(next.key)
    }

    // Collapse/expand the focused group. Mirrors the TUI's h/left and
    // l/right/tab (internal/ui/home.go:999, :8786). No-op unless a group is
    // actually selected. Routes through the shared toggleGroupOpen (review
    // finding #7) — a toggle is equivalent to a forced set here because the
    // current state is checked first, so this keeps its own "did a group
    // exist to act on" return value that ArrowLeft/ArrowRight rely on for
    // preventDefault.
    const setGroupOpen = (open) => {
      const p = selectedGroupSignal.value
      if (!p) return false
      if (isGroupOpen(groupExpandedSignal.value, p) !== open) toggleGroupOpen(p)
      return true
    }

    const focusedSession = () => {
      const sessions = (menuModelSignal.value?.sessions) || []
      const id = selectedIdSignal.value
      if (!id) return null
      return sessions.find(s => s.id === id) || null
    }
    // The selection is a listed remote row (online, non-stale host); like local rows, one in a collapsed section still opens.
    const remoteRowSelected = () => {
      const id = selectedIdSignal.value
      return !!id && sidebarRemoteSectionsSignal.value.some(sec => sec.rows.some(r => r.id === id))
    }
    const closeAllModals = () => {
      paletteOpenSignal.value = false
      tweaksOpenSignal.value = false
      shortcutsOverlaySignal.value = false
      createSessionDialogSignal.value = null
      editSessionDialogSignal.value = null
      confirmDialogSignal.value = null
      groupNameDialogSignal.value = null
      infoDrawerOpenSignal.value = false
      toastHistoryOpenSignal.value = false
    }
    // Every overlay/modal signal closeAllModals resets, kept as one list so
    // this predicate and closeAllModals cannot drift apart (review finding
    // #1). Anything here must block keyboard shortcuts — like the group
    // Tab-toggle below — that would otherwise fire invisibly behind an open
    // dialog.
    const anyOverlayOpen = () => !!(
      paletteOpenSignal.value ||
      tweaksOpenSignal.value ||
      shortcutsOverlaySignal.value ||
      createSessionDialogSignal.value ||
      editSessionDialogSignal.value ||
      confirmDialogSignal.value ||
      groupNameDialogSignal.value ||
      infoDrawerOpenSignal.value ||
      toastHistoryOpenSignal.value
    )
    const onKey = (e) => {
      const t = e.target
      const inField = t && (t.tagName === 'INPUT' || t.tagName === 'TEXTAREA' || t.tagName === 'SELECT' || t.isContentEditable)
      // Cmd+K / Ctrl+K opens palette anywhere (also works inside inputs).
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        paletteOpenSignal.value = true
        return
      }
      // Esc unfocuses inputs and closes overlays — fires even while typing.
      if (e.key === 'Escape') {
        if (inField && typeof t.blur === 'function') t.blur()
        closeAllModals()
        return
      }
      if (inField) return

      // An open overlay owns the keyboard. Without this, `j`/`k` moved the
      // sidebar selection, `Enter` opened a session, and `n` stacked a second
      // dialog -- all behind an open ConfirmDialog, whose focused element is a
      // <button>, so the inField guard above never applied.
      //
      // Deliberately an allow-list rather than a blanket `return`: blocking
      // everything would make `?` unable to close the overlay it opens and
      // turn `q` into a no-op exactly when it is needed.
      if (anyOverlayOpen() && !OVERLAY_PASSTHROUGH_KEYS.has(e.key)) return

      // A focused button, link or <summary> handles Enter itself (the
      // Terminal/Chat view toggle, tab buttons). Every Enter shortcut below
      // would otherwise cancel that activation with preventDefault.
      if (e.key === 'Enter' && t?.closest?.(NATIVE_ENTER_TARGETS)) return

      // Shift+Enter: open focused session in new browser tab (web equivalent
      // of the TUI's iTerm "new tab" affordance, issue #1077). Check this
      // BEFORE bare Enter so the shift modifier is honored.
      if (e.key === 'Enter' && e.shiftKey) {
        const s = focusedSession()
        if (s) {
          e.preventDefault()
          const url = `${window.location.pathname}#session=${encodeURIComponent(s.id)}`
          window.open(url, '_blank', 'noopener')
        }
        return
      }
      if (e.key === '?') {
        e.preventDefault()
        shortcutsOverlaySignal.value = !shortcutsOverlaySignal.value
      } else if (e.key === '/') {
        e.preventDefault()
        document.querySelector('.side-filter input')?.focus()
      } else if (e.key === 'j' || e.key === 'ArrowDown') {
        e.preventDefault(); moveFocus(+1)
      } else if (e.key === 'k' || e.key === 'ArrowUp') {
        e.preventDefault(); moveFocus(-1)
      } else if (e.key === 'ArrowLeft' || e.key === 'h') {
        if (setGroupOpen(false)) e.preventDefault()
      } else if (e.key === 'ArrowRight' || e.key === 'l') {
        if (setGroupOpen(true)) e.preventDefault()
      } else if (e.key === 'Enter')  {
        if (selectedGroupSignal.value) {
          e.preventDefault()
          toggleGroupOpen(selectedGroupSignal.value)
          return
        }
        const s = focusedSession()
        if (s) {
          e.preventDefault()
          selectSession(s.id)
          activeTabSignal.value = 'terminal'
        } else if (remoteRowSelected()) {
          e.preventDefault()
          remotePendingSignal.value = null
          activeTabSignal.value = 'terminal'
        }
      } else if (e.key === 'n' && mutationsEnabledSignal.value) {
        e.preventDefault()
        const remote = remoteControlEnabledSignal.value ? parseRemoteSessionKey(selectedIdSignal.value) : null
        if (remote) openCreateSessionForRemote(remote.remoteName)
        else openCreateSessionForGroup(currentGroupPath())
      } else if (e.key === 'r') {
        // On a selected group, `r` renames it, like the TUI (issue #2555).
        // preventDefault keeps the keystroke out of the dialog's autofocused
        // name field.
        const g = selectedGroupSignal.value
        if (g) {
          e.preventDefault()
          if (!mutationsEnabledSignal.value) addToast('mutations disabled')
          else openRenameGroupDialog(g)
          return
        }
        // On a selected session, `r` opens the Edit dialog, whose title field
        // renames it (PATCH /api/sessions/{id}), like the TUI's `r`.
        const s = focusedSession()
        if (!s) return
        e.preventDefault()
        if (!mutationsEnabledSignal.value) addToast('mutations disabled')
        else editSessionDialogSignal.value = { sessionId: s.id }
      } else if (e.key === 'D') {
        // Shift+D — non-destructive close of focused session. Mirrors
        // TUI's `D` (closeSession): kills the tmux process but keeps the
        // session record so a later start/restart can resurrect it.
        if (!mutationsEnabledSignal.value) return
        const s = focusedSession()
        if (!s) return
        confirmDialogSignal.value = {
          // Non-destructive: the record survives, so start/restart brings it
          // back. Yellow, matching TUI ConfirmCloseSession.
          tone: 'warn',
          confirmLabel: 'Close',
          title: 'Close session?',
          message: `Close session "${s.title}"? The tmux process will be killed; metadata is preserved.`,
          onConfirm: () => apiFetch('POST', `/api/sessions/${s.id}/close`).catch(() => {}),
        }
      } else if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'z') {
        // Ctrl/Cmd+Z — Chrome-style undo of the most recent delete.
        // Mirrors TUI's ctrl+z (Home.undoStack). The server enforces the
        // configurable undo window (default 30s) and returns 404 once
        // the entry expires; surface the result as a toast either way.
        if (!mutationsEnabledSignal.value) return
        e.preventDefault()
        apiFetch('POST', '/api/sessions/undelete')
          .then(resp => {
            if (resp && resp.sessionId) addToast(`Restored session ${resp.sessionId}`, 'success')
            else addToast('Restored last deleted session', 'success')
          })
          .catch(() => addToast('Nothing to undo', 'info'))
      } else if (e.key === 'q') {
        // Mirrors TUI's `q`: dismiss the current modal/overlay. Only fires
        // when no input is focused (guarded above), so it never blocks
        // typing the letter `q` in the search box.
        closeAllModals()
      } else if (e.key === ']') {
        railSignal.value = railSignal.value === 'visible' ? 'hidden' : 'visible'
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  // Esc closes info drawer (preserved from old AppShell).
  useEffect(() => {
    if (!drawerOpen) return
    const onKey = (e) => { if (e.key === 'Escape') (infoDrawerOpenSignal.value = false) }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [drawerOpen])

  return html`
    <div id="app-root-grid" class="app">
      <${Topbar}/>
      <${Sidebar}/>
      <div class="main">
        <${WorkHead}/>
        <div class="work-body">
          <${Panes} tab=${activeTab}/>
        </div>
      </div>
      <${RightRail}/>
      <${Footer}/>
      <${MobileTabs}/>

      ${showCreateSession && CreateSessionDialogLazy && html`<${CreateSessionDialogLazy}
        onCreated=${(sessionId, _group, remoteName) => {
          if (remoteName) {
            selectSession(remoteSessionKey(remoteName, sessionId))
            activeTabSignal.value = 'terminal'
          }
        }}/>`}
      ${EditSessionDialogLazy && html`<${EditSessionDialogLazy}/>`}
      ${confirmData && html`<${ConfirmDialog} ...${confirmData}/>`}
      ${groupNameData && html`<${GroupNameDialog} ...${groupNameData}/>`}

      ${drawerOpen && html`
        <div class="overlay" onClick=${() => (infoDrawerOpenSignal.value = false)}>
          <div class="dialog" onClick=${e => e.stopPropagation()}>
            <div class="dh">
              <span class="kicker">SETTINGS</span>
              <div class="t">Settings</div>
              <button class="icon-btn" onClick=${() => (infoDrawerOpenSignal.value = false)} aria-label="Close settings">
                <${Icon} d=${ICONS.x}/>
              </button>
            </div>
            <div class="db">
              <${SettingsPanel}/>
            </div>
          </div>
        </div>
      `}

      <${CommandPalette}/>
      <${TweaksPanel}/>
      <${KeyboardShortcuts}/>
      <${WhatsNewPanel}/>
      <${ToastContainer}/>
      <${ToastHistoryDrawer}/>
    </div>
  `
}
