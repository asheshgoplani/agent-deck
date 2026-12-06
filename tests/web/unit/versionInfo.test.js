// Version helpers + the one-time "Updated to X · What's new" toast
// (CONTRACT.md: "What's new once per version", "Outdated rule").
import { describe, it, expect, beforeEach, vi } from 'vitest'
import { render } from 'preact'
import { html } from 'htm/preact'
import { waitFor, fireEvent } from '@testing-library/preact'

vi.mock('../../../internal/web/static/app/api.js', () => ({
  authHeaders: () => ({}),
  apiFetch: vi.fn(async (method, path) => {
    if (path.startsWith('/api/whats-new')) {
      return {
        version: '1.16.41',
        entries: [{ version: '1.16.41', date: '2026-11-28', items: ['Kimi Code is a built-in tool.', 'Chat view next to Terminal.'] }],
      }
    }
    return {}
  }),
}))

const V = '../../../internal/web/static/app/version.js'
const KEY = 'agentdeck.whatsNew.seen'

describe('version helpers', () => {
  it('compareVersions orders numeric parts and ignores a leading v', async () => {
    const { compareVersions } = await import(V)
    expect(compareVersions('1.16.41', '1.16.42')).toBeLessThan(0)
    expect(compareVersions('1.16.10', '1.16.9')).toBeGreaterThan(0)
    expect(compareVersions('v1.2.0', '1.2')).toBe(0)
  })

  it('isReleaseVersion rejects dev, empty and pseudo versions', async () => {
    const { isReleaseVersion } = await import(V)
    expect(isReleaseVersion('1.16.41')).toBe(true)
    expect(isReleaseVersion('dev')).toBe(false)
    expect(isReleaseVersion('')).toBe(false)
    expect(isReleaseVersion(undefined)).toBe(false)
    expect(isReleaseVersion('0.0.0-20261128-abcdef')).toBe(false)
  })

  it('newestKnownVersion takes the max of settings and every remote', async () => {
    const { newestKnownVersion } = await import(V)
    expect(newestKnownVersion({ version: '1.16.40', latestVersion: '1.16.41' }, [{ version: '1.16.39' }, { version: 'dev' }])).toBe('1.16.41')
    expect(newestKnownVersion({ version: '1.16.40' }, [{ version: '1.16.42' }])).toBe('1.16.42')
    expect(newestKnownVersion(null, [])).toBe('')
  })

  it('remoteVersionMark marks only known, older versions', async () => {
    const { remoteVersionMark } = await import(V)
    expect(remoteVersionMark({ version: '1.16.39' }, '1.16.41')).toBe('update available: 1.16.41')
    expect(remoteVersionMark({ version: '1.16.41' }, '1.16.41')).toBe('')
    expect(remoteVersionMark({ version: '' }, '1.16.41')).toBe('')
    expect(remoteVersionMark({ version: 'dev' }, '1.16.41')).toBe('')
    expect(remoteVersionMark({}, '1.16.41')).toBe('')
    // The server's own flag counts even if the client knows nothing newer.
    expect(remoteVersionMark({ version: '1.16.39', outdated: true }, '')).toBe('older')
  })
})

describe('one-time what\'s-new toast', () => {
  beforeEach(async () => {
    localStorage.removeItem(KEY)
    const { toastsSignal } = await import('../../../internal/web/static/app/toasts.js')
    toastsSignal.value = []
    const { whatsNewSignal, __resetWhatsNewForTests } = await import(V)
    whatsNewSignal.value = { open: false }
    __resetWhatsNewForTests()
  })

  it('first ever visit stores the version silently', async () => {
    const { checkWhatsNewOnLoad } = await import(V)
    const { toastsSignal } = await import('../../../internal/web/static/app/toasts.js')
    await checkWhatsNewOnLoad({ version: '1.16.41' })
    expect(localStorage.getItem(KEY)).toBe('1.16.41')
    expect(toastsSignal.value).toHaveLength(0)
  })

  it('same version shows nothing', async () => {
    localStorage.setItem(KEY, '1.16.41')
    const { checkWhatsNewOnLoad } = await import(V)
    const { toastsSignal } = await import('../../../internal/web/static/app/toasts.js')
    await checkWhatsNewOnLoad({ version: '1.16.41' })
    expect(toastsSignal.value).toHaveLength(0)
  })

  it('dev or empty version never toasts and never stores', async () => {
    localStorage.setItem(KEY, '1.16.40')
    const { checkWhatsNewOnLoad } = await import(V)
    const { toastsSignal } = await import('../../../internal/web/static/app/toasts.js')
    await checkWhatsNewOnLoad({ version: 'dev' })
    await checkWhatsNewOnLoad({ version: '' })
    await checkWhatsNewOnLoad({})
    expect(toastsSignal.value).toHaveLength(0)
    expect(localStorage.getItem(KEY)).toBe('1.16.40')
  })

  it('a new version shows one sticky toast; dismiss stores the version', async () => {
    localStorage.setItem(KEY, '1.16.40')
    const { checkWhatsNewOnLoad } = await import(V)
    const { toastsSignal } = await import('../../../internal/web/static/app/toasts.js')
    const { ToastContainer } = await import('../../../internal/web/static/app/Toast.js')
    vi.useFakeTimers()
    await checkWhatsNewOnLoad({ version: '1.16.41' })
    await checkWhatsNewOnLoad({ version: '1.16.41' }) // a second check must not stack
    expect(toastsSignal.value).toHaveLength(1)
    vi.advanceTimersByTime(10000)
    vi.useRealTimers()
    expect(toastsSignal.value).toHaveLength(1) // not auto-dismissed
    expect(localStorage.getItem(KEY)).toBe('1.16.40') // not stored until acted on

    const c = document.createElement('div')
    document.body.appendChild(c)
    render(html`<${ToastContainer}/>`, c)
    await waitFor(() => expect(c.querySelector('[data-testid="toast"]')).not.toBeNull())
    expect(c.querySelector('[data-testid="toast"]').textContent).toContain('Updated to 1.16.41 · What\'s new')
    fireEvent.click(c.querySelector('[data-testid="toast-dismiss"]'))
    expect(localStorage.getItem(KEY)).toBe('1.16.41')
    expect(toastsSignal.value).toHaveLength(0)
  })

  it('clicking What\'s new opens the panel since the last seen version and stores', async () => {
    localStorage.setItem(KEY, '1.16.40')
    const { checkWhatsNewOnLoad, whatsNewSignal } = await import(V)
    const { apiFetch } = await import('../../../internal/web/static/app/api.js')
    const { ToastContainer } = await import('../../../internal/web/static/app/Toast.js')
    await checkWhatsNewOnLoad({ version: '1.16.41' })
    const c = document.createElement('div')
    document.body.appendChild(c)
    render(html`<${ToastContainer}/>`, c)
    await waitFor(() => expect(c.querySelector('[data-testid="toast-action"]')).not.toBeNull())
    fireEvent.click(c.querySelector('[data-testid="toast-action"]'))
    expect(localStorage.getItem(KEY)).toBe('1.16.41')
    await waitFor(() => expect(whatsNewSignal.value.open).toBe(true))
    expect(apiFetch).toHaveBeenCalledWith('GET', '/api/whats-new?since=1.16.40')
    expect(c.querySelector('[data-testid="toast"]')).toBeNull()
  })

  it('opening What\'s new any other way (Settings, top bar, footer) also stores and closes the pending toast (review: Codex r2)', async () => {
    localStorage.setItem(KEY, '1.16.40')
    const { checkWhatsNewOnLoad, openWhatsNew, whatsNewSignal } = await import(V)
    const { toastsSignal } = await import('../../../internal/web/static/app/toasts.js')
    await checkWhatsNewOnLoad({ version: '1.16.41' })
    expect(toastsSignal.value).toHaveLength(1)
    await openWhatsNew()
    expect(whatsNewSignal.value.open).toBe(true)
    expect(localStorage.getItem(KEY)).toBe('1.16.41')
    expect(toastsSignal.value).toHaveLength(0)
  })

  it('opening What\'s new with no pending toast leaves the stored version alone', async () => {
    localStorage.setItem(KEY, '1.16.41')
    const { openWhatsNew } = await import(V)
    await openWhatsNew()
    expect(localStorage.getItem(KEY)).toBe('1.16.41')
  })

  it('opening What\'s new while the load check is still fetching: no toast afterwards, version stored (review: Codex r3)', async () => {
    localStorage.setItem(KEY, '1.16.40')
    const { checkWhatsNewOnLoad, openWhatsNew } = await import(V)
    const { toastsSignal } = await import('../../../internal/web/static/app/toasts.js')
    const pending = checkWhatsNewOnLoad({ version: '1.16.41' }) // fetch in flight
    await openWhatsNew()
    await pending
    expect(toastsSignal.value).toHaveLength(0)
    expect(localStorage.getItem(KEY)).toBe('1.16.41')
  })

  it('no entries for the new version stores silently', async () => {
    localStorage.setItem(KEY, '1.16.40')
    const { apiFetch } = await import('../../../internal/web/static/app/api.js')
    apiFetch.mockImplementationOnce(async () => ({ version: '1.16.41', entries: [] }))
    const { checkWhatsNewOnLoad } = await import(V)
    const { toastsSignal } = await import('../../../internal/web/static/app/toasts.js')
    await checkWhatsNewOnLoad({ version: '1.16.41' })
    expect(toastsSignal.value).toHaveLength(0)
    expect(localStorage.getItem(KEY)).toBe('1.16.41')
  })

  it('an older server without /api/whats-new shows nothing', async () => {
    localStorage.setItem(KEY, '1.16.40')
    const { apiFetch } = await import('../../../internal/web/static/app/api.js')
    apiFetch.mockImplementationOnce(async () => { throw new Error('Not Found') })
    const { checkWhatsNewOnLoad } = await import(V)
    const { toastsSignal } = await import('../../../internal/web/static/app/toasts.js')
    await checkWhatsNewOnLoad({ version: '1.16.41' })
    expect(toastsSignal.value).toHaveLength(0)
  })
})

describe('WhatsNewPanel', () => {
  it('lists entries with version, date and plain items', async () => {
    const { openWhatsNew, WhatsNewPanel, whatsNewSignal } = await import(V)
    const c = document.createElement('div')
    document.body.appendChild(c)
    render(html`<${WhatsNewPanel}/>`, c)
    await openWhatsNew()
    await waitFor(() => expect(c.querySelector('[data-testid="whats-new-panel"]')).not.toBeNull())
    const text = c.querySelector('[data-testid="whats-new-panel"]').textContent
    expect(text).toContain("What's new")
    expect(text).toContain('1.16.41')
    expect(text).toContain('2026-11-28')
    expect(c.querySelectorAll('[data-testid="whats-new-item"]')).toHaveLength(2)
    fireEvent.click(c.querySelector('[data-testid="whats-new-close"]'))
    expect(whatsNewSignal.value.open).toBe(false)
  })

  it('says so plainly when the server has no notes', async () => {
    const { apiFetch } = await import('../../../internal/web/static/app/api.js')
    apiFetch.mockImplementationOnce(async () => { throw new Error('Not Found') })
    const { openWhatsNew, WhatsNewPanel } = await import(V)
    const c = document.createElement('div')
    document.body.appendChild(c)
    render(html`<${WhatsNewPanel}/>`, c)
    await openWhatsNew()
    await waitFor(() => expect(c.querySelector('[data-testid="whats-new-empty"]')).not.toBeNull())
    expect(c.querySelector('[data-testid="whats-new-empty"]').textContent).toContain('No release notes')
  })
})
