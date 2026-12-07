// The opt-in phone layout: App renders the phone shell only when the server
// switch is on, the viewport is a phone and this browser did not pick the
// desktop layout. Every other case is the AppShell of today.
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { render } from 'preact'
import { html } from 'htm/preact'
import { configure, fireEvent, screen, waitFor } from '@testing-library/preact'

// Two load-only races made this file flaky (about 1 run in 12 with 48 busy
// CPUs and 4 vitest workers):
// 1. vi.doMock() only queues the mock; the queue is resolved asynchronously on
//    the next import. The previous test's afterEach re-registered the working
//    PhoneShell and nothing imported it before the "fails to load" test queued
//    its throwing one. Under load the older registration could finish last and
//    win, so that test got a working PhoneShell and never saw the failure.
//    restorePhoneShell() imports the module right after registering it, which
//    drains the queue, so registrations always apply in the order they were made.
// 2. findBy*/waitFor give up after 1s of wall-clock. The lazy PhoneShell import
//    can take longer than that on a loaded machine while the test is still
//    correct. Polling stops as soon as the element appears, so a healthy run
//    waits no longer; the deadline only has to stay inside the per-test
//    timeout, which is what decides a real hang.
configure({ asyncUtilTimeout: 20_000 })
vi.setConfig({ testTimeout: 30_000 })

const app = '../../../internal/web/static/app/'
vi.mock('../../../internal/web/static/app/AppShell.js', async () => {
  const { useEffect } = await import('preact/hooks')
  return { AppShell: () => {
    useEffect(() => { globalThis.appShellMounts = (globalThis.appShellMounts || 0) + 1 }, [])
    return html`<div data-testid="app-shell">desktop</div>`
  } }
})
vi.mock('../../../internal/web/static/app/PhoneShell.js', () => ({ PhoneShell: () => html`<div data-testid="phone-shell">phone</div>` }))

let container
const setViewport = phone => vi.stubGlobal('matchMedia', query => ({
  matches: phone && query.includes('max-width: 720px'), media: query,
  addEventListener() {}, removeEventListener() {},
}))
const settings = {
  webMutations: false, trustedDomains: ['gitlab.corp.example'], confirmLinkOpen: false,
  fileLinkRoots: ['/srv/reports'], fileLinkHost: 'deck-host',
}
// The server writes [web] phone_view into index.html. The phone shell still
// reads /api/settings for the mutation gate.
const serve = phoneView => {
  document.head.querySelector('meta[name="agentdeck-phone-view"]')?.remove()
  const meta = document.head.appendChild(document.createElement('meta'))
  meta.name = 'agentdeck-phone-view'
  meta.content = String(phoneView)
  vi.stubGlobal('fetch', vi.fn(async () => ({ ok: true, status: 200, json: async () => settings })))
}
const mount = async () => {
  const { App } = await import(app + 'App.js')
  render(html`<${App}/>`, container)
}
const restorePhoneShell = async () => {
  vi.doMock(app + 'PhoneShell.js', () => ({ PhoneShell: () => html`<div data-testid="phone-shell">phone</div>` }))
  await import(app + 'PhoneShell.js')
}
const settingsCalls = () => fetch.mock.calls.filter(([path]) => path === '/api/settings').length

beforeEach(() => {
  vi.resetModules()
  localStorage.clear()
  window.history.replaceState(null, '', '/')
  globalThis.appShellMounts = 0
  container = document.body.appendChild(document.createElement('div'))
})
afterEach(async () => {
  render(null, container)
  container.remove()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  await restorePhoneShell()
})

it('keeps AppShell on a phone viewport when the switch is off, with no loading screen and no request', async () => {
  setViewport(true)
  serve(false)
  await mount()
  expect(screen.getByTestId('app-shell')).toBeInTheDocument()
  expect(screen.queryByText('Loading…')).toBeNull()
  await new Promise(r => setTimeout(r, 20))
  expect(screen.queryByTestId('phone-shell')).toBeNull()
  expect(screen.queryByRole('button', { name: 'Phone layout' })).toBeNull()
  expect(settingsCalls()).toBe(0)
})

it('keeps the same AppShell when a desktop window narrows with the switch off', async () => {
  setViewport(false)
  serve(false)
  await mount()
  await waitFor(() => expect(globalThis.appShellMounts).toBe(1))
  const { phoneViewportSignal } = await import(app + 'phoneLayout.js')
  phoneViewportSignal.value = true
  await Promise.resolve()
  expect(screen.queryByText('Loading…')).toBeNull()
  expect(screen.getByTestId('app-shell')).toBeInTheDocument()
  await new Promise(r => setTimeout(r, 100))
  expect(globalThis.appShellMounts).toBe(1)
})

it('shows the phone shell on a phone viewport when the switch is on', async () => {
  setViewport(true)
  serve(true)
  await mount()
  await screen.findByTestId('phone-shell')
  expect(screen.queryByTestId('app-shell')).toBeNull()
  await waitFor(() => expect(settingsCalls()).toBe(1))
})

it('gives the phone shell the same settings as the desktop, link policy included', async () => {
  setViewport(true)
  serve(true)
  await mount()
  await screen.findByTestId('phone-shell')
  const state = await import(app + 'state.js')
  await waitFor(() => expect(state.confirmLinkOpenSignal.value).toBe(false))
  expect(state.trustedDomainsSignal.value).toEqual(['gitlab.corp.example'])
  expect(state.fileLinkRootsSignal.value).toEqual(['/srv/reports'])
  expect(state.fileLinkHostSignal.value).toBe('deck-host')
  expect(state.mutationsEnabledSignal.value).toBe(false)
})

it('renders AppShell on a desktop viewport and switches when it becomes a phone viewport', async () => {
  setViewport(false)
  serve(true)
  await mount()
  expect(screen.getByTestId('app-shell')).toBeInTheDocument()
  await new Promise(r => setTimeout(r, 20))
  expect(screen.queryByTestId('phone-shell')).toBeNull()
  expect(settingsCalls()).toBe(0)
  const { phoneViewportSignal } = await import(app + 'phoneLayout.js')
  phoneViewportSignal.value = true
  await screen.findByTestId('phone-shell')
  await waitFor(() => expect(settingsCalls()).toBe(1))
})

it('asks for the settings again after a failed request', async () => {
  setViewport(true)
  serve(true)
  fetch.mockImplementationOnce(async () => { throw new Error('offline') })
  await mount()
  await screen.findByTestId('phone-shell')
  await waitFor(() => expect(settingsCalls()).toBe(1))
  const { phoneViewportSignal } = await import(app + 'phoneLayout.js')
  phoneViewportSignal.value = false
  await screen.findByTestId('app-shell')
  phoneViewportSignal.value = true
  await screen.findByTestId('phone-shell')
  await waitFor(() => expect(settingsCalls()).toBe(2))
})

it('falls back to AppShell when the phone layout code fails to load, and retries from Phone layout', async () => {
  setViewport(true)
  serve(true)
  vi.doMock(app + 'PhoneShell.js', () => { throw new Error('offline') })
  await mount()
  await screen.findByTestId('app-shell')
  await restorePhoneShell()
  fireEvent.click(await screen.findByRole('button', { name: 'Phone layout' }))
  await screen.findByTestId('phone-shell')
})

it('remembers the desktop choice and offers a Phone layout button back', async () => {
  setViewport(true)
  serve(true)
  localStorage.setItem('agentdeck.phoneDesktop', 'true')
  await mount()
  await screen.findByTestId('app-shell')
  fireEvent.click(await screen.findByRole('button', { name: 'Phone layout' }))
  await screen.findByTestId('phone-shell')
  expect(localStorage.getItem('agentdeck.phoneDesktop')).toBe('false')

  const { useDesktopLayout } = await import(app + 'phoneLayout.js')
  useDesktopLayout(true)
  await screen.findByTestId('app-shell')
  expect(localStorage.getItem('agentdeck.phoneDesktop')).toBe('true')
})

it('asks for the settings once even across viewport changes', async () => {
  setViewport(true)
  serve(true)
  await mount()
  await screen.findByTestId('phone-shell')
  const { phoneViewportSignal } = await import(app + 'phoneLayout.js')
  phoneViewportSignal.value = false
  await screen.findByTestId('app-shell')
  phoneViewportSignal.value = true
  await screen.findByTestId('phone-shell')
  await waitFor(() => expect(settingsCalls()).toBe(1))
})
