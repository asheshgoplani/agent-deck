// The phone shell's two screens: the session list and one session as Chat or
// Terminal. TerminalPanel and SessionChat are stubbed so the test can count
// mounts and see the `active` prop.
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { render } from 'preact'
import { html } from 'htm/preact'
import { useEffect } from 'preact/hooks'
import { fireEvent, screen, waitFor, within } from '@testing-library/preact'
import { PhoneShell } from '../../../internal/web/static/app/PhoneShell.js'
import { sessionsSignal, sessionsLoadedSignal, selectedIdSignal, selectSession, mutationsEnabledSignal } from '../../../internal/web/static/app/state.js'
import { groupExpandedSignal } from '../../../internal/web/static/app/uiState.js'
import { phoneDesktopSignal } from '../../../internal/web/static/app/phoneLayout.js'
import { addToast, toastsSignal } from '../../../internal/web/static/app/toasts.js'

const terminal = vi.hoisted(() => ({ mounts: 0, unmounts: 0 }))
const chat = vi.hoisted(() => ({ mounts: 0 }))
vi.mock('../../../internal/web/static/app/TerminalPanel.js', () => ({
  TerminalPanel: () => {
    useEffect(() => { terminal.mounts++; return () => { terminal.unmounts++ } }, [])
    return html`<div data-testid="terminal">terminal</div>`
  },
}))
vi.mock('../../../internal/web/static/app/SessionChat.js', () => ({
  SessionChat: ({ sessionId, active }) => {
    useEffect(() => { chat.mounts++ }, [])
    return html`<div data-testid="chat" data-active=${String(active)}>chat ${sessionId}</div>`
  },
}))

const group = (path, sessionCount = 1) => ({ type: 'group', level: path.split('/').length - 1,
  group: { name: path.split('/').pop(), path, expanded: true, sessionCount } })
const session = (id, groupPath, fields = {}, level = groupPath.split('/').length) => ({ type: 'session', level,
  session: { id, title: id, groupPath, status: 'idle', tool: 'claude', ...fields } })

let container
const mount = () => render(html`<${PhoneShell}/>`, container)
const row = name => screen.getByRole('button', { name: new RegExp('^' + name) })

beforeEach(() => {
  localStorage.clear()
  terminal.mounts = 0
  terminal.unmounts = 0
  chat.mounts = 0
  toastsSignal.value = []
  container = document.body.appendChild(document.createElement('div'))
  window.history.replaceState(null, '', '/')
  mutationsEnabledSignal.value = false
  groupExpandedSignal.value = {}
  phoneDesktopSignal.value = false
  selectedIdSignal.value = null
  sessionsLoadedSignal.value = true
  sessionsSignal.value = [
    group('work', 3),
    session('Builder', 'work', { status: 'running' }),
    session('Helper', 'work', { status: 'waiting', parentSessionId: 'Builder' }, 2),
    session('Picker', 'work', { status: 'waiting', substate: 'interactive-menu' }),
    group('work/api'),
    session('Crashed', 'work/api', { status: 'error' }),
    group('ops'),
    session('Box', 'ops', { tool: 'shell' }),
  ]
})
afterEach(() => {
  render(null, container)
  container.remove()
  selectSession(null)
  vi.restoreAllMocks()
})

it('lists groups and sessions with status and needs-you labels', () => {
  mount()
  const work = container.querySelector('[data-group-path="work"]')
  expect(within(work).getByRole('button', { name: /^work/ })).toHaveAttribute('aria-expanded', 'true')
  expect(within(work).getByText('3 need you')).toBeInTheDocument()
  expect(within(row('Builder')).getByText('running')).toBeInTheDocument()
  expect(within(row('Helper')).getByText('Waiting for you')).toBeInTheDocument()
  expect(within(row('Picker')).getByText('Needs decision')).toBeInTheDocument()
  expect(within(row('Crashed')).getByText('Error')).toBeInTheDocument()
  expect(row('Helper')).toHaveAttribute('data-nested', 'true')
  expect(row('Builder')).toHaveAttribute('data-nested', 'false')
  expect(row('Box')).toHaveTextContent('shell')
})

it('collapses a group and its subgroups through the shared open state', async () => {
  mount()
  fireEvent.click(screen.getByRole('button', { name: /^work/ }))
  await waitFor(() => expect(screen.queryByRole('button', { name: /^Builder/ })).toBeNull())
  expect(groupExpandedSignal.value.work).toBe(false)
  expect(container.querySelector('[data-group-path="work/api"]')).toBeNull()
  expect(row('Box')).toBeInTheDocument()
})

it('opens a session in Chat by default with the URL selection', async () => {
  mount()
  fireEvent.click(row('Builder'))
  expect(selectedIdSignal.value).toBe('Builder')
  expect(await screen.findByTestId('chat')).toHaveAttribute('data-active', 'true')
  expect(screen.getByRole('heading', { name: 'Builder' })).toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Chat' })).toHaveAttribute('aria-pressed', 'true')
  expect(screen.getByRole('button', { name: 'Terminal' })).toHaveAttribute('aria-pressed', 'false')
  expect(screen.queryByTestId('terminal')).toBeNull()
  expect(terminal.mounts).toBe(0)
})

it('mounts the terminal once and keeps it mounted while Chat shows', async () => {
  mount()
  fireEvent.click(row('Builder'))
  await screen.findByTestId('chat')
  fireEvent.click(screen.getByRole('button', { name: 'Terminal' }))
  await screen.findByTestId('terminal')
  expect(screen.getByTestId('chat')).toHaveAttribute('data-active', 'false')
  expect(container.querySelector('.phone-chat')).toHaveAttribute('hidden')
  fireEvent.click(screen.getByRole('button', { name: 'Chat' }))
  await waitFor(() => expect(screen.getByTestId('chat')).toHaveAttribute('data-active', 'true'))
  expect(container.querySelector('.phone-terminal')).toHaveAttribute('hidden')
  expect(screen.getByTestId('terminal')).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Terminal' }))
  await waitFor(() => expect(container.querySelector('.phone-terminal')).not.toHaveAttribute('hidden'))
  expect([terminal.mounts, terminal.unmounts]).toEqual([1, 0])
})

it('opens a shell session straight in Terminal with no tabs', async () => {
  mount()
  fireEvent.click(row('Box'))
  await screen.findByTestId('terminal')
  expect(screen.queryByRole('group', { name: 'Session view' })).toBeNull()
  expect(screen.queryByTestId('chat')).toBeNull()
})

it('returns to the list with Back after opening from the list', async () => {
  const back = vi.spyOn(window.history, 'back').mockImplementation(() => selectSession(null))
  mount()
  fireEvent.click(row('Picker'))
  await screen.findByTestId('chat')
  fireEvent.click(screen.getByRole('button', { name: 'Back to sessions' }))
  expect(back).toHaveBeenCalledTimes(1)
  await waitFor(() => expect(row('Picker')).toBeVisible())
  expect(screen.queryByTestId('chat')).toBeNull()
})

it('returns to the list from a cold /s/{id} load without leaving the app', async () => {
  const back = vi.spyOn(window.history, 'back')
  window.history.replaceState(null, '', '/s/Builder')
  selectSession('Builder')
  mount()
  await screen.findByTestId('chat')
  fireEvent.click(screen.getByRole('button', { name: 'Back to sessions' }))
  expect(back).not.toHaveBeenCalled()
  expect(window.location.pathname).toBe('/')
  await waitFor(() => expect(row('Builder')).toBeVisible())
})

it('switches this browser to the desktop layout', () => {
  mount()
  fireEvent.click(screen.getByRole('button', { name: 'Use desktop layout' }))
  expect(phoneDesktopSignal.value).toBe(true)
  expect(localStorage.getItem('agentdeck.phoneDesktop')).toBe('true')
})

it('shows toasts, such as the path a file link copied', async () => {
  mount()
  addToast("Local file links can't open in the browser. Path copied: /srv/reports/a.txt", 'info')
  expect(await screen.findByText(/Path copied: \/srv\/reports\/a\.txt/)).toBeInTheDocument()
})

it('waits for the session list on a cold /s/{id} load, so a shell never asks for a chat', async () => {
  sessionsSignal.value = []
  sessionsLoadedSignal.value = false
  window.history.replaceState(null, '', '/s/Box')
  selectSession('Box')
  mount()
  await new Promise(r => setTimeout(r, 50))
  expect(chat.mounts).toBe(0)
  sessionsSignal.value = [group('ops'), session('Box', 'ops', { tool: 'shell' })]
  sessionsLoadedSignal.value = true
  expect(await screen.findByTestId('terminal')).toBeInTheDocument()
  expect(chat.mounts).toBe(0)
  expect(screen.queryByRole('group', { name: 'Session view' })).toBeNull()
})

it('opens Chat for a session the list does not have once the list has loaded', async () => {
  window.history.replaceState(null, '', '/s/Gone')
  selectSession('Gone')
  mount()
  expect(await screen.findByTestId('chat')).toHaveAttribute('data-active', 'true')
})
