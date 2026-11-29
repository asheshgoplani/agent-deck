// Settings shows "agent-deck <version>", "built <date>", a calm
// "update available: <latest>" line and a What's new button (CONTRACT.md).
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render } from 'preact'
import { html } from 'htm/preact'
import { fireEvent, waitFor } from '@testing-library/preact'

vi.mock('../../../internal/web/static/app/api.js', () => ({
  authHeaders: () => ({}),
  apiFetch: vi.fn(async () => ({ version: '1.16.41', entries: [] })),
}))

async function mount(settings) {
  const { settingsSignal } = await import('../../../internal/web/static/app/state.js')
  settingsSignal.value = settings
  const { SettingsPanel } = await import('../../../internal/web/static/app/SettingsPanel.js')
  const c = document.createElement('div')
  document.body.appendChild(c)
  render(html`<${SettingsPanel}/>`, c)
  return c
}
const q = (c, id) => c.querySelector(`[data-testid="${id}"]`)

describe('Settings version block', () => {
  beforeEach(async () => {
    const { whatsNewSignal } = await import('../../../internal/web/static/app/version.js')
    whatsNewSignal.value = { open: false }
  })

  it('shows version, build date and update line', async () => {
    const c = await mount({ version: '1.16.41', buildDate: '2026-11-28', latestVersion: '1.16.42', updateAvailable: true })
    expect(q(c, 'settings-version').textContent).toContain('agent-deck 1.16.41')
    expect(q(c, 'settings-build-date').textContent).toContain('built 2026-11-28')
    expect(q(c, 'settings-update').textContent).toContain('update available: 1.16.42')
  })

  it('hides update and build lines when unknown (older server)', async () => {
    const c = await mount({ version: '1.16.41' })
    expect(q(c, 'settings-version').textContent).toContain('agent-deck 1.16.41')
    expect(q(c, 'settings-build-date')).toBeNull()
    expect(q(c, 'settings-update')).toBeNull()
  })

  it('no update line when updateAvailable is false', async () => {
    const c = await mount({ version: '1.16.42', latestVersion: '1.16.42', updateAvailable: false })
    expect(q(c, 'settings-update')).toBeNull()
  })

  it("What's new button opens the panel", async () => {
    const c = await mount({ version: '1.16.41' })
    const { whatsNewSignal } = await import('../../../internal/web/static/app/version.js')
    fireEvent.click(q(c, 'settings-whats-new'))
    await waitFor(() => expect(whatsNewSignal.value.open).toBe(true))
  })

  it("What's new replaces Settings instead of stacking on it", async () => {
    const c = await mount({ version: '1.16.41' })
    const { infoDrawerOpenSignal } = await import('../../../internal/web/static/app/state.js')
    const { whatsNewSignal } = await import('../../../internal/web/static/app/version.js')
    infoDrawerOpenSignal.value = true
    fireEvent.click(q(c, 'settings-whats-new'))
    await waitFor(() => expect(whatsNewSignal.value.open).toBe(true))
    expect(infoDrawerOpenSignal.value).toBe(false)
  })
})
