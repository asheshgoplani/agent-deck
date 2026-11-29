// The footer carries a small, always-visible "agent-deck <version>" and a
// calm update hint when the server knows of a newer release.
import { describe, it, expect } from 'vitest'
import { render } from 'preact'
import { html } from 'htm/preact'

async function mount(settings) {
  const { settingsSignal } = await import('../../../internal/web/static/app/state.js')
  settingsSignal.value = settings
  const { Footer } = await import('../../../internal/web/static/app/Footer.js')
  const c = document.createElement('div')
  document.body.appendChild(c)
  render(html`<${Footer}/>`, c)
  return c
}

describe('Footer version', () => {
  it('shows the version', async () => {
    const c = await mount({ version: '1.16.41' })
    const el = c.querySelector('[data-testid="footer-version"]')
    expect(el.textContent.trim()).toBe('agent-deck 1.16.41')
  })
  it('adds a calm update hint', async () => {
    const c = await mount({ version: '1.16.41', latestVersion: '1.16.42', updateAvailable: true })
    expect(c.querySelector('[data-testid="footer-version"]').textContent).toContain('update available: 1.16.42')
  })
  it('renders nothing when settings have not loaded', async () => {
    const c = await mount(null)
    expect(c.querySelector('[data-testid="footer-version"]')).toBeNull()
  })
  it('shows nothing for a dev or Go pseudo version (a build without a release version)', async () => {
    for (const v of ['dev', '1.16.42-0.20261129094136-b0321b21547d+dirty', 'v0.0.0-20261129-abcdef']) {
      const c = await mount({ version: v, latestVersion: '1.16.42', updateAvailable: true })
      expect(c.querySelector('[data-testid="footer-version"]')).toBeNull()
    }
  })
  it('shows the cleaned version (no leading v) and labels rc and +local builds (review: Codex r3, Claude r3 F1)', async () => {
    const t = async (v) => (await mount({ version: v })).querySelector('[data-testid="footer-version"]').textContent.trim()
    expect(await t('v1.16.41')).toBe('agent-deck 1.16.41')
    expect(await t('1.17.0-rc1')).toBe('agent-deck 1.17.0-rc1')
    expect(await t('1.16.41+local.20261129.abc12345')).toBe('agent-deck 1.16.41+local.20261129.abc12345')
  })
})
