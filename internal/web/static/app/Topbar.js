// Topbar.js -- Top navigation bar (rewrite). Brand left, tabs+search center,
// connection pill / profile / rail toggle / tweaks right.
//
// Replaces the previous Tailwind-based Topbar. Uses bundle's `.topbar` class
// from app.css. Tabs are NOT wired to API endpoints that don't exist —
// MCP/Skills/Conductor/Watchers panes render informative placeholders.
import { html } from 'htm/preact'
import { Logo, Icon, ICONS } from './icons.js'
import { menuModelSignal } from './dataModel.js'
import { connectionSignal, profilesSignal, commandCenterSignal, openTab, settingsSignal } from './state.js'
import { isReleaseVersion, openWhatsNew } from './version.js'
import {
  activeTabSignal, paletteOpenSignal, tweaksOpenSignal,
  railSignal, profileSignal,
} from './uiState.js'
import { ToastHistoryDrawerToggle } from './ToastHistoryDrawer.js'
import { tabStrip } from './paneRegistry.js'

// Tab order and labels come from the pane registry (issue #2137).
const TABS = tabStrip()

// TopbarVersion: the one always-visible version (the footer is hidden on
// phones). Release versions only; tapping it opens What's new. A newer
// release adds a small calm arrow; the full "update available: X" is in the
// title (the footer and Settings spell it out where there is room).
function TopbarVersion() {
  const s = settingsSignal.value
  if (!s || !isReleaseVersion(s.version)) return null
  const version = String(s.version).trim().replace(/^v/i, '')
  const update = s.updateAvailable === true && s.latestVersion ? s.latestVersion : ''
  const title = update ? `agent-deck ${version} · update available: ${update} · What's new` : `agent-deck ${version} · What's new`
  return html`<button type="button" class="top-version" data-testid="topbar-version"
      title=${title} aria-label=${title} onClick=${() => openWhatsNew()}>${version}${update && html`<span class="top-version-update" data-testid="topbar-version-update" aria-hidden="true"> ↑</span>`}</button>`
}

export function Topbar() {
  const activeTab = activeTabSignal.value
  const conn = connectionSignal.value
  const rail = railSignal.value
  const { sessions } = menuModelSignal.value
  const sessionsBadge = sessions.filter(s => s.status === 'waiting' || s.status === 'error').length
  const pendingNeeds = sessions.reduce((n, s) => n + (s.pendingNeeds || 0), 0)
  const cc = commandCenterSignal.value
  const decisionsBadge = cc && Array.isArray(cc.decisionsWaiting) ? cc.decisionsWaiting.length : 0

  // With a release version under the brand the bar needs a little more room
  // on phones (app.css .topbar.has-version); dev builds keep the old layout.
  const hasVersion = isReleaseVersion(settingsSignal.value?.version)
  const connClass = conn === 'connected' ? '' : 'off'
  const connDotStyle = conn === 'connected'
    ? {}
    : { background: 'var(--tn-red)', boxShadow: '0 0 6px var(--tn-red)' }

  return html`
    <header class=${`topbar ${hasVersion ? 'has-version' : ''}`}>
      <div class="top-brand">
        <${Logo}/>
        <div class="brand-stack">
          <div class="brand-text">agent-deck<span class="dim">web</span></div>
          <${TopbarVersion}/>
        </div>
      </div>
      <div class="top-mid">
        <button class="top-search" onClick=${() => (paletteOpenSignal.value = true)}>
          <${Icon} d=${ICONS.search} size=${13}/>
          <input readonly placeholder="Jump to session, search conversations, run command…"/>
          <span class="kbd">⌘K</span>
        </button>
        <div class="top-tabs">
          ${TABS.map(t => html`
            <button key=${t.id}
              class=${`top-tab ${activeTab === t.id ? 'active' : ''}`}
              onClick=${() => openTab(t.id)}>
              ${t.label}
              ${t.id === 'conductor' && pendingNeeds > 0 && html`<span class="badge">${pendingNeeds}</span>`}
              ${t.id === 'fleet' && sessionsBadge > 0 && html`<span class="badge">${sessionsBadge}</span>`}
              ${t.id === 'command-center' && decisionsBadge > 0 && html`<span class="badge">${decisionsBadge}</span>`}
            </button>
          `)}
        </div>
      </div>
      <div class="top-right">
        <div class=${`conn-pill ${connClass}`} title=${`ws · ${conn === 'connected' ? 'live' : conn}`}>
          <span class="dot" style=${connDotStyle}/>ws · ${conn === 'connected' ? 'live' : conn}
        </div>
        ${(() => {
          const p = profilesSignal.value
          const list = p && Array.isArray(p.profiles) ? p.profiles : null
          // Hold until /api/profiles resolves so we never flash a hardcoded
          // default on cold load.
          if (!list || list.length === 0) return null
          // The profile is bound once at server startup (buildWebServer); the
          // web UI has no server-side switch endpoint. Render the current
          // profile as static, read-only text rather than an interactive
          // <select> so users aren't misled into thinking a switch silently
          // failed (issue #1365). The breadcrumb label still reads
          // profileSignal, which AppShell seeds from /api/profiles' `current`.
          const current = profileSignal.value || p.current || list[0]
          return html`
            <span class="icon-btn"
              style=${{ width: 'auto', padding: '0 8px', fontFamily: 'var(--mono)', fontSize: '11px', cursor: 'default' }}
              title="Active profile (bound at startup; not switchable from the web UI)">
              ${current}
            </span>
          `
        })()}
        <${ToastHistoryDrawerToggle}/>
        <button
          class=${`icon-btn ${rail === 'visible' ? 'active' : ''}`}
          onClick=${() => (railSignal.value = rail === 'visible' ? 'hidden' : 'visible')}
          title=${rail === 'visible' ? 'Hide right rail (])' : 'Show right rail (])'}
          aria-label="Toggle right rail">
          <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor"
               stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <rect x="3" y="3" width="18" height="18" rx="2"/>
            <line x1="15" y1="3" x2="15" y2="21"/>
            ${rail === 'visible' && html`<line x1="18" y1="8" x2="18" y2="16" opacity="0.5"/>`}
          </svg>
        </button>
        <button class="icon-btn" onClick=${() => (tweaksOpenSignal.value = !tweaksOpenSignal.value)} title="Tweaks" aria-label="Tweaks">
          <${Icon} d=${ICONS.settings}/>
        </button>
      </div>
    </header>
  `
}
