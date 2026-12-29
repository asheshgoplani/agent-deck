// panes/FleetPane.js -- At-a-glance overview built from the live menu.
// Renders four stat tiles + a single "Groups" grid of GroupCards (or, when
// the viewer opts in, the status kanban from FleetStatusBoard.js). The bundle
// has additional sections (conductor graph, watcher strip) that depend on
// fields the API does not expose; those render as informative empty hints.
import { html } from 'htm/preact'
import { useEffect, useMemo, useState } from 'preact/hooks'
import { apiFetch } from '../api.js'
import { menuModelSignal, openCreateSessionForRemote } from '../dataModel.js'
import { mutationsEnabledSignal, remoteControlEnabledSignal, remoteFleetSignal, remoteFleetVersion, applyRemoteFleetSnapshot, selectSession, settingsSignal } from '../state.js'
import { newestKnownVersion, remoteVersionMark, displayVersion } from '../version.js'
import { activeTabSignal, fleetViewSignal } from '../uiState.js'
import { AnnotationLine } from '../annotations.js'
import { useLazyComponent } from '../lazyModule.js'
import { remoteSessionKey } from '../phoneList.js'

const EMPTY_REMOTE_COUNTS = {
  remotesOnline: 0, remotesOffline: 0, sessions: 0,
  running: 0, waiting: 0, idle: 0, error: 0, stopped: 0,
}

// Live sessions of one remote. /api/remotes keeps archived rows (archived:
// true) like `remote sessions --json`; an archived session keeps a
// live-looking status, so the card leaves it out, as the server-side counts
// and `remote sessions` text output do (#2972).
function remoteSessions(remote) {
  return Array.isArray(remote?.sessions) ? remote.sessions.filter(s => !s?.archived) : []
}

function remoteHealth(remote) {
  if (!remote.online) return 'error'
  const sessions = remoteSessions(remote)
  if (sessions.some(s => s.status === 'error')) return 'error'
  if (sessions.some(s => s.status === 'waiting')) return 'waiting'
  if (sessions.some(s => s.status === 'running' || s.status === 'starting')) return 'running'
  return 'idle'
}

function remoteAge(remote) {
  const seconds = Math.max(0, Number(remote?.ageSeconds) || 0)
  if (seconds < 60) return `${seconds}s ago`
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m ago`
  return `${Math.floor(seconds / 3600)}h ago`
}

function RemoteCard({ remote, newest, onSelectRemote, canMutate, canControlRemote }) {
  const version = displayVersion(remote.version)
  const mark = remoteVersionMark(remote, newest)
  const sessions = remoteSessions(remote)
  const health = remoteHealth(remote)
  const interactive = canControlRemote && !!remote.online && !remote.stale
  const running = sessions.filter(s => s.status === 'running' || s.status === 'starting').length
  const waiting = sessions.filter(s => s.status === 'waiting').length
  const errors = sessions.filter(s => s.status === 'error').length
  return html`
    <article class=${`group-card fleet-remote-card ${health}`}
      data-testid="fleet-remote-card" data-remote-name=${remote.name}>
      <div class="gc-head">
        <span class="t">${remote.name}</span>
        ${remote.kind ? html`<span class="fleet-remote-kind" data-testid="fleet-remote-kind">${remote.kind}</span>` : null}
        ${remote.owner ? html`<span class="fleet-remote-kind fleet-remote-owner" data-testid="fleet-remote-owner">owner: ${remote.owner}</span>` : null}
        ${version ? html`<span class="fleet-remote-kind fleet-remote-version" data-testid="fleet-remote-version">${version}</span>` : null}
        ${mark ? html`<span class="fleet-remote-outdated" data-testid="fleet-remote-outdated">${mark}</span>` : null}
        <span class="health"><span class=${`d ${health}`}/></span>
        <span class=${`fleet-remote-state ${remote.online ? 'online' : 'offline'}`}>
          ${remote.stale ? 'stale' : remote.online ? (remote.latencyMs ? `${remote.latencyMs}ms` : 'online') : 'offline'}
        </span>
        ${interactive && canMutate && html`
          <button type="button" class="btn ghost fleet-remote-new"
            data-testid="fleet-remote-new-btn"
            aria-label=${`New session on ${remote.name}`}
            onClick=${() => openCreateSessionForRemote(remote.name)}>+ New</button>
        `}
      </div>
      ${!remote.online && sessions.length === 0
        ? html`<div class="fleet-remote-empty">Remote unavailable</div>`
        : sessions.length === 0
          ? html`<div class="fleet-remote-empty">Online · no sessions</div>`
          : html`<div class="gc-tiles">
              ${sessions.map(s => interactive
                ? html`
                  <button type="button" key=${s.id} class="tile fleet-remote-session-tile"
                    data-testid="fleet-remote-session-tile" data-session-id=${s.id}
                    title=${s.path || s.id}
                    onClick=${() => onSelectRemote(remote.name, s.id)}>
                    <span class=${`tdot ${s.status}`}/>
                    <span class="tn">${s.title || s.id}</span>
                    ${s.tool && html`<span class="ttool">${s.tool}</span>`}
                  </button>`
                : html`
                  <div key=${s.id} class="tile fleet-remote-session-tile is-offline"
                    data-testid="fleet-remote-session-tile" data-session-id=${s.id}
                    title=${s.path || s.id}>
                    <span class=${`tdot ${s.status}`}/>
                    <span class="tn">${s.title || s.id}</span>
                    ${s.tool && html`<span class="ttool">${s.tool}</span>`}
                  </div>`)}
            </div>`}
      <div class="gc-foot">
        <span class="cn"><span class="d running"/>${running}</span>
        <span class="cn"><span class="d waiting"/>${waiting}</span>
        <span class="cn"><span class="d error"/>${errors}</span>
        <span class="path" data-testid="fleet-remote-session-count">
          ${sessions.length} session${sessions.length === 1 ? '' : 's'}
        </span>
      </div>
      ${remote.stale && html`<div class="fleet-remote-age" data-testid="fleet-remote-age">
        Last known state · ${remoteAge(remote)}
      </div>`}
    </article>
  `
}

// A group card lists this many session tiles before it folds the rest
// behind a "+N more" toggle.
const GROUP_CARD_TILE_LIMIT = 6

function GroupCard({ name, items, onSelect }) {
  const [expanded, setExpanded] = useState(false)
  const hidden = Math.max(0, items.length - GROUP_CARD_TILE_LIMIT)
  const shown = expanded ? items : items.slice(0, GROUP_CARD_TILE_LIMIT)
  const running = items.filter(s => s.status === 'running').length
  const waiting = items.filter(s => s.status === 'waiting').length
  const errors  = items.filter(s => s.status === 'error').length
  const dominant = errors ? 'error' : waiting ? 'waiting' : running ? 'running' : ''
  return html`
    <div class=${`group-card ${dominant}`} data-testid="fleet-group-card" data-group-name=${name}>
      <div class="gc-head">
        <span class="t">${name}</span>
        <span class="health"><span class=${`d ${dominant || 'idle'}`}/></span>
        <span class="cost"></span>
      </div>
      <div class="gc-tiles">
        ${shown.map(s => html`
          <button key=${s.id} class="tile" data-testid="fleet-session-tile" data-session-id=${s.id} onClick=${() => onSelect(s.id)}>
            <span class=${`tdot ${s.status}`}/>
            <span class="tn">${s.title}</span>
            ${s.tool && html`<span class="ttool">${s.tool}</span>`}
            <${AnnotationLine} s=${s} class="tile-annot"/>
          </button>
        `)}
        ${hidden > 0 && html`
          <button type="button" class="tile gc-more" data-testid="fleet-group-more"
            aria-expanded=${expanded} onClick=${() => setExpanded(!expanded)}>
            ${expanded ? 'Show fewer' : `+${hidden} more`}
          </button>
        `}
      </div>
      <div class="gc-foot">
        <span class="cn"><span class="d running"/>${running}</span>
        <span class="cn"><span class="d waiting"/>${waiting}</span>
        <span class="cn"><span class="d error"/>${errors}</span>
        <span class="path" data-testid="fleet-group-session-count">${items.length} session${items.length === 1 ? '' : 's'}</span>
      </div>
    </div>
  `
}

// The Status view (panes/FleetStatusBoard.js) is opt-in, so its code is
// fetched the first time a viewer picks it rather than shipped with the
// default Groups view (see lazyModule.js; switching to Groups and back
// retries a failed fetch).
function useStatusBoard(needed) {
  const board = useLazyComponent(needed, () => import('./FleetStatusBoard.js'), 'fleetStatusBoard', m => m)
  return needed ? board : null
}

export function FleetPane() {
  const { groups, byGroup, sessions } = menuModelSignal.value
  const remoteFleet = remoteFleetSignal.value
  const [remoteError, setRemoteError] = useState('')

  useEffect(() => {
    let cancelled = false
    let requestRunning = false
    const load = async () => {
      if (requestRunning) return
      requestRunning = true
      try {
        const reqVer = remoteFleetVersion()
        const value = await apiFetch('GET', '/api/remotes')
        if (!cancelled) {
          applyRemoteFleetSnapshot(value, reqVer)
          setRemoteError('')
        }
      } catch (err) {
        if (!cancelled) setRemoteError(err.message || 'Could not scan configured remotes')
      } finally {
        requestRunning = false
      }
    }
    load()
    const interval = setInterval(load, 10000)
    return () => {
      cancelled = true
      clearInterval(interval)
    }
  }, [])

  const localCounts = useMemo(() => ({
    running: sessions.filter(s => s.status === 'running').length,
    waiting: sessions.filter(s => s.status === 'waiting').length,
    error:   sessions.filter(s => s.status === 'error').length,
    idle:    sessions.filter(s => s.status === 'idle').length,
  }), [sessions])
  const remoteCounts = remoteFleet?.counts || EMPTY_REMOTE_COUNTS
  const remotes = Array.isArray(remoteFleet?.remotes) ? remoteFleet.remotes : []
  const remoteTotal = remoteCounts.remotesOnline + remoteCounts.remotesOffline
  const newestVersion = newestKnownVersion(settingsSignal.value, remotes)
  const counts = {
    running: localCounts.running + remoteCounts.running,
    waiting: localCounts.waiting + remoteCounts.waiting,
    error: localCounts.error + remoteCounts.error,
    idle: localCounts.idle + remoteCounts.idle,
  }
  const sessionTotal = sessions.length + remoteCounts.sessions
  const totalCost = sessions.reduce((n, s) => n + (s.cost || 0), 0)

  const onSelect = (id) => {
    selectSession(id)
    activeTabSignal.value = 'terminal'
  }
  const onSelectRemote = (remoteName, sessionId) => {
    selectSession(remoteSessionKey(remoteName, sessionId))
    activeTabSignal.value = 'terminal'
  }
  const canMutate = mutationsEnabledSignal.value
  const canControlRemote = remoteControlEnabledSignal.value
  // Groups is the default; the status kanban is opt-in (agentdeck.fleetView).
  // With no sessions the toggle is hidden, so a persisted Status choice falls
  // back to the plain Groups empty state rather than strand the viewer there.
  const view = sessions.length > 0 && fleetViewSignal.value === 'status' ? 'status' : 'groups'
  const board = useStatusBoard(view === 'status')
  // Conductors are pinned in a banner above the Status board, so its columns
  // and tiles hold the workers only.
  const conductors = board ? sessions.filter(board.isConductorSession) : []
  const workers = board ? sessions.filter(s => !board.isConductorSession(s)) : []
  // Leaf group name ("stride/ws1" -> "ws1"), as the group cards show it.
  const groupLabels = useMemo(
    () => Object.fromEntries(groups.map(g => [g.path, g.name || g.label])),
    [groups],
  )

  return html`
    <div class="fleet" data-testid="fleet-pane">
      ${board && conductors.map(s => html`<${board.ConductorBanner} key=${s.id} s=${s} onSelect=${onSelect}/>`)}
      <div class="fleet-stats">
        <div class="stat" data-testid="fleet-stat-running"><div class="lbl">RUNNING</div><div class="num running">${counts.running}</div></div>
        <div class="stat" data-testid="fleet-stat-waiting"><div class="lbl">WAITING</div><div class="num waiting">${counts.waiting}</div></div>
        <div class="stat" data-testid="fleet-stat-error"><div class="lbl">ERROR</div><div class="num error">${counts.error}</div></div>
        <div class="stat" data-testid="fleet-stat-idle"><div class="lbl">IDLE</div><div class="num idle">${counts.idle}</div></div>
        <div class="stat" data-testid="fleet-stat-cost"><div class="lbl">SPEND · TODAY</div><div class="num cost">$${totalCost.toFixed(2)}</div></div>
        <div class="stat" data-testid="fleet-stat-sessions">
          <div class="lbl">SESSIONS</div>
          <div class="num">${sessionTotal}</div>
          ${remoteTotal > 0 && html`<div class="fleet-remotes-summary" data-testid="fleet-stat-remotes">
            ${remoteCounts.remotesOnline}/${remoteTotal} remotes online
          </div>`}
        </div>
      </div>
      ${board && html`<${board.StatusTiles} sessions=${workers}/>`}

      ${(remoteTotal > 0 || remoteError) && html`
        <div class="fleet-section" data-testid="fleet-remotes-section">
          <div class="fleet-section-head">
            <span class="kicker">REMOTES</span>
            <span class="sub-kicker">${remoteCounts.remotesOnline} online · ${remoteCounts.sessions} sessions</span>
          </div>
          ${remoteError
            ? html`<div class="fleet-remote-error">${remoteError}</div>`
            : html`<div class="fleet-grid">
                ${remotes.map(remote => html`<${RemoteCard} key=${remote.name} remote=${remote} newest=${newestVersion}
                  onSelectRemote=${onSelectRemote} canMutate=${canMutate} canControlRemote=${canControlRemote}/>`)}
              </div>`}
        </div>
      `}

      <div class="fleet-section">
        <div class="fleet-section-head fleet-board-head">
          <span class="kicker">${view === 'status' ? 'BY STATUS' : 'GROUPS'}</span>
          ${sessions.length > 0 && html`<div class=${`fleet-view-toggle${view === 'status' ? ' on-status' : ''}`} role="group" aria-label="Board layout">
            ${[['status', 'Status'], ['groups', 'Groups']].map(([id, label]) => html`
              <button key=${id} class=${view === id ? 'on' : ''} aria-pressed=${view === id}
                      data-testid=${`fleet-view-${id}`} onClick=${() => { fleetViewSignal.value = id }}>${label}</button>
            `)}
          </div>`}
          <span class="sub-kicker">${groups.length} group${groups.length === 1 ? '' : 's'} · ${sessions.length} ${remoteTotal > 0 ? 'local ' : ''}session${sessions.length === 1 ? '' : 's'}</span>
        </div>
        ${view === 'status'
          ? board && html`<${board.StatusKanban} sessions=${workers} groupLabels=${groupLabels} onSelect=${onSelect}/>`
          : groups.length === 0 || sessions.length === 0
          ? html`<div style="font-family: var(--mono); font-size: 11px; color: var(--muted); padding: 16px;">
              No sessions yet. Use the sidebar to create one.
            </div>`
          : html`<div class="fleet-grid">
              ${groups.map(g => {
                const items = byGroup[g.path] || []
                if (items.length === 0) return null
                return html`<${GroupCard} key=${g.path} name=${g.label} items=${items} onSelect=${onSelect}/>`
              })}
            </div>`}
      </div>
    </div>
  `
}
