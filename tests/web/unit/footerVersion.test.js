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
})
