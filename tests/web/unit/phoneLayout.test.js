// The opt-in phone layout: App renders the phone shell only when the server
// switch is on, the viewport is a phone and this browser did not pick the
// desktop layout. Every other case is the AppShell of today.
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { render } from 'preact'
import { html } from 'htm/preact'
import { fireEvent, screen, waitFor } from '@testing-library/preact'

const app = '../../../internal/web/static/app/'
vi.mock('../../../internal/web/static/app/AppShell.js', () => ({ AppShell: () => html`<div data-testid="app-shell">desktop</div>` }))
vi.mock('../../../internal/web/static/app/PhoneShell.js', () => ({ PhoneShell: () => html`<div data-testid="phone-shell">phone</div>` }))

let container
const setViewport = phone => vi.stubGlobal('matchMedia', query => ({
  matches: phone && query.includes('max-width: 720px'), media: query,
  addEventListener() {}, removeEventListener() {},
}))
const serve = settings => vi.stubGlobal('fetch', vi.fn(async () => ({ ok: true, status: 200, json: async () => settings })))
const mount = async () => {
  const { App } = await import(app + 'App.js')
  render(html`<${App}/>`, container)
}
const settingsCalls = () => fetch.mock.calls.filter(([path]) => path === '/api/settings').length

beforeEach(() => {
  vi.resetModules()
  localStorage.clear()
  window.history.replaceState(null, '', '/')
  container = document.body.appendChild(document.createElement('div'))
})
afterEach(() => {
  render(null, container)
  container.remove()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('keeps AppShell on a phone viewport when the switch is off', async () => {
  setViewport(true)
  serve({ phoneView: false })
  await mount()
  expect(screen.getByRole('status')).toHaveTextContent('Loading')
  await screen.findByTestId('app-shell')
  expect(screen.queryByTestId('phone-shell')).toBeNull()
  expect(screen.queryByRole('button', { name: 'Phone layout' })).toBeNull()
  expect(settingsCalls()).toBe(1)
})

it('shows the phone shell on a phone viewport when the switch is on', async () => {
  setViewport(true)
  serve({ phoneView: true })
  await mount()
  await screen.findByTestId('phone-shell')
  expect(screen.queryByTestId('app-shell')).toBeNull()
})

it('renders AppShell at once on a desktop viewport and asks for the switch only on a phone viewport', async () => {
  setViewport(false)
  serve({ phoneView: true })
  await mount()
  expect(screen.getByTestId('app-shell')).toBeInTheDocument()
  await new Promise(r => setTimeout(r, 20))
  expect(screen.queryByTestId('phone-shell')).toBeNull()
  expect(settingsCalls()).toBe(0)
  const { phoneViewportSignal } = await import(app + 'phoneLayout.js')
  phoneViewportSignal.value = true
  await screen.findByTestId('phone-shell')
  expect(settingsCalls()).toBe(1)
})

it('falls back to AppShell when the settings request fails', async () => {
  setViewport(true)
  vi.stubGlobal('fetch', vi.fn(async () => { throw new Error('offline') }))
  await mount()
  expect(screen.getByRole('status')).toHaveTextContent('Loading')
  await screen.findByTestId('app-shell')
})

it('falls back to AppShell when the phone layout code fails to load, and retries from Phone layout', async () => {
  setViewport(true)
  serve({ phoneView: true })
  vi.doMock(app + 'PhoneShell.js', () => { throw new Error('offline') })
  await mount()
  await screen.findByTestId('app-shell')
  vi.doMock(app + 'PhoneShell.js', () => ({ PhoneShell: () => html`<div data-testid="phone-shell">phone</div>` }))
  fireEvent.click(await screen.findByRole('button', { name: 'Phone layout' }))
  await screen.findByTestId('phone-shell')
})

it('remembers the desktop choice and offers a Phone layout button back', async () => {
  setViewport(true)
  serve({ phoneView: true })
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

it('asks for the switch once even across viewport changes', async () => {
  setViewport(true)
  serve({ phoneView: true })
  await mount()
  await screen.findByTestId('phone-shell')
  const { phoneViewportSignal } = await import(app + 'phoneLayout.js')
  phoneViewportSignal.value = false
  await screen.findByTestId('app-shell')
  phoneViewportSignal.value = true
  await screen.findByTestId('phone-shell')
  await waitFor(() => expect(settingsCalls()).toBe(1))
})
