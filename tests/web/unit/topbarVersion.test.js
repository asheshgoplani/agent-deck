// Fix round 1, defect 1: on a phone (<=720px) the footer is hidden and
// Settings is only reachable through the command palette, so the version
// showed nowhere. The top bar now carries a small, always-visible version
// under the brand; tapping it opens What's new. The update mark there stays
// calm: a small arrow with the full "update available: X" in its title.
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { render } from 'preact'
import { html } from 'htm/preact'
import { fireEvent, waitFor } from '@testing-library/preact'

vi.mock('../../../internal/web/static/app/api.js', async (orig) => ({
  ...(await orig()),
  apiFetch: vi.fn(async () => ({ version: '1.16.41', entries: [] })),
}))

async function mount(settings) {
  const { settingsSignal } = await import('../../../internal/web/static/app/state.js')
  settingsSignal.value = settings
  const { Topbar } = await import('../../../internal/web/static/app/Topbar.js')
  const c = document.createElement('div')
  document.body.appendChild(c)
  render(html`<${Topbar}/>`, c)
  return c
}
const q = (c) => c.querySelector('[data-testid="topbar-version"]')

describe('Top bar version', () => {
  beforeEach(async () => {
    const { whatsNewSignal } = await import('../../../internal/web/static/app/version.js')
    whatsNewSignal.value = { open: false }
  })

  it('shows the release version inside the brand', async () => {
    const c = await mount({ version: '1.16.41' })
    const el = q(c)
    expect(el).not.toBeNull()
    expect(el.closest('.top-brand')).not.toBeNull()
    expect(el.textContent.trim()).toBe('1.16.41')
  })

  it('tapping the version opens What\'s new', async () => {
    const c = await mount({ version: '1.16.41' })
    const { whatsNewSignal } = await import('../../../internal/web/static/app/version.js')
    fireEvent.click(q(c))
    await waitFor(() => expect(whatsNewSignal.value.open).toBe(true))
  })

  it('keeps the update mark calm: a small arrow, full text in the title', async () => {
    const c = await mount({ version: '1.16.41', latestVersion: '1.16.42', updateAvailable: true })
    const el = q(c)
    expect(el.getAttribute('title')).toContain('update available: 1.16.42')
    expect(el.querySelector('[data-testid="topbar-version-update"]')).not.toBeNull()
    expect(el.textContent).not.toContain('update available')
  })

  it('shows nothing for dev or unloaded versions', async () => {
    expect(q(await mount(null))).toBeNull()
    expect(q(await mount({ version: 'dev' }))).toBeNull()
  })

  it('marks the bar has-version only when a release version shows (dev layout unchanged)', async () => {
    expect((await mount({ version: '1.16.41' })).querySelector('header.topbar').classList.contains('has-version')).toBe(true)
    expect((await mount({ version: 'dev' })).querySelector('header.topbar').classList.contains('has-version')).toBe(false)
    expect((await mount(null)).querySelector('header.topbar').classList.contains('has-version')).toBe(false)
  })

  it('is not hidden at phone width', () => {
    const css = readFileSync(resolve(import.meta.dirname, '../../../internal/web/static/app/app.css'), 'utf8')
    // Every rule that sets display:none must leave the top-bar version alone.
    for (const m of css.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
      if (/display:\s*none/.test(m[2])) expect(m[1]).not.toMatch(/top-version/)
    }
    expect(css).toMatch(/\.top-brand \.top-version\s*\{/)
  })

  it('labels pre-release and +local builds instead of hiding them (review: Claude r3 F1)', async () => {
    let c = await mount({ version: '1.17.0-rc1' })
    expect(q(c).textContent.trim()).toBe('1.17.0-rc1')
    c = await mount({ version: '1.16.41+local.20261129.abc12345' })
    expect(q(c).textContent.trim()).toBe('1.16.41+local.20261129.abc12345')
    c = await mount({ version: '1.16.42-0.20261129094136-b0321b21547d+dirty' })
    expect(q(c)).toBeNull()
  })
})
