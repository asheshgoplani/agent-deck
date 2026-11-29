// SettingsPanel.js -- Settings surface (reads GET /api/settings).
// Restyled (PR-B) to use the bundle's `.kv` row layout from app.css.
import { html } from 'htm/preact'
import { useState, useEffect } from 'preact/hooks'
import { settingsSignal, infoDrawerOpenSignal } from './state.js'
import { authHeaders } from './api.js'
import { openWhatsNew } from './version.js'

// What's new replaces the Settings dialog instead of stacking on top of it.
function openWhatsNewFromSettings() {
  infoDrawerOpenSignal.value = false
  openWhatsNew()
}

export function SettingsPanel() {
  const [error, setError] = useState(null)
  const settings = settingsSignal.value

  useEffect(() => {
    if (settings) return
    fetch('/api/settings', { headers: authHeaders() })
      .then(r => { if (!r.ok) throw new Error('Settings request failed: ' + r.status); return r.json() })
      .then(data => { settingsSignal.value = data })
      .catch(err => setError(err.message || 'Failed to load settings'))
  }, [])

  if (error) {
    return html`<div style="font-family: var(--mono); font-size: 12px; color: var(--tn-red);">${error}</div>`
  }
  if (!settings) {
    return html`<div style="font-family: var(--mono); font-size: 12px; color: var(--muted);">Loading…</div>`
  }
  return html`
    <div data-testid="settings-panel" style="display: flex; flex-direction: column; gap: 2px;">
      <div class="kv" data-testid="settings-profile"><span class="k">profile</span><span class="v">${settings.profile || 'default'}</span></div>
      <div class="kv" data-testid="settings-version"><span class="k">version</span><span class="v">agent-deck ${settings.version || 'unknown'}</span></div>
      ${settings.buildDate && html`<div class="kv" data-testid="settings-build-date"><span class="k">build</span><span class="v">built ${settings.buildDate}</span></div>`}
      ${settings.updateAvailable === true && settings.latestVersion && html`<div class="kv" data-testid="settings-update"><span class="k">update</span><span class="v calm">update available: ${settings.latestVersion}</span></div>`}
      <div class="kv"><span class="k">release notes</span><button type="button" class="v link-btn" data-testid="settings-whats-new" onClick=${openWhatsNewFromSettings}>What's new</button></div>
      <div class="kv" data-testid="settings-read-only"><span class="k">read-only</span><span class=${`v ${settings.readOnly ? 'warn' : 'ok'}`}>${settings.readOnly ? 'yes' : 'no'}</span></div>
      <div class="kv" data-testid="settings-web-mutations"><span class="k">web mutations</span><span class=${`v ${settings.webMutations ? 'ok' : 'warn'}`}>${settings.webMutations ? 'enabled' : 'disabled'}</span></div>
      <div class="kv" data-testid="settings-hidden-tools"><span class="k">hidden tools</span><span class="v">${(settings.hiddenTools || []).join(', ') || 'none'}</span></div>
      <div class="kv" data-testid="settings-picker-tools"><span class="k">picker tools</span><span class="v">${(settings.pickerTools || []).join(', ') || 'loading…'}</span></div>
      <div class="kv" data-testid="settings-trusted-domains"><span class="k">trusted domains</span><span class="v">${(settings.trustedDomains || []).join(', ') || 'none'}</span></div>
      <div class="kv" data-testid="settings-confirm-link-open"><span class="k">link confirm</span><span class=${`v ${settings.confirmLinkOpen === false ? 'warn' : 'ok'}`}>${settings.confirmLinkOpen === false ? 'off' : 'on'}</span></div>
      <div class="kv" data-testid="settings-file-link-roots"><span class="k">file link roots</span><span class="v">${(settings.fileLinkRoots || []).join(', ') || 'none (copy path)'}</span></div>
      <div style="font-family: var(--mono); font-size: 11px; color: var(--muted); margin-top: 8px;">
        Edit <code>~/.config/agent-deck/config.toml</code> (<code>[ui] hidden_tools</code>, <code>[web] trusted_domains</code>, <code>[web] file_link_roots</code>) or use TUI Settings → Visible tools…
      </div>
    </div>
  `
}
