// A remote terminal WebSocket takes one of the remote host's few slots, so
// walking the sidebar's remote rows with j/k must only select them (PR #3804
// review). The remote terminal attaches when the Terminal tab shows (Enter or
// a click) and then outlives tab switches, as a local terminal does.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render } from '@testing-library/preact'
import { html } from 'htm/preact'

const xterm = vi.hoisted(() => ({ focus: 0 }))

const statePath = '../../../internal/web/static/app/state.js'
const uiStatePath = '../../../internal/web/static/app/uiState.js'

vi.mock('../../../internal/web/static/app/api.js', () => ({
  apiFetch: vi.fn(async () => ({})),
  authHeaders: () => ({}),
}))

// Only the terminal pane is real: it is the one that opens sockets.
vi.mock('../../../internal/web/static/app/paneRegistry.js', async () => {
  const { TerminalPane } = await import('../../../internal/web/static/app/panes/TerminalPane.js')
  return {
    WEB_CAPABILITIES: new Set(),
    PANES: {},
    tabStrip: () => [{ id: 'fleet', label: 'Fleet' }, { id: 'terminal', label: 'Terminal' }],
    resolvePane: (id) => ({ component: id === 'terminal' ? TerminalPane : () => null, props: {} }),
  }
})

// vitest.config aliases all three @xterm/* specifiers to one file, so this mock serves all.
vi.mock('@xterm/xterm', () => {
  class Terminal {
    constructor() {
      this.cols = 80; this.rows = 24
      // Any other xterm API the panel touches is a harmless no-op disposable.
      return new Proxy(this, { get: (t, k) => (k in t ? t[k] : () => ({ dispose() {} })) })
    }
    loadAddon() {} open() {} focus() { xterm.focus += 1 } write() {} onData() { return { dispose() {} } }
    onResize() { return { dispose() {} } } attachCustomKeyEventHandler() {}
    registerLinkProvider() { return { dispose() {} } }
    dispose() {}
    get parser() { return { registerOscHandler: () => ({ dispose() {} }) } }
    get options() { return {} } set options(_) {}
  }
  return { Terminal, FitAddon: class { fit() {} }, WebglAddon: class { onContextLoss() {} dispose() {} } }
})

const sockets = []
const socketsFor = (id) => sockets.filter(s => s.url.includes('/ws/remotes/macbook/sessions/' + id))
const remoteSockets = () => socketsFor('m-1')
const press = (key) => fireEvent.keyDown(document.body, { key })
const settle = () => new Promise(r => setTimeout(r, 100))

describe('Sidebar remote rows and the terminal WebSocket', () => {
  let originalFetch
  let originalWebSocket

  beforeEach(async () => {
    sockets.length = 0
    xterm.focus = 0
    originalWebSocket = globalThis.WebSocket
    globalThis.WebSocket = class {
      static OPEN = 1
      constructor(url) { this.url = url; this.readyState = 0; this.closed = false; this.listeners = {}; sockets.push(this) }
      addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn) }
      emit(type, event) { for (const fn of this.listeners[type] || []) fn(event) }
      send() {}
      close() { this.closed = true }
    }
    originalFetch = globalThis.fetch
    globalThis.fetch = vi.fn(async () => ({ ok: false, json: async () => null }))
    const state = await import(statePath)
    const uiState = await import(uiStatePath)
    state.sessionsSignal.value = []
    state.sessionCostsSignal.value = {}
    state.selectedIdSignal.value = null
    state.selectedGroupSignal.value = null
    state.mutationsEnabledSignal.value = true
    state.remoteControlEnabledSignal.value = true
    state.remoteFleetSignal.value = {
      remotes: [{ name: 'macbook', online: true, sessions: [
        { id: 'm-1', title: 'one', status: 'running' },
        { id: 'm-2', title: 'two', status: 'running' },
      ] }],
    }
    uiState.activeTabSignal.value = 'fleet'
    uiState.sidebarFilterSignal.value = ''
    uiState.statusFiltersSignal.value = []
    uiState.groupExpandedSignal.value = {}
    // Guarded so the file also runs against an app without the signal (revert check).
    if (uiState.remoteClosedSignal) uiState.remoteClosedSignal.value = {}
    if (uiState.remotePendingSignal) uiState.remotePendingSignal.value = null
    // Load the xterm mock up front so a missing socket is not a slow import.
    await import('@xterm/xterm')
  })

  afterEach(async () => {
    globalThis.fetch = originalFetch
    globalThis.WebSocket = originalWebSocket
    const state = await import(statePath)
    act(() => { state.selectedIdSignal.value = null })
  })

  async function renderShell() {
    const { AppShell } = await import('../../../internal/web/static/app/AppShell.js')
    return render(html`<${AppShell}/>`)
  }

  it('j onto a remote row opens no socket; Enter opens one that survives tab switches', async () => {
    const state = await import(statePath)
    const { activeTabSignal } = await import(uiStatePath)
    await renderShell()

    press('j')
    expect(state.selectedIdSignal.value).toBe('remote:macbook:m-1')
    await settle()
    expect(remoteSockets()).toHaveLength(0)

    press('Enter')
    expect(activeTabSignal.value).toBe('terminal')
    await vi.waitFor(() => expect(remoteSockets()).toHaveLength(1))

    act(() => { activeTabSignal.value = 'fleet' })
    await settle()
    act(() => { activeTabSignal.value = 'terminal' })
    await settle()
    expect(remoteSockets()).toHaveLength(1)
    expect(remoteSockets()[0].closed).toBe(false)
  })

  it('after one remote terminal, j to the next remote row opens nothing until Enter', async () => {
    const state = await import(statePath)
    const { activeTabSignal } = await import(uiStatePath)
    await renderShell()

    press('j')
    press('Enter')
    await vi.waitFor(() => expect(socketsFor('m-1')).toHaveLength(1))
    act(() => { activeTabSignal.value = 'fleet' })
    press('j')
    expect(state.selectedIdSignal.value).toBe('remote:macbook:m-2')
    await settle()
    expect(socketsFor('m-2')).toHaveLength(0)
    press('Enter')
    await vi.waitFor(() => expect(socketsFor('m-2')).toHaveLength(1))
    await settle()
    expect(socketsFor('m-2')).toHaveLength(1)
  })

  it('on the Terminal tab with a group selected, j onto a remote row stays pending until Enter', async () => {
    const state = await import(statePath)
    const { activeTabSignal } = await import(uiStatePath)
    state.sessionsSignal.value = [
      { type: 'group', level: 0, group: { name: 'work', path: 'work', expanded: false, order: 0 } },
      { type: 'session', session: { id: 's1', title: 'api', groupPath: 'work', tool: 'claude', status: 'running' } },
    ]
    const uiState = await import(uiStatePath)
    uiState.groupExpandedSignal.value = { work: false }
    state.selectedGroupSignal.value = 'work'
    activeTabSignal.value = 'terminal'
    await renderShell()

    // Selecting the remote row clears the group, which makes the terminal pane visible.
    press('j')
    expect(state.selectedIdSignal.value).toBe('remote:macbook:m-1')
    expect(state.selectedGroupSignal.value).toBe(null)
    await settle()
    expect(remoteSockets()).toHaveLength(0)
    expect(xterm.focus).toBe(0)

    press('Enter')
    await vi.waitFor(() => expect(remoteSockets()).toHaveLength(1))
  })

  it('Enter on a focused button runs the button, not the sidebar Enter shortcut', async () => {
    const state = await import(statePath)
    const { activeTabSignal } = await import(uiStatePath)
    state.sessionsSignal.value = [
      { type: 'group', level: 0, group: { name: 'work', path: 'work', expanded: true, order: 0 } },
      { type: 'session', session: { id: 's1', title: 'api', groupPath: 'work', tool: 'claude', status: 'running' } },
    ]
    localStorage.setItem('agentdeck.sessionView', 'chat')
    try {
      for (const id of ['remote:macbook:m-1', 's1']) {
        act(() => { state.selectedIdSignal.value = id; activeTabSignal.value = 'terminal' })
        const { container, unmount } = await renderShell()
        const [terminalView] = container.querySelectorAll('.session-view-toggle button')
        expect(terminalView.getAttribute('aria-pressed'), id).toBe('false')
        terminalView.focus()
        // jsdom has no default action for Enter on a button; a browser clicks it unless keydown was cancelled.
        if (fireEvent.keyDown(terminalView, { key: 'Enter' })) fireEvent.click(terminalView)
        expect(terminalView.getAttribute('aria-pressed'), id).toBe('true')
        unmount()
        localStorage.setItem('agentdeck.sessionView', 'chat')
      }
    } finally {
      localStorage.removeItem('agentdeck.sessionView')
    }
  })

  it('the Terminal tab button and a row click open a pending remote row', async () => {
    const state = await import(statePath)
    const { activeTabSignal } = await import(uiStatePath)
    const { container } = await renderShell()

    press('j')
    await settle()
    expect(remoteSockets()).toHaveLength(0)
    fireEvent.click([...container.querySelectorAll('.top-tab')].find(b => b.textContent.trim() === 'Terminal'))
    await vi.waitFor(() => expect(remoteSockets()).toHaveLength(1))

    act(() => { activeTabSignal.value = 'fleet' })
    press('j')
    expect(state.selectedIdSignal.value).toBe('remote:macbook:m-2')
    fireEvent.click(container.querySelector('[data-testid="sidebar-remote-session"][data-session-id="m-2"]'))
    await vi.waitFor(() => expect(socketsFor('m-2')).toHaveLength(1))
  })

  it('after j, Enter opens the selection even if a clicked button kept focus', async () => {
    const state = await import(statePath)
    const { activeTabSignal } = await import(uiStatePath)
    state.sessionsSignal.value = [
      { type: 'group', level: 0, group: { name: 'work', path: 'work', expanded: true, order: 0 } },
      { type: 'session', session: { id: 's1', title: 'api', groupPath: 'work', tool: 'claude', status: 'running' } },
    ]
    const { container } = await renderShell()
    // Chrome and Firefox on Linux and Windows focus a button on click.
    ;[...container.querySelectorAll('.top-tab')].find(b => b.textContent.trim().startsWith('Fleet')).focus()
    const pressFocused = (key) => {
      const t = document.activeElement
      if (fireEvent.keyDown(t, { key }) && key === 'Enter' && t.tagName === 'BUTTON') fireEvent.click(t)
    }

    pressFocused('j') // the group row
    pressFocused('j')
    expect(state.selectedIdSignal.value).toBe('s1')
    pressFocused('Enter')
    expect(activeTabSignal.value).toBe('terminal')
  })

  it('in Chat view a remote row attaches only once the Terminal view is chosen', async () => {
    const state = await import(statePath)
    const { activeTabSignal } = await import(uiStatePath)
    localStorage.setItem('agentdeck.sessionView', 'chat')
    try {
      activeTabSignal.value = 'terminal'
      const { container } = await renderShell()

      press('j')
      expect(state.selectedIdSignal.value).toBe('remote:macbook:m-1')
      // Enter opens the row, but Chat stays shown, so the hidden terminal stays detached.
      press('Enter')
      await settle()
      expect(container.querySelectorAll('.session-view-toggle button')[1].getAttribute('aria-pressed')).toBe('true')
      expect(socketsFor('m-1')).toHaveLength(0)

      // The Terminal view button opens the row j left pending.
      press('j')
      expect(state.selectedIdSignal.value).toBe('remote:macbook:m-2')
      fireEvent.click(container.querySelectorAll('.session-view-toggle button')[0])
      await vi.waitFor(() => expect(socketsFor('m-2')).toHaveLength(1))
      await settle()
      expect(socketsFor('m-2')).toHaveLength(1)
      expect(socketsFor('m-1')).toHaveLength(0)
    } finally {
      localStorage.removeItem('agentdeck.sessionView')
    }
  })

  it('a TerminalPanel mounted without visible (the phone layout) attaches a row j left pending', async () => {
    const state = await import(statePath)
    const uiState = await import(uiStatePath)
    const { TerminalPanel } = await import('../../../internal/web/static/app/TerminalPanel.js')
    // j on the desktop layout marked the row; then the layout switched to the phone.
    state.selectedIdSignal.value = 'remote:macbook:m-1'
    if (uiState.remotePendingSignal) uiState.remotePendingSignal.value = 'remote:macbook:m-1'
    render(html`<${TerminalPanel}/>`)
    await vi.waitFor(() => expect(remoteSockets()).toHaveLength(1))
  })

  it('j at the end of the list leaves an open remote session open and reconnectable', async () => {
    const state = await import(statePath)
    const uiState = await import(uiStatePath)
    const { findByRole } = await renderShell()

    press('j')
    press('j')
    press('Enter')
    await vi.waitFor(() => expect(socketsFor('m-2')).toHaveLength(1))
    press('j') // already the last row
    expect(state.selectedIdSignal.value).toBe('remote:macbook:m-2')
    expect(uiState.remotePendingSignal.value).toBe(null)
    await settle()
    expect(socketsFor('m-2')).toHaveLength(1)
    expect(socketsFor('m-2')[0].closed).toBe(false)

    // The remote closes the session; Reconnect must open a fresh socket.
    act(() => socketsFor('m-2')[0].emit('message', { data: JSON.stringify({ type: 'status', event: 'session_closed' }) }))
    fireEvent.click(await findByRole('button', { name: 'Reconnect' }))
    await vi.waitFor(() => expect(socketsFor('m-2')).toHaveLength(2))
    await settle()
    expect(socketsFor('m-2')).toHaveLength(2)
  })

  it('j onto a remote row clears the previous terminal banner', async () => {
    const { findByText, queryByText } = await renderShell()

    press('j')
    press('Enter')
    await vi.waitFor(() => expect(socketsFor('m-1')).toHaveLength(1))
    act(() => socketsFor('m-1')[0].emit('message', { data: JSON.stringify({ type: 'status', event: 'session_closed' }) }))
    await findByText('Remote terminal session disconnected.')

    press('j')
    await settle()
    expect(socketsFor('m-2')).toHaveLength(0)
    expect(queryByText('Remote terminal session disconnected.')).toBe(null)
  })

  it('still attaches a local row as soon as it is selected, as before', async () => {
    const state = await import(statePath)
    state.sessionsSignal.value = [
      { type: 'group', level: 0, group: { name: 'work', path: 'work', expanded: true, order: 0 } },
      { type: 'session', session: { id: 's1', title: 'api', groupPath: 'work', tool: 'claude', status: 'running' } },
    ]
    state.remoteFleetSignal.value = null
    await renderShell()

    press('j') // the group row
    press('j')
    expect(state.selectedIdSignal.value).toBe('s1')
    await vi.waitFor(() => expect(sockets.filter(s => s.url.includes('/ws/session/s1'))).toHaveLength(1))
  })
})
