// The phone shell's two screens: the session list and one session as Chat or
// Terminal. TerminalPanel and SessionChat are stubbed so the test can count
// mounts and see the `active` prop.
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { render } from 'preact'
import { html } from 'htm/preact'
import { useEffect } from 'preact/hooks'
import { fireEvent, screen, waitFor, within } from '@testing-library/preact'
import { PhoneShell } from '../../../internal/web/static/app/PhoneShell.js'
import { sessionsSignal, sessionsLoadedSignal, selectedIdSignal, selectSession, selectGroup, mutationsEnabledSignal, createSessionDialogSignal, remoteControlEnabledSignal } from '../../../internal/web/static/app/state.js'
import { groupExpandedSignal } from '../../../internal/web/static/app/uiState.js'
import { phoneDesktopSignal } from '../../../internal/web/static/app/phoneLayout.js'
import { addToast, toastsSignal } from '../../../internal/web/static/app/toasts.js'
import { parseRemoteSessionKey } from '../../../internal/web/static/app/phoneList.js'

const terminal = vi.hoisted(() => ({ mounts: 0, unmounts: 0 }))
const chat = vi.hoisted(() => ({ mounts: 0 }))
vi.mock('../../../internal/web/static/app/TerminalPanel.js', () => ({
  TerminalPanel: () => {
    useEffect(() => { terminal.mounts++; return () => { terminal.unmounts++ } }, [])
    return html`<div data-testid="terminal">terminal</div>`
  },
}))
vi.mock('../../../internal/web/static/app/SessionChat.js', () => ({
  SessionChat: ({ sessionId, remoteName, active }) => {
    useEffect(() => { chat.mounts++ }, [])
    return html`<div data-testid="chat" data-active=${String(active)} data-remote=${remoteName || ''}>chat ${sessionId}</div>`
  },
}))

const group = (path, sessionCount = 1) => ({ type: 'group', level: path.split('/').length - 1,
  group: { name: path.split('/').pop(), path, expanded: true, sessionCount } })
const session = (id, groupPath, fields = {}, level = groupPath.split('/').length) => ({ type: 'session', level,
  session: { id, title: id, groupPath, status: 'idle', tool: 'claude', ...fields } })

const remotes = vi.hoisted(() => ({ body: { remotes: [] }, ok: true, calls: 0, signals: [] }))
const posts = vi.hoisted(() => [])
const create = vi.hoisted(() => ({ gate: null }))
const fetchRemotes = vi.fn(async (url, opts = {}) => {
  if (opts.method === 'POST' && url === '/api/sessions') {
    posts.push(JSON.parse(opts.body))
    if (create.gate) await create.gate
    return { ok: true, json: async () => ({ sessionId: 'Fresh' }) }
  }
  if (url !== '/api/remotes') return { ok: true, json: async () => ({}) }
  remotes.calls++
  remotes.signals.push(opts.signal)
  return { ok: remotes.ok, json: async () => {
    if (remotes.body instanceof Error) throw remotes.body
    return remotes.body
  } }
})

let container
const mount = () => render(html`<${PhoneShell}/>`, container)
const row = name => screen.getByRole('button', { name: new RegExp('^' + name) })

beforeEach(() => {
  localStorage.clear()
  remotes.body = { remotes: [] }
  remotes.ok = true
  remotes.calls = 0
  remotes.signals = []
  posts.length = 0
  create.gate = null
  createSessionDialogSignal.value = null
  vi.stubGlobal('fetch', fetchRemotes)
  terminal.mounts = 0
  terminal.unmounts = 0
  chat.mounts = 0
  toastsSignal.value = []
  container = document.body.appendChild(document.createElement('div'))
  window.history.replaceState(null, '', '/')
  mutationsEnabledSignal.value = false
  remoteControlEnabledSignal.value = false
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
  vi.useRealTimers()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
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

const search = () => screen.getByRole('searchbox', { name: 'Search sessions' })
const filterButton = () => screen.getByRole('button', { name: /^Filter:/ })
const chooseFilter = name => {
  fireEvent.click(filterButton())
  fireEvent.click(screen.getByRole('menuitemradio', { name }))
}
const shownIds = () => [...container.querySelectorAll('.phone-session')].map(el => el.dataset.sessionId)

it('filters sessions by title or group with search and restores the tree when cleared', async () => {
  mount()
  fireEvent.input(search(), { target: { value: 'crash' } })
  await waitFor(() => expect(shownIds()).toEqual(['Crashed']))
  expect(container.querySelector('[data-group-path="ops"]')).toBeNull()
  expect(container.querySelector('[data-group-path="work"]')).not.toBeNull()
  fireEvent.input(search(), { target: { value: 'OPS' } })
  await waitFor(() => expect(shownIds()).toEqual(['Box']))
  fireEvent.input(search(), { target: { value: 'nothing-here' } })
  expect(await screen.findByText(/No matching sessions/)).toBeInTheDocument()
  fireEvent.keyDown(search(), { key: 'Escape' })
  await waitFor(() => expect(shownIds()).toEqual(['Builder', 'Helper', 'Picker', 'Crashed', 'Box']))
  expect(row('Helper')).toHaveAttribute('data-nested', 'true')
})

it.each([
  ['Running', ['Builder']],
  ['Waiting for input', ['Helper', 'Picker']],
  ['Needs attention', ['Helper', 'Picker', 'Crashed']],
  ['All', ['Builder', 'Helper', 'Picker', 'Crashed', 'Box']],
])('shows only %s sessions with that status filter', async (name, ids) => {
  mount()
  if (name === 'All') chooseFilter('Running')
  chooseFilter(name)
  await waitFor(() => expect(shownIds()).toEqual(ids))
  expect(filterButton()).toHaveAccessibleName('Filter: ' + name)
  expect(filterButton()).toHaveTextContent(name)
})

it('opens the filter menu on the checked item, closes it with Escape and returns focus', async () => {
  mount()
  chooseFilter('Running')
  expect(document.activeElement).toBe(filterButton())
  fireEvent.click(filterButton())
  expect(filterButton()).toHaveAttribute('aria-expanded', 'true')
  const checked = screen.getByRole('menuitemradio', { name: 'Running' })
  expect(checked).toHaveAttribute('aria-checked', 'true')
  expect(document.activeElement).toBe(checked)
  fireEvent.keyDown(document, { key: 'Escape' })
  await waitFor(() => expect(screen.queryByRole('menu')).toBeNull())
  expect(document.activeElement).toBe(filterButton())
  expect(filterButton()).toHaveAccessibleName('Filter: Running')
})

const fleet = () => ({ remotes: [
  { name: 'gpu', online: true, sessions: [
    { id: 'r1', title: 'train', tool: 'claude', status: 'running', group: 'ml' },
    { id: 'r2', title: 'eval', tool: 'codex', status: 'waiting', group: 'ml' },
    { id: 'r3', title: 'old', tool: 'claude', status: 'idle', archived: true },
  ] },
  { name: 'nas', online: false, issue: 'ssh timeout', sessions: [] },
  { name: 'pi', online: true, stale: true, sessions: [{ id: 'p1', title: 'cached', tool: 'claude', status: 'running' }] },
] })
const remoteSection = name => screen.getByRole('region', { name: 'Remote ' + name })

it('lists remote sessions below the local groups with offline and stale remotes', async () => {
  remotes.body = fleet()
  mount()
  const gpu = await screen.findByRole('region', { name: 'Remote gpu' })
  expect(within(gpu).getByRole('button', { name: /^train/ })).toHaveTextContent('claude · ml')
  expect(within(gpu).getByRole('button', { name: /^eval/ })).toHaveTextContent('Waiting for you')
  expect(within(gpu).queryByText('old')).toBeNull()
  expect(within(gpu).getByText('1 need you')).toBeInTheDocument()
  expect(within(remoteSection('nas')).getByText('Offline')).toBeInTheDocument()
  expect(within(remoteSection('nas')).getByText(/Remote offline: ssh timeout/)).toBeInTheDocument()
  expect(within(remoteSection('pi')).getByText('Stale')).toBeInTheDocument()
  expect(within(remoteSection('pi')).queryByText('cached')).toBeNull()
  const sections = [...container.querySelectorAll('.phone-group')]
  expect(sections.indexOf(gpu)).toBeGreaterThan(sections.indexOf(container.querySelector('[data-group-path="ops"]')))
  fireEvent.click(within(gpu).getByRole('button', { name: /^▾ gpu|gpu/ }))
  await waitFor(() => expect(within(remoteSection('gpu')).queryByText('train')).toBeNull())
  expect(within(remoteSection('gpu')).getAllByRole('button')[0]).toHaveAttribute('aria-expanded', 'false')
  expect(within(remoteSection('nas')).getByText(/Remote offline/)).toBeInTheDocument()
})

it('shows a remotes fetch error as one line', async () => {
  remotes.ok = false
  remotes.body = { error: { message: 'remote fleet unavailable' } }
  mount()
  expect(await screen.findByRole('alert')).toHaveTextContent('Remote sessions: remote fleet unavailable')
  expect(row('Builder')).toBeInTheDocument()
})

it('applies search and status filters to remote sessions too', async () => {
  remotes.body = fleet()
  mount()
  await screen.findByRole('region', { name: 'Remote gpu' })
  chooseFilter('Waiting for input')
  await waitFor(() => expect(shownIds()).toEqual(['Helper', 'Picker', 'r2']))
  expect(screen.queryByRole('region', { name: 'Remote nas' })).toBeNull()
  chooseFilter('All')
  fireEvent.input(search(), { target: { value: 'gpu' } })
  await waitFor(() => expect(shownIds()).toEqual(['r1', 'r2']))
  fireEvent.input(search(), { target: { value: 'train' } })
  await waitFor(() => expect(shownIds()).toEqual(['r1']))
})

it('keeps remote sessions Chat-only when remote control is off by default', async () => {
  remotes.body = { remotes: [{ name: 'gpu', online: true, sessions: [{ id: 'r1', title: 'train', tool: 'claude', status: 'running' }] }] }
  mount()
  fireEvent.click(await screen.findByRole('button', { name: /^train/ }))
  const view = await screen.findByTestId('chat')
  expect(view).toHaveAttribute('data-remote', 'gpu')
  expect(screen.queryByRole('group', { name: 'Session view' })).toBeNull()
  expect(screen.queryByRole('button', { name: 'Terminal' })).toBeNull()
  expect(terminal.mounts).toBe(0)
})

it('opens a remote session with Chat and Terminal tabs when remote control is enabled, and Back returns to the list', async () => {
  remoteControlEnabledSignal.value = true
  const back = vi.spyOn(window.history, 'back').mockImplementation(() => selectSession(null))
  remotes.body = { remotes: [{ name: 'gpu box', online: true, sessions: [{ id: 'r:1', title: 'train', tool: 'claude', status: 'running' }] }] }
  mount()
  fireEvent.click(await screen.findByRole('button', { name: /^train/ }))
  expect(selectedIdSignal.value).toBe('remote:gpu%20box:r%3A1')
  const view = await screen.findByTestId('chat')
  expect(view).toHaveAttribute('data-remote', 'gpu box')
  expect(view).toHaveTextContent('chat r:1')
  expect(screen.getByRole('heading', { name: 'train' })).toBeInTheDocument()
  expect(screen.getByText('Remote gpu box')).toBeInTheDocument()
  expect(screen.getByRole('group', { name: 'Session view' })).toBeInTheDocument()
  expect(terminal.mounts).toBe(0)
  fireEvent.click(screen.getByRole('button', { name: 'Terminal' }))
  expect(await screen.findByTestId('terminal')).toBeInTheDocument()
  await waitFor(() => expect(terminal.mounts).toBe(1))
  fireEvent.click(screen.getByRole('button', { name: 'Back to sessions' }))
  expect(back).toHaveBeenCalledTimes(1)
  await waitFor(() => expect(screen.getByRole('button', { name: /^train/ })).toBeVisible())
  expect(screen.queryByTestId('chat')).toBeNull()
})

it('opens a remote shell session directly in Terminal when remote control is enabled', async () => {
  remoteControlEnabledSignal.value = true
  remotes.body = { remotes: [{ name: 'gpu', online: true, sessions: [{ id: 's1', title: 'sh', tool: 'shell', status: 'running' }] }] }
  mount()
  fireEvent.click(await screen.findByRole('button', { name: /^sh/ }))
  expect(await screen.findByTestId('terminal')).toBeInTheDocument()
  expect(chat.mounts).toBe(0)
  expect(screen.queryByRole('group', { name: 'Session view' })).toBeNull()
})

it('opens a remote session from a cold /s/ URL', async () => {
  remoteControlEnabledSignal.value = true
  window.history.replaceState(null, '', '/s/' + encodeURIComponent('remote:gpu:r1'))
  selectSession('remote:gpu:r1')
  mount()
  expect(await screen.findByTestId('chat')).toHaveAttribute('data-remote', 'gpu')
  expect(screen.getByRole('button', { name: 'Terminal' })).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Back to sessions' }))
  expect(window.location.pathname).toBe('/')
})

it('opens a remote shell session directly in Terminal from a cold /s/ URL', async () => {
  remoteControlEnabledSignal.value = true
  remotes.body = { remotes: [{ name: 'gpu', online: true, sessions: [{ id: 'sh1', title: 'sh', tool: 'shell', status: 'running' }] }] }
  window.history.replaceState(null, '', '/s/' + encodeURIComponent('remote:gpu:sh1'))
  selectSession('remote:gpu:sh1')
  mount()
  expect(await screen.findByTestId('terminal')).toBeInTheDocument()
  expect(chat.mounts).toBe(0)
  expect(screen.queryByRole('group', { name: 'Session view' })).toBeNull()
})

it('polls remotes only while the list shows and stops on unmount', async () => {
  vi.useFakeTimers()
  mount()
  await vi.advanceTimersByTimeAsync(50)
  expect(remotes.calls).toBe(1)
  await vi.advanceTimersByTimeAsync(15000)
  expect(remotes.calls).toBe(2)
  selectSession('Builder')
  await vi.advanceTimersByTimeAsync(50)
  expect(remotes.signals[1].aborted).toBe(true)
  await vi.advanceTimersByTimeAsync(60000)
  expect(remotes.calls).toBe(2)
  selectSession(null)
  await vi.advanceTimersByTimeAsync(50)
  expect(remotes.calls).toBe(3)
  render(null, container)
  expect(remotes.signals[2].aborted).toBe(true)
  await vi.advanceTimersByTimeAsync(60000)
  expect(remotes.calls).toBe(3)
})

it('keeps the last good remote list when a 200 has a bad body', async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  remotes.body = { remotes: [{ name: 'gpu', online: true, sessions: [{ id: 'r-1', title: 'Trainer', status: 'running', tool: 'claude' }] }] }
  mount()
  expect(await screen.findByRole('button', { name: /^Trainer/ })).toBeInTheDocument()
  remotes.body = new SyntaxError('Unexpected token')
  await vi.advanceTimersByTimeAsync(15000)
  await waitFor(() => expect(remotes.calls).toBe(2))
  expect(await screen.findByRole('alert')).toHaveTextContent('Remote sessions: Unexpected token')
  expect(screen.getByRole('button', { name: /^Trainer/ })).toBeInTheDocument()
})

it('shows New session only while mutations are on', async () => {
  mount()
  expect(screen.queryByRole('button', { name: 'New session' })).toBeNull()
  mutationsEnabledSignal.value = true
  expect(await screen.findByRole('button', { name: 'New session' })).toBeInTheDocument()
  mutationsEnabledSignal.value = false
  await waitFor(() => expect(screen.queryByRole('button', { name: 'New session' })).toBeNull())
})

it('creates a session in the group chosen in the picker and opens it', async () => {
  mutationsEnabledSignal.value = true
  groupExpandedSignal.value = { work: false }
  mount()
  fireEvent.click(screen.getByRole('button', { name: 'New session' }))
  const picker = await screen.findByTestId('create-session-group-picker')
  expect(picker.value).toBe('')
  expect([...picker.options].map(o => o.value)).toEqual(['', 'work', 'work/api', 'ops'])
  fireEvent.change(picker, { target: { value: 'work/api' } })
  fireEvent.input(screen.getByPlaceholderText('session-name'), { target: { value: 'fresh' } })
  fireEvent.input(screen.getByRole('combobox', { name: /working dir/i }), { target: { value: '/srv/fresh' } })
  fireEvent.click(screen.getByRole('button', { name: /Create session/ }))
  await waitFor(() => expect(posts).toHaveLength(1))
  expect(posts[0]).toMatchObject({ title: 'fresh', projectPath: '/srv/fresh', groupPath: 'work/api' })
  await waitFor(() => expect(selectedIdSignal.value).toBe('Fresh'))
  expect(await screen.findByTestId('chat')).toHaveTextContent('chat Fresh')
  expect(createSessionDialogSignal.value).toBeNull()
  expect(groupExpandedSignal.value.work).toBe(true)
})

it('sends no group for "(from folder)", as the desktop does', async () => {
  mutationsEnabledSignal.value = true
  mount()
  fireEvent.click(screen.getByRole('button', { name: 'New session' }))
  const picker = await screen.findByTestId('create-session-group-picker')
  expect(picker.selectedOptions[0].textContent).toBe('(from folder)')
  fireEvent.input(screen.getByPlaceholderText('session-name'), { target: { value: 'fresh' } })
  fireEvent.input(screen.getByRole('combobox', { name: /working dir/i }), { target: { value: '/srv/fresh' } })
  fireEvent.click(screen.getByRole('button', { name: /Create session/ }))
  await waitFor(() => expect(posts).toHaveLength(1))
  expect(posts[0]).not.toHaveProperty('groupPath')
})

it('does not open the new session when the dialog was closed while creating', async () => {
  mutationsEnabledSignal.value = true
  let release
  create.gate = new Promise(r => { release = r })
  mount()
  fireEvent.click(screen.getByRole('button', { name: 'New session' }))
  fireEvent.input(await screen.findByPlaceholderText('session-name'), { target: { value: 'fresh' } })
  fireEvent.input(screen.getByRole('combobox', { name: /working dir/i }), { target: { value: '/srv/fresh' } })
  fireEvent.click(screen.getByRole('button', { name: /Create session/ }))
  await waitFor(() => expect(posts).toHaveLength(1))
  createSessionDialogSignal.value = null
  fireEvent.click(row('Builder'))
  release()
  await new Promise(r => setTimeout(r, 20))
  expect(selectedIdSignal.value).toBe('Builder')
})

it('follows the new group\'s folder only while the folder was not typed, even after a list update', async () => {
  mutationsEnabledSignal.value = true
  sessionsSignal.value = [
    group('work'), session('Builder', 'work', { projectPath: '/srv/work' }),
    group('ops'), session('Box', 'ops', { projectPath: '/srv/ops' }),
  ]
  selectGroup('work')
  mount()
  fireEvent.click(screen.getByRole('button', { name: 'New session' }))
  const dir = await screen.findByRole('combobox', { name: /working dir/i })
  expect(dir.value).toBe('/srv/work')
  sessionsSignal.value = [
    group('work'), session('Builder', 'work', { projectPath: '/srv/work' }),
    session('Newer', 'work', { projectPath: '/srv/work2', createdAt: '2030-01-01T00:00:00Z' }),
    group('ops'), session('Box', 'ops', { projectPath: '/srv/ops' }),
  ]
  await new Promise(r => setTimeout(r, 0))
  fireEvent.change(screen.getByTestId('create-session-group-picker'), { target: { value: 'ops' } })
  await waitFor(() => expect(dir.value).toBe('/srv/ops'))
  fireEvent.input(dir, { target: { value: '/mine' } })
  fireEvent.change(screen.getByTestId('create-session-group-picker'), { target: { value: 'work' } })
  await new Promise(r => setTimeout(r, 0))
  expect(dir.value).toBe('/mine')
})

it('reads no remote session from a key with an empty remote name', () => {
  expect(parseRemoteSessionKey('remote::Builder')).toBeNull()
  expect(parseRemoteSessionKey('remote:gpu:r-1')).toEqual({ remoteName: 'gpu', sessionId: 'r-1' })
})

it('starts a group the picker does not offer on "(from folder)" and sends no group', async () => {
  mutationsEnabledSignal.value = true
  sessionsSignal.value = [session('Deep', 'team/api', {}, 1)]
  mount()
  createSessionDialogSignal.value = { groupPath: 'team', groupName: 'team', defaultPath: '', tool: '', modelId: '' }
  const picker = await screen.findByTestId('create-session-group-picker')
  expect([...picker.options].map(o => o.value)).not.toContain('team')
  expect(picker.value).toBe('')
  fireEvent.input(screen.getByPlaceholderText('session-name'), { target: { value: 'fresh' } })
  fireEvent.input(screen.getByRole('combobox', { name: /working dir/i }), { target: { value: '/srv/fresh' } })
  fireEvent.click(screen.getByRole('button', { name: /Create session/ }))
  await waitFor(() => expect(posts).toHaveLength(1))
  expect(posts[0]).not.toHaveProperty('groupPath')
})

it('starts the group picker on the selected group', async () => {
  mutationsEnabledSignal.value = true
  selectGroup('ops')
  mount()
  fireEvent.click(screen.getByRole('button', { name: 'New session' }))
  expect((await screen.findByTestId('create-session-group-picker')).value).toBe('ops')
})
