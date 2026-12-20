// Sidebar.js -- REWRITE. Status filters + groups + sessions list.
//
// Drops the old Tailwind Sidebar (still present in SessionList.js / SessionRow.js
// / GroupRow.js but no longer mounted). New design: bundle's `.sidebar` class
// stack with side-head / side-filter / side-list / sess rows.
//
// Action handlers route through apiFetch; mutations gated by mutationsEnabledSignal.
import { html } from 'htm/preact'
import { useState, useMemo } from 'preact/hooks'
import { Icon, ICONS, Dot, kindSigil } from './icons.js'
import { menuModelSignal, sidebarRowsSignal, isGroupOpen, toggleGroupOpen, openCreateSessionForGroup, openCreateSessionForRemote, openRenameGroupDialog, currentGroupPath, statusBucket } from './dataModel.js'
import {
  selectedIdSignal, selectedGroupSignal, selectSession, selectGroup,
  mutationsEnabledSignal, confirmDialogSignal,
  editSessionDialogSignal, remoteFleetSignal,
} from './state.js'
import { remoteSessionKey } from './phoneList.js'
import {
  statusFiltersSignal, showColsSignal, activeTabSignal,
  sidebarFilterSignal, groupExpandedSignal,
} from './uiState.js'
import { apiFetch } from './api.js'
import { addToast } from './Toast.js'
import { formatRelativeTime } from './timeFmt.js'
import { AnnotationLine } from './annotations.js'
import { noteSessionStarted } from './terminalReconnect.js'

// One chip per status bucket, in the same fixed order and with the same
// glyphs the group stats panel and the TUI use (GROUP_STATUS_BUCKETS /
// internal/ui/home.go:19418-19444). `stopped` was missing entirely, so a
// parked session could not be filtered for from the web at all.
const STATUS_CHIPS = [
  { id: 'running', sym: '●' },
  { id: 'waiting', sym: '◐' },
  { id: 'idle',    sym: '○' },
  { id: 'stopped', sym: '■' },
  { id: 'error',   sym: '✕' },
]

const SHOW_COL_OPTIONS = [
  { id: 'tool',     label: 'Tool badge' },
  { id: 'cost',     label: 'Cost' },
  { id: 'branch',   label: 'Git branch' },
  { id: 'attach',   label: 'MCPs / skills' },
  { id: 'sandbox',  label: 'Docker / worktree' },
  { id: 'lastSeen', label: 'Last activity' },
  { id: 'annotations', label: 'Goal / status hints' },
]

function doAction(action, s) {
  if (!mutationsEnabledSignal.value) {
    addToast('mutations disabled')
    return
  }
  const id = s.id
  if (action === 'start')   return apiFetch('POST', `/api/sessions/${id}/start`).then(() => noteSessionStarted(id)).catch(() => {})
  if (action === 'stop')    return apiFetch('POST', `/api/sessions/${id}/stop`).catch(() => {})
  if (action === 'restart') return apiFetch('POST', `/api/sessions/${id}/restart`).then(() => noteSessionStarted(id)).catch(() => {})
  if (action === 'fork')    return apiFetch('POST', `/api/sessions/${id}/fork`, { title: s.title + '-fork' }).catch(() => {})
  if (action === 'archive') {
    confirmDialogSignal.value = {
      // Reversible (unarchive restores it), so yellow rather than red —
      // matches TUI ConfirmArchiveSession.
      tone: 'warn',
      confirmLabel: 'Archive',
      title: 'Archive session?',
      message: `Archive session "${s.title}"? The process will be stopped and hidden from the active list.`,
      onConfirm: () => apiFetch('POST', `/api/sessions/${id}/archive`)
        .then(() => {
          if (selectedIdSignal.value === id) {
            selectSession(null)
            if (window.location.pathname.startsWith('/s/')) {
              history.replaceState(null, '', '/')
            }
          }
        })
        .catch(() => {}),
    }
  }
  if (action === 'delete') {
    confirmDialogSignal.value = {
      tone: 'danger',
      confirmLabel: 'Delete',
      title: 'Delete session?',
      message: `Delete session "${s.title}"? This stops the tmux session and removes metadata.`,
      onConfirm: () => apiFetch('DELETE', `/api/sessions/${id}`).catch(() => {}),
    }
  }
  if (action === 'worktreeFinish') {
    // Issue #1126 — POST /api/sessions/{id}/worktree/finish. Mirrors TUI
    // W/shift+w. Body left empty so the backend auto-detects target
    // branch and uses default flags (merge + delete branch).
    const branch = s.worktreeBranch || s.branch
    confirmDialogSignal.value = {
      // Destructive and not undoable (branch + worktree are deleted), so it
      // keeps the red tone; only the label stops claiming to be a delete.
      tone: 'danger',
      confirmLabel: 'Finish worktree',
      title: 'Finish worktree?',
      message: `Finish worktree for "${s.title}"? Merges branch "${branch}" into default branch, removes worktree, deletes branch, and removes session.`,
      onConfirm: () => apiFetch('POST', `/api/sessions/${id}/worktree/finish`).catch(() => {}),
    }
  }
  if (action === 'edit') {
    editSessionDialogSignal.value = { sessionId: id }
  }
}

function removeRemoteFromSignal(remoteName, sessionId) {
  const cur = remoteFleetSignal.peek()
  if (!cur || !Array.isArray(cur.remotes)) return
  remoteFleetSignal.value = {
    ...cur,
    remotes: cur.remotes.map(r => r.name === remoteName
      ? { ...r, sessions: (r.sessions || []).filter(s => s.id !== sessionId) }
      : r),
  }
}

function doRemoteAction(action, remoteName, s) {
  if (!mutationsEnabledSignal.value) {
    addToast('mutations disabled')
    return
  }
  const base = `/api/remotes/${encodeURIComponent(remoteName)}/sessions/${encodeURIComponent(s.id)}`
  const key = remoteSessionKey(remoteName, s.id)
  if (action === 'start' || action === 'stop' || action === 'restart') {
    return apiFetch('POST', `${base}/${action}`).catch(() => {})
  }
  if (action === 'delete') {
    confirmDialogSignal.value = {
      tone: 'danger',
      confirmLabel: 'Delete',
      title: 'Delete remote session?',
      message: `Delete "${s.title || s.id}" on ${remoteName}? This stops the remote tmux session and removes its metadata.`,
      onConfirm: () => apiFetch('DELETE', base)
        .then(() => {
          removeRemoteFromSignal(remoteName, s.id)
          if (selectedIdSignal.value === key) {
            selectSession(null)
            if (window.location.pathname.startsWith('/s/')) {
              history.replaceState(null, '', '/')
            }
          }
        })
        .catch(() => {}),
    }
  }
}

// One indent step per level of GROUP nesting, consumed by the `--depth` var in
// app.css. Sessions are indented to their own group's level, not one past it:
// the step between a header and its sessions is already baked into .sess's
// larger padding-left, so a deck with no subgroups renders exactly as it did
// before and only real nesting shifts anything right. (The TUI spends a level
// here instead — home.go:22273 indents a session by its Level — but it has no
// per-row padding to lean on.)
const indentVar = (levels) => `--depth:${Math.max(0, levels)}`

function SessionItem({ s, sel, rowKey, onSelect, showCols, depth, groupDepth }) {
  const [exp, setExp] = useState(false)
  // Nested UNDER ANOTHER SESSION, not merely inside a nested group — only that
  // needs the continuation guide. s.isSubSession alone would be wrong: the
  // server also flags orphans whose parent sits in a different group, and it
  // emits those at top level (groups.go:749-773), where there is nothing above
  // for a guide to connect to.
  const indented = depth > groupDepth + 1
  const mcpCount = (s.mcps || []).length
  const skillCount = (s.skills || []).length
  // Persisted showCols from before this option existed lack the key; on by default.
  const showAnnotation = showCols.annotations !== false
  const hasSubline =
    (showCols.branch && s.branch && s.branch !== '—') ||
    (showCols.attach && (mcpCount > 0 || skillCount > 0)) ||
    (showCols.sandbox && (s.sandbox || s.worktree)) ||
    showCols.lastSeen
  return html`
    <div class=${`sess ${sel ? 'sel' : ''} ${s.kind} ${exp ? 'exp' : ''} ${indented ? 'sub' : ''}`}
         data-row-key=${rowKey}
         style=${indentVar(depth - 1)}
         aria-selected=${!!sel}
         onClick=${() => onSelect(s.id)}>
      <span class="sig">${kindSigil(s.kind)}</span>
      <div class="titleline">
        <${Dot} status=${s.status}/>
        <span class="tt">${s.title}</span>
      </div>
      <div class="meta">
        ${showCols.tool && s.tool && html`<span class="tag">${s.tool}</span>`}
        ${showCols.cost && s.cost > 0 && html`<span class="cost">$${s.cost.toFixed(2)}</span>`}
        <button class="row-chev" title="Details" onClick=${e => { e.stopPropagation(); setExp(v => !v) }}>
          ${exp ? '▾' : '▸'}
        </button>
      </div>
      ${showAnnotation && html`<${AnnotationLine} s=${s}/>`}
      ${hasSubline && html`
        <div class="subline">
          ${showCols.branch && s.branch && s.branch !== '—' && html`<span class="trunc"><span class="b">git</span> ${s.branch}</span>`}
          ${showCols.attach && mcpCount > 0 && html`<span class="att-count">${mcpCount} mcp${mcpCount > 1 ? 's' : ''}</span>`}
          ${showCols.attach && skillCount > 0 && html`<span class="att-count skill">${skillCount} skill${skillCount > 1 ? 's' : ''}</span>`}
          ${showCols.sandbox && s.sandbox && html`<span class="att-count warn">docker</span>`}
          ${showCols.sandbox && s.worktree && html`<span class="att-count">worktree</span>`}
          ${showCols.lastSeen && html`<span class="att-count" title="Last active">⏱ ${s.status === 'running' ? 'active now' : formatRelativeTime(s.lastAccessedAt)}</span>`}
        </div>
      `}
      ${exp && html`
        <div class="row-detail" onClick=${e => e.stopPropagation()}>
          <div class="rd-row"><span class="rd-k">tool</span><span class="rd-v">${s.tool || '—'}</span></div>
          ${s.branch && s.branch !== '—' && html`<div class="rd-row"><span class="rd-k">branch</span><span class="rd-v">${s.branch}</span></div>`}
          ${s.path && html`<div class="rd-row"><span class="rd-k">path</span><span class="rd-v" title=${s.path}>${s.path}</span></div>`}
          ${s.cost > 0 && html`<div class="rd-row"><span class="rd-k">cost</span><span class="rd-v ok">$${s.cost.toFixed(2)}</span></div>`}
        </div>
      `}
      <div class="actions" onClick=${e => e.stopPropagation()}>
        ${(s.status === 'running' || s.status === 'waiting')
          ? html`<button class="mini" title="Stop" data-testid="session-stop-btn" onClick=${() => doAction('stop', s)}><${Icon} d=${ICONS.stop} size=${12}/></button>`
          : html`<button class="mini good" title="Start" data-testid="session-start-btn" onClick=${() => doAction('start', s)}><${Icon} d=${ICONS.play} size=${12}/></button>`}
        <button class="mini good" title="Restart" data-testid="session-restart-btn" onClick=${() => doAction('restart', s)}><${Icon} d=${ICONS.restart} size=${12}/></button>
        <button class="mini" title="Edit" data-testid="edit-session-btn" onClick=${() => doAction('edit', s)}><${Icon} d=${ICONS.edit} size=${12}/></button>
        ${s.canFork && html`<button class="mini fork" title="Fork" data-testid="session-fork-btn" onClick=${() => doAction('fork', s)}><${Icon} d=${ICONS.fork} size=${12}/></button>`}
        ${s.worktree && html`<button class="mini" title="Finish worktree (merge + cleanup)" onClick=${() => doAction('worktreeFinish', s)} data-action="worktree-finish" data-testid="session-worktree-finish-btn"><${Icon} d=${ICONS.merge} size=${12}/></button>`}
        <button class="mini warn" title="Archive" data-testid="session-archive-btn" onClick=${() => doAction('archive', s)}><${Icon} d=${ICONS.archive} size=${12}/></button>
        <button class="mini danger" title="Delete" data-testid="session-delete-btn" onClick=${() => doAction('delete', s)}><${Icon} d=${ICONS.trash} size=${12}/></button>
      </div>
    </div>
  `
}

export function Sidebar() {
  const { sessions } = menuModelSignal.value
  const rows = sidebarRowsSignal.value
  const selected = selectedIdSignal.value
  const selectedGroup = selectedGroupSignal.value
  const statusFilters = statusFiltersSignal.value
  const showCols = showColsSignal.value
  const filter = sidebarFilterSignal.value
  const expandedMap = groupExpandedSignal.value
  const remotes = Array.isArray(remoteFleetSignal.value?.remotes) ? remoteFleetSignal.value.remotes : []
  const [showMenu, setShowMenu] = useState(false)
  const [remoteClosed, setRemoteClosed] = useState({})

  const remoteSections = useMemo(() => {
    const needle = (filter || '').trim().toLowerCase()
    return remotes.map(r => {
      const live = Array.isArray(r?.sessions) ? r.sessions.filter(s => !s?.archived) : []
      const visible = (!r.online || r.stale) ? [] : live.filter(s => {
        if (statusFilters && statusFilters.length && !statusFilters.includes(statusBucket(s.status))) return false
        if (!needle) return true
        const hay = `${s.title || ''} ${s.group || ''} ${s.path || ''} ${s.tool || ''} ${r.name || ''}`.toLowerCase()
        return hay.includes(needle)
      })
      return { remote: r, liveCount: live.length, visible }
    }).filter(sec => {
      const needle = (filter || '').trim()
      return !needle || sec.visible.length > 0
    })
  }, [remotes, filter, statusFilters])

  const remoteVisibleCount = useMemo(
    () => remoteSections.reduce((n, sec) => n + sec.visible.length, 0),
    [remoteSections],
  )
  const totalRemoteSessions = useMemo(
    () => remotes.reduce((n, r) => n + ((r?.online && !r?.stale && Array.isArray(r.sessions)) ? r.sessions.filter(s => !s?.archived).length : 0), 0),
    [remotes],
  )

  const totalVisible = useMemo(
    () => rows.reduce((n, r) => n + (r.type === 'session' ? 1 : 0), 0) + remoteVisibleCount,
    [rows, remoteVisibleCount],
  )

  const toggleStatus = (id) => {
    const cur = statusFiltersSignal.value
    statusFiltersSignal.value = cur.includes(id) ? cur.filter(x => x !== id) : [...cur, id]
  }
  const toggleGroup = (p) => toggleGroupOpen(p)
  const onSelect = (id) => {
    selectSession(id)
    activeTabSignal.value = 'terminal'
  }
  const setShowCol = (id) => {
    showColsSignal.value = { ...showCols, [id]: !showCols[id] }
  }

  return html`
    <div class="sidebar">
      <div class="side-head">
        <span class="label">SESSIONS</span>
        <span class="count">${totalVisible}</span>
        <div class="spacer"/>
        <div style="position: relative;">
          <button class=${`icon-btn ${showMenu ? 'active' : ''}`} title="Show columns" aria-label="Show columns"
                  data-testid="show-cols-btn"
                  onClick=${() => setShowMenu(m => !m)}>
            <${Icon} d=${ICONS.filter}/>
          </button>
          ${showMenu && html`
            <div class="show-menu" data-testid="show-cols-menu" onClick=${e => e.stopPropagation()}>
              <div class="sm-head">SHOW IN ROW</div>
              ${SHOW_COL_OPTIONS.map(c => html`
                <label key=${c.id} class="sm-row" data-testid=${`show-col-${c.id}`}>
                  <input type="checkbox" checked=${!!showCols[c.id]} onChange=${() => setShowCol(c.id)}/>
                  <span>${c.label}</span>
                </label>
              `)}
              <div class="sm-foot" onClick=${() => setShowMenu(false)}>done</div>
            </div>
          `}
        </div>
        ${mutationsEnabledSignal.value && html`
          <button class="icon-btn" title="New session (n)" aria-label="New session"
                  onClick=${() => openCreateSessionForGroup(currentGroupPath())}>
            <${Icon} d=${ICONS.plus}/>
          </button>
        `}
      </div>
      <div class="side-filter">
        <input
          placeholder="/ filter"
          data-testid="sidebar-filter-input"
          value=${filter}
          onInput=${e => (sidebarFilterSignal.value = e.target.value)}
        />
        ${STATUS_CHIPS.map(s => html`
          <span key=${s.id}
                class=${`side-chip ${statusFilters.includes(s.id) ? 'on' : ''}`}
                data-testid=${`status-chip-${s.id}`}
                onClick=${() => toggleStatus(s.id)}
                title=${s.id}>
            ${s.sym}
          </span>
        `)}
      </div>
      <div class="side-list">
        ${rows.map(r => r.type === 'group'
          ? html`
            <div key=${r.key}
                 class=${`side-group-head ${r.group.kind || ''} ${selectedGroup === r.path ? 'sel' : ''}`}
                 data-testid=${`group-head-${r.path}`}
                 data-row-key=${r.key}
                 style=${indentVar(r.depth)}
                 aria-selected=${selectedGroup === r.path}
                 onClick=${() => selectGroup(r.path)}>
              <button type="button" class="chev"
                      data-testid=${`group-chev-${r.path}`}
                      title=${isGroupOpen(expandedMap, r.path) ? 'Collapse group' : 'Expand group'}
                      onClick=${e => { e.stopPropagation(); toggleGroup(r.path) }}>
                ${isGroupOpen(expandedMap, r.path) ? '▾' : '▸'}
              </button>
              <span class="name">${r.group.label}</span>
              <span class="badge">(${r.memberCount})</span>
              ${mutationsEnabledSignal.value && !r.group.derived && html`
                <button type="button" class="gact"
                        data-testid=${`group-rename-${r.path}`}
                        title="Rename group" aria-label="Rename group"
                        onClick=${e => { e.stopPropagation(); openRenameGroupDialog(r.path) }}>
                  <${Icon} d=${ICONS.edit} size=${11}/>
                </button>
              `}
            </div>
          `
          : html`
            <${SessionItem} key=${r.key} s=${r.session} sel=${selected === r.id}
                            rowKey=${r.key} depth=${r.depth} groupDepth=${r.groupDepth}
                            onSelect=${onSelect} showCols=${showCols}/>
          `,
        )}
        ${remoteSections.map(({ remote, visible }) => {
          const interactive = !!remote.online && !remote.stale
          const isOpen = !!filter.trim() || !remoteClosed[remote.name]
          return html`
            <div key=${`remote:${remote.name}`}
                 class="side-group-head"
                 data-testid=${`sidebar-remote-head-${remote.name}`}
                 style=${indentVar(0)}
                 onClick=${() => setRemoteClosed(c => ({ ...c, [remote.name]: !c[remote.name] }))}>
              <button type="button" class="chev"
                      title=${isOpen ? 'Collapse remote' : 'Expand remote'}
                      onClick=${e => { e.stopPropagation(); setRemoteClosed(c => ({ ...c, [remote.name]: !c[remote.name] })) }}>
                ${isOpen ? '▾' : '▸'}
              </button>
              <span class="name">${remote.name}</span>
              <span class="badge">${interactive ? `(${visible.length})` : remote.stale ? '(stale)' : '(offline)'}</span>
              ${interactive && mutationsEnabledSignal.value && html`
                <button type="button" class="gact"
                        data-testid=${`sidebar-remote-new-${remote.name}`}
                        title=${`New session on ${remote.name}`}
                        aria-label=${`New session on ${remote.name}`}
                        onClick=${e => { e.stopPropagation(); openCreateSessionForRemote(remote.name) }}>
                  <${Icon} d=${ICONS.plus} size=${11}/>
                </button>
              `}
            </div>
            ${isOpen && visible.map(s => {
              const key = remoteSessionKey(remote.name, s.id)
              const sel = selected === key
              return html`
                <div key=${key}
                     class=${`sess ${sel ? 'sel' : ''} agent`}
                     data-testid="sidebar-remote-session"
                     data-remote-name=${remote.name}
                     data-session-id=${s.id}
                     data-row-key=${`r:${remote.name}:${s.id}`}
                     style=${indentVar(0)}
                     aria-selected=${!!sel}
                     onClick=${() => onSelect(key)}>
                  <span class="sig">${kindSigil('agent')}</span>
                  <div class="titleline">
                    <${Dot} status=${s.status}/>
                    <span class="tt">${s.title || s.id}</span>
                  </div>
                  <div class="meta">
                    ${showCols.tool && s.tool && html`<span class="tag">${s.tool}</span>`}
                  </div>
                  ${s.group && html`<div class="subline"><span class="trunc">${s.group}</span></div>`}
                  ${mutationsEnabledSignal.value && html`
                    <div class="actions" onClick=${e => e.stopPropagation()}>
                      ${(s.status === 'running' || s.status === 'waiting')
                        ? html`<button class="mini" title="Stop" data-testid="remote-session-stop-btn" onClick=${() => doRemoteAction('stop', remote.name, s)}><${Icon} d=${ICONS.stop} size=${12}/></button>`
                        : html`<button class="mini good" title="Start" data-testid="remote-session-start-btn" onClick=${() => doRemoteAction('start', remote.name, s)}><${Icon} d=${ICONS.play} size=${12}/></button>`}
                      <button class="mini good" title="Restart" data-testid="remote-session-restart-btn" onClick=${() => doRemoteAction('restart', remote.name, s)}><${Icon} d=${ICONS.restart} size=${12}/></button>
                      <button class="mini danger" title="Delete" data-testid="remote-session-delete-btn" onClick=${() => doRemoteAction('delete', remote.name, s)}><${Icon} d=${ICONS.trash} size=${12}/></button>
                    </div>
                  `}
                </div>
              `
            })}
          `
        })}
        ${sessions.length === 0 && totalRemoteSessions === 0 && html`
          <div style="padding: 16px; font-family: var(--mono); font-size: 11px; color: var(--muted); text-align: center;">
            No sessions yet. Press <span class="kbd" style="border:1px solid var(--border); padding: 0 4px; border-radius: 3px;">n</span> to create one.
          </div>
        `}
      </div>
    </div>
  `
}
