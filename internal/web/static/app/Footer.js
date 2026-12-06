// Footer.js -- Status bar at the bottom of the shell.
// Bundle's `.footer` class with status counts, profile, keyboard hints.
import { html } from 'htm/preact'
import { menuModelSignal } from './dataModel.js'
import { connectionSignal, systemStatsSignal, settingsSignal } from './state.js'
import { openWhatsNew, shownVersion } from './version.js'
import { profileSignal } from './uiState.js'
import { accountMeters } from './usageMeter.js'

export function Footer() {
  const { sessions } = menuModelSignal.value
  const conn = connectionSignal.value
  const running = sessions.filter(s => s.status === 'running').length
  const waiting = sessions.filter(s => s.status === 'waiting').length
  const errors  = sessions.filter(s => s.status === 'error').length
  const dotStyle = conn === 'connected' ? {} : { background: 'var(--tn-red)', boxShadow: '0 0 6px var(--tn-red)' }
  const stats = systemStatsSignal.value
  const cpu = stats?.cpu?.usage_percent
  const mem = stats?.memory?.usage_percent
  const meters = accountMeters(stats?.accounts, Math.floor(Date.now() / 1000))
  const settings = settingsSignal.value
  // A release, pre-release or +local build, without a leading "v" (dev and
  // local builds such as Go pseudo versions stay out of the footer).
  const version = settings && shownVersion(settings.version)
  const update = settings && settings.updateAvailable === true && settings.latestVersion
  return html`
    <div class="footer">
      <span class="fseg"><span class="d" style=${dotStyle}/>ws · ${conn}</span>
      ${profileSignal.value && html`<span class="fseg">profile · ${profileSignal.value}</span>`}
      <span class="fseg">sessions · ${sessions.length}</span>
      <span class="fseg" style="color: var(--tn-green);">● ${running}</span>
      <span class="fseg" style="color: var(--tn-yellow);">◐ ${waiting}</span>
      <span class="fseg" style="color: var(--tn-red);">✕ ${errors}</span>
      ${typeof cpu === 'number' && html`<span class="fseg">cpu · ${cpu.toFixed(0)}%</span>`}
      ${typeof mem === 'number' && html`<span class="fseg">mem · ${mem.toFixed(0)}%</span>`}
      ${meters.map(m => html`<span key=${'usage:' + m.name} class=${`fseg fusage lvl-${m.level}${m.stale ? ' stale' : ''}`}
          data-testid="footer-usage" data-level=${m.level} title=${m.title}>${m.text}</span>`)}
      <span class="fspacer"/>
      ${version && html`<button type="button" class="fseg fversion" data-testid="footer-version"
          title="What's new" onClick=${() => openWhatsNew()}>agent-deck ${version}${update && html`<span class="fupdate"> · update available: ${update}</span>`}</button>`}
      <span class="fkbd"><span class="k">⌘K</span> palette</span>
      <span class="fkbd"><span class="k">/</span> filter</span>
      <span class="fkbd"><span class="k">n</span> new</span>
      <span class="fkbd"><span class="k">?</span> tweaks</span>
      <span class="fkbd"><span class="k">]</span> rail</span>
    </div>
  `
}
