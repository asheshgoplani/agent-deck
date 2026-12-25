import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, waitFor } from '@testing-library/preact'
import { html } from 'htm/preact'

const apiPath = '../../../internal/web/static/app/api.js'
const statePath = '../../../internal/web/static/app/state.js'
const uiStatePath = '../../../internal/web/static/app/uiState.js'

vi.mock('../../../internal/web/static/app/api.js', () => ({
  apiFetch: vi.fn(),
  authHeaders: () => ({}),
}))

vi.mock('@xterm/xterm', () => {
  class Terminal {
    constructor() {
      this.cols = 80
      this.rows = 24
      this.element = document.createElement('div')
      this._onData = null
      globalThis.__lastMockTerminal = this
      return new Proxy(this, { get: (t, k) => (k in t ? t[k] : () => ({ dispose() {} })) })
    }
    onData(fn) { this._onData = fn; return { dispose: () => { this._onData = null } } }
    loadAddon() {}
    open() {}
    focus() {}
    write() {}
    writeln() {}
    dispose() {}
    get parser() { return { registerOscHandler: () => ({ dispose() {} }) } }
    get options() { return {} }
    set options(_) {}
  }
  return {
    Terminal,
    FitAddon: class { fit() {} },
    WebglAddon: class { onContextLoss() {} dispose() {} },
  }
})

describe('Remote web sessions (FleetPane + CreateSessionDialog)', () => {
  let originalFetch

  beforeEach(async () => {
    originalFetch = globalThis.fetch
    const state = await import(statePath)
    const uiState = await import(uiStatePath)
    state.sessionsSignal.value = []
    state.sessionCostsSignal.value = {}
    state.selectedIdSignal.value = null
    state.selectedGroupSignal.value = null
    state.createSessionDialogSignal.value = null
    state.mutationsEnabledSignal.value = true
    state.remoteControlEnabledSignal.value = true
    state.pickerToolsSignal.value = []
    state.modelCatalogSignal.value = {}
    state.remoteFleetSignal.value = null
    uiState.activeTabSignal.value = 'fleet'
    const { apiFetch } = await import(apiPath)
    apiFetch.mockReset()
  })

  afterEach(() => {
    globalThis.fetch = originalFetch
  })

  it('opens an online remote session tile in terminal and keeps offline tiles non-clickable', async () => {
    const { apiFetch } = await import(apiPath)
    apiFetch.mockImplementation(async (method, path) => {
      if (path === '/api/remotes') {
        return {
          counts: { remotesOnline: 1, remotesOffline: 1, sessions: 2, running: 1, waiting: 0, idle: 1, error: 0, stopped: 0 },
          remotes: [
            { name: 'macbook', online: true, latencyMs: 24, sessions: [{ id: 's-1', title: 'dev', status: 'running', tool: 'antigravity' }] },
            { name: 'nas', online: false, stale: true, sessions: [{ id: 's-2', title: 'old', status: 'idle', tool: 'claude' }] },
          ],
        }
      }
      return {}
    })

    const { FleetPane } = await import('../../../internal/web/static/app/panes/FleetPane.js')
    const { selectedIdSignal, createSessionDialogSignal } = await import(statePath)
    const { activeTabSignal } = await import(uiStatePath)
    const { container } = render(html`<${FleetPane}/>`)

    await waitFor(() => expect(container.querySelector('[data-remote-name="macbook"]')).not.toBeNull())

    const onlineTile = container.querySelector('[data-remote-name="macbook"] [data-testid="fleet-remote-session-tile"]')
    expect(onlineTile.tagName).toBe('BUTTON')
    fireEvent.click(onlineTile)
    expect(selectedIdSignal.value).toBe('remote:macbook:s-1')
    expect(activeTabSignal.value).toBe('terminal')

    const offlineTile = container.querySelector('[data-remote-name="nas"] [data-testid="fleet-remote-session-tile"]')
    expect(offlineTile.tagName).toBe('DIV')

    const newBtn = container.querySelector('[data-remote-name="macbook"] [data-testid="fleet-remote-new-btn"]')
    expect(newBtn).not.toBeNull()
    fireEvent.click(newBtn)
    expect(createSessionDialogSignal.value?.remoteName).toBe('macbook')
  })

  it('creates a remote session with host catalog, account, group, and createDir', async () => {
    const { apiFetch } = await import(apiPath)
    apiFetch.mockImplementation(async (method, path) => {
      if (method === 'POST' && path === '/api/remotes/macbook/sessions') {
        return { sessionId: 'mac-99', remoteName: 'macbook' }
      }
      return {}
    })

    globalThis.fetch = vi.fn(async (url) => {
      if (url === '/api/remotes') {
        return { ok: true, json: async () => ({ remotes: [{ name: 'macbook', online: true, latencyMs: 12 }] }) }
      }
      if (url === '/api/remotes/macbook/catalog') {
        return {
          ok: true,
          json: async () => ({
            remoteName: 'macbook',
            defaultTool: 'antigravity',
            tools: [
              { name: 'antigravity', kind: 'agent', models: [] },
              { name: 'claude', kind: 'agent', models: ['claude-opus-4-6'] },
              { name: '', kind: 'shell', models: [] },
            ],
            accounts: ['personal', 'work'],
          }),
        }
      }
      return { ok: true, json: async () => ({}) }
    })

    const state = await import(statePath)
    state.createSessionDialogSignal.value = {
      groupPath: '', groupName: '', defaultPath: '', tool: '', modelId: '', remoteName: 'macbook',
    }
    const onCreated = vi.fn()
    const { CreateSessionDialog } = await import('../../../internal/web/static/app/CreateSessionDialog.js')
    const { container } = render(html`<${CreateSessionDialog} onCreated=${onCreated}/>`)

    await waitFor(() => expect(container.querySelector('[data-testid="create-session-account"]')).not.toBeNull())

    fireEvent.input(container.querySelector('input[placeholder="session-name"]'), { target: { value: 'lift-exp' } })
    fireEvent.input(container.querySelector('#create-session-path'), { target: { value: '/Users/me/dev/lift' } })
    fireEvent.input(container.querySelector('[data-testid="create-session-remote-group"]'), { target: { value: 'ml/lift' } })
    fireEvent.change(container.querySelector('[data-testid="create-session-account"]'), { target: { value: 'work' } })
    fireEvent.click(container.querySelector('[data-testid="create-session-remote-createdir"]'))

    const claudeBtn = [...container.querySelectorAll('.seg-btn')].find(b => b.textContent === 'claude')
    expect(claudeBtn).toBeDefined()
    fireEvent.click(claudeBtn)

    fireEvent.submit(container.querySelector('form'))

    await waitFor(() => expect(apiFetch).toHaveBeenCalledWith('POST', '/api/remotes/macbook/sessions', {
      title: 'lift-exp',
      tool: 'claude',
      projectPath: '/Users/me/dev/lift',
      groupPath: 'ml/lift',
      account: 'work',
      createDir: true,
    }))
    expect(onCreated).toHaveBeenCalledWith('mac-99', 'ml/lift', 'macbook', 'claude')
  })

  it('hydrates modelCatalogSignal and resets model, tool, and local group across host switches', async () => {
    const { apiFetch } = await import(apiPath)
    apiFetch.mockResolvedValue({ sessionId: 'loc-1' })

    globalThis.fetch = vi.fn(async (url) => {
      if (url === '/api/remotes/gpu/catalog') {
        return {
          ok: true,
          json: async () => ({
            remoteName: 'gpu',
            defaultTool: 'codex',
            tools: [
              { name: 'codex', kind: 'agent', models: ['o3'] },
              { name: 'remote-only-tool', kind: 'agent', models: [] },
            ],
            accounts: [],
          }),
        }
      }
      return { ok: true, json: async () => ({}) }
    })

    const state = await import(statePath)
    state.pickerToolsSignal.value = ['claude', 'shell']
    state.remoteFleetSignal.value = { remotes: [{ name: 'gpu', online: true, latencyMs: 5 }] }
    state.createSessionDialogSignal.value = {
      groupPath: 'work', groupName: 'work', defaultPath: '/srv/work', tool: 'claude', modelId: 'claude-opus-4-6', remoteName: '',
    }

    const { CreateSessionDialog } = await import('../../../internal/web/static/app/CreateSessionDialog.js')
    const { container } = render(html`<${CreateSessionDialog}/>`)

    // Settings hydration after dialog opens updates the model dropdown.
    state.modelCatalogSignal.value = {
      claude: { models: ['claude-opus-4-6', 'claude-sonnet-4-6'], reasoningEfforts: ['high'] },
    }
    await waitFor(() => expect(container.textContent).toContain('claude-sonnet-4-6'))

    // Switch to remote 'gpu': catalog auto-picks 'codex' and clears the Claude model.
    fireEvent.change(container.querySelector('[data-testid="create-session-host-picker"]'), { target: { value: 'gpu' } })
    await waitFor(() => expect(container.textContent).toContain('remote-only-tool'))
    fireEvent.input(container.querySelector('[data-testid="create-session-remote-group"]'), { target: { value: 'ml' } })
    const remoteOnlyBtn = [...container.querySelectorAll('.seg-btn')].find(b => b.textContent === 'remote-only-tool')
    fireEvent.click(remoteOnlyBtn)

    // Switch back to Local: reconciles tool to local picker, restores local group 'work' and path.
    fireEvent.change(container.querySelector('[data-testid="create-session-host-picker"]'), { target: { value: '' } })
    await waitFor(() => expect(container.querySelector('[data-testid="create-session-group"]')?.textContent).toBe('work'))
    fireEvent.input(container.querySelector('input[placeholder="session-name"]'), { target: { value: 'back-local' } })
    fireEvent.submit(container.querySelector('form'))

    await waitFor(() => expect(apiFetch).toHaveBeenCalledWith('POST', '/api/sessions', {
      title: 'back-local',
      tool: 'claude',
      projectPath: '/srv/work',
      groupPath: 'work',
    }))
  })

  it('lists online remote sessions in the Sidebar and opens them in Terminal on click', async () => {
    const state = await import(statePath)
    const { activeTabSignal } = await import(uiStatePath)
    state.remoteFleetSignal.value = {
      remotes: [
        { name: 'macbook', online: true, sessions: [{ id: 's-1', title: 'session-reorg', status: 'waiting', tool: 'antigravity', group: 'ml' }] },
        { name: 'nas', online: false, sessions: [{ id: 's-2', title: 'offline-job', status: 'idle', tool: 'claude' }] },
      ],
    }
    const { Sidebar } = await import('../../../internal/web/static/app/Sidebar.js')
    const { container } = render(html`<${Sidebar}/>`)

    const row = container.querySelector('[data-testid="sidebar-remote-session"][data-session-id="s-1"]')
    expect(row).not.toBeNull()
    expect(row.textContent).toContain('session-reorg')
    expect(container.querySelector('[data-testid="sidebar-remote-session"][data-session-id="s-2"]')).toBeNull()

    fireEvent.click(row)
    expect(state.selectedIdSignal.value).toBe('remote:macbook:s-1')
    expect(activeTabSignal.value).toBe('terminal')

    const delBtn = container.querySelector('[data-testid="remote-session-delete-btn"]')
    expect(delBtn).not.toBeNull()
    fireEvent.click(delBtn)
    expect(state.confirmDialogSignal.value?.title).toBe('Delete remote session?')
  })

  it('halts auto-reconnect on remote session_closed and shows the Reconnect banner', async () => {
    const sockets = []
    class FakeWS {
      static OPEN = 1
      constructor(url) {
        this.url = url
        this.readyState = FakeWS.OPEN
        this.listeners = {}
        sockets.push(this)
      }
      addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn) }
      send() {}
      close() { this.readyState = 3 }
      emit(type, ev = {}) { for (const fn of this.listeners[type] || []) fn(ev) }
    }
    const origWS = globalThis.WebSocket
    globalThis.WebSocket = FakeWS
    try {
      const state = await import(statePath)
      state.selectedIdSignal.value = 'remote:macbook:s-stopped'
      const { TerminalPanel } = await import('../../../internal/web/static/app/TerminalPanel.js')
      const { container, unmount } = render(html`<${TerminalPanel}/>`)
      try {
        await waitFor(() => expect(sockets.length).toBe(1))
        expect(sockets[0].url).toContain('/ws/remotes/macbook/sessions/s-stopped')
        sockets[0].emit('open')
        sockets[0].emit('message', { data: JSON.stringify({ type: 'status', event: 'session_closed' }) })
        sockets[0].emit('close')

        await waitFor(() => expect(container.querySelector('[role="alert"]')).not.toBeNull())
        const reconnectBtn = [...container.querySelectorAll('button')].find(b => b.textContent === 'Reconnect')
        expect(reconnectBtn).toBeDefined()

        // Wait past the 350ms reconnect backoff and confirm no reconnect loop started.
        await new Promise(r => setTimeout(r, 450))
        expect(sockets.length).toBe(1)

        // Start/Restart action (noteSessionStarted) automatically reattaches a halted remote terminal.
        const { noteSessionStarted } = await import('../../../internal/web/static/app/terminalReconnect.js')
        noteSessionStarted('remote:macbook:s-stopped')
        await waitFor(() => expect(sockets.length).toBe(2))
        // Start/Restart notification arriving BEFORE session_closed still rebuilds once closed.
        sockets[1].emit('open')
        noteSessionStarted('remote:macbook:s-stopped')
        sockets[1].emit('message', { data: JSON.stringify({ type: 'status', event: 'session_closed' }) })
        sockets[1].emit('close')
        await waitFor(() => expect(sockets.length).toBe(3))

        // Session ending without a pending restart halts with the Reconnect banner.
        sockets[2].emit('open')
        sockets[2].emit('message', { data: JSON.stringify({ type: 'status', event: 'session_closed' }) })
        sockets[2].emit('close')
        await waitFor(() => expect(container.querySelector('[role="alert"]')).not.toBeNull())

        // Explicit Reconnect click also opens a fresh WebSocket.
        const reconnectBtn2 = [...container.querySelectorAll('button')].find(b => b.textContent === 'Reconnect')
        fireEvent.click(reconnectBtn2)
        await waitFor(() => expect(sockets.length).toBe(4))
      } finally {
        unmount()
      }
    } finally {
      globalThis.WebSocket = origWS
    }
  })

  it('prevents stale /api/remotes polls from resurrecting a deleted remote session and updates counts', async () => {
    const state = await import(statePath)
    const beforeVer = state.remoteFleetVersion()
    const stalePayload = {
      counts: { remotesOnline: 1, remotesOffline: 0, sessions: 2, running: 1, waiting: 0, idle: 1, error: 0, stopped: 0 },
      remotes: [{ name: 'macbook', online: true, sessions: [
        { id: 's-del-1', title: 'gone', status: 'running' },
        { id: 's-keep-2', title: 'keep', status: 'idle' },
      ] }],
    }
    state.applyRemoteFleetSnapshot(stalePayload, beforeVer)
    expect(state.remoteFleetSignal.value.remotes[0].sessions.map(s => s.id)).toEqual(['s-del-1', 's-keep-2'])

    // Delete completes while an earlier GET (with beforeVer) is still in flight; counts update too.
    state.noteRemoteSessionDeleted('macbook', 's-del-1')
    expect(state.remoteFleetSignal.value.remotes[0].sessions.map(s => s.id)).toEqual(['s-keep-2'])
    expect(state.remoteFleetSignal.value.counts).toMatchObject({ sessions: 1, running: 0, idle: 1 })

    // Older in-flight response is dropped.
    expect(state.applyRemoteFleetSnapshot(stalePayload, beforeVer)).toBeNull()
    expect(state.remoteFleetSignal.value.remotes[0].sessions.map(s => s.id)).toEqual(['s-keep-2'])

    // Even a newer poll that still reflects a briefly stale server cache omits s-del-1 and recomputes counts.
    const nextVer = state.remoteFleetVersion()
    const applied = state.applyRemoteFleetSnapshot(stalePayload, nextVer)
    expect(applied.remotes[0].sessions.map(s => s.id)).toEqual(['s-keep-2'])
    expect(applied.counts).toMatchObject({ sessions: 1, running: 0, idle: 1 })

    // An out-of-order response from a second poller after one clean response still cannot resurrect s-del-1.
    const freshPayload = {
      counts: { remotesOnline: 1, remotesOffline: 0, sessions: 1, running: 0, waiting: 0, idle: 1, error: 0, stopped: 0 },
      remotes: [{ name: 'macbook', online: true, sessions: [{ id: 's-keep-2', title: 'keep', status: 'idle' }] }],
    }
    expect(state.applyRemoteFleetSnapshot(freshPayload, nextVer).remotes[0].sessions.map(s => s.id)).toEqual(['s-keep-2'])
    const outOfOrder = state.applyRemoteFleetSnapshot(stalePayload, nextVer)
    expect(outOfOrder.remotes[0].sessions.map(s => s.id)).toEqual(['s-keep-2'])
    expect(outOfOrder.counts).toMatchObject({ sessions: 1, running: 0, idle: 1 })
  })

  it('chunks large pastes for remote terminals only, leaves local pastes in one frame, and blocks /ws/remotes/ when off', async () => {
    const sockets = []
    class FakeWS {
      static OPEN = 1
      constructor(url) {
        this.url = url
        this.readyState = FakeWS.OPEN
        this.listeners = {}
        this.sent = []
        sockets.push(this)
      }
      addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn) }
      send(frame) { this.sent.push(JSON.parse(frame)) }
      close() { this.readyState = 3 }
      emit(type, ev = {}) { for (const fn of this.listeners[type] || []) fn(ev) }
    }
    const origWS = globalThis.WebSocket
    globalThis.WebSocket = FakeWS
    try {
      const state = await import(statePath)
      const bigPaste = 'x'.repeat(25000)

      // Local terminal sends large pastes in a single frame unchanged.
      state.remoteControlEnabledSignal.value = false
      state.selectedIdSignal.value = 'local-paste'
      const { TerminalPanel } = await import('../../../internal/web/static/app/TerminalPanel.js')
      const localView = render(html`<${TerminalPanel}/>`)
      try {
        await waitFor(() => expect(sockets.length).toBe(1))
        expect(sockets[0].url).toContain('/ws/session/local-paste')
        sockets[0].emit('open')
        sockets[0].emit('message', { data: JSON.stringify({ type: 'status', event: 'connected', readOnly: false }) })
        sockets[0].emit('message', { data: JSON.stringify({ type: 'status', event: 'terminal_attached' }) })
        globalThis.__lastMockTerminal._onData(bigPaste)
        const localInputs = sockets[0].sent.filter(m => m.type === 'input')
        expect(localInputs.length).toBe(1)
        expect(localInputs[0].data).toBe(bigPaste)
      } finally {
        localView.unmount()
      }

      // Remote terminal with remote_control off does not dial /ws/remotes/.
      state.remoteControlEnabledSignal.value = false
      state.selectedIdSignal.value = 'remote:macbook:s-paste'
      const remoteView = render(html`<${TerminalPanel}/>`)
      try {
        await waitFor(() => expect(remoteView.container.textContent).toContain('Remote terminal control is off'))
        expect(sockets.length).toBe(1)

        // Enabling remoteControl opens the remote socket and chunks large pastes below 64 KiB.
        state.remoteControlEnabledSignal.value = true
        await waitFor(() => expect(sockets.length).toBe(2))
        sockets[1].emit('open')
        sockets[1].emit('message', { data: JSON.stringify({ type: 'status', event: 'connected', readOnly: false }) })
        sockets[1].emit('message', { data: JSON.stringify({ type: 'status', event: 'terminal_attached' }) })

        globalThis.__lastMockTerminal._onData(bigPaste)
        const inputFrames = sockets[1].sent.filter(m => m.type === 'input')
        expect(inputFrames.length).toBeGreaterThanOrEqual(4)
        expect(inputFrames.map(m => m.data).join('')).toBe(bigPaste)
        for (const f of inputFrames) {
          expect(JSON.stringify(f).length).toBeLessThan(64 * 1024)
        }
      } finally {
        remoteView.unmount()
      }
    } finally {
      globalThis.WebSocket = origWS
    }
  })

  it('hides unsupported overrides for legacy remotes and uses own-property catalog lookup for prototype-named remotes', async () => {
    const { apiFetch } = await import(apiPath)
    apiFetch.mockResolvedValue({ sessionId: 'leg-1', remoteName: 'constructor' })

    const fetched = []
    globalThis.fetch = vi.fn(async (url) => {
      fetched.push(url)
      if (url === '/api/remotes/constructor/catalog') {
        return {
          ok: true,
          json: async () => ({
            remoteName: 'constructor',
            legacy: true,
            tools: [{ name: '' }],
            accounts: [],
          }),
        }
      }
      return { ok: true, json: async () => ({}) }
    })

    const state = await import(statePath)
    state.pickerToolsSignal.value = ['claude', 'kimi']
    state.modelCatalogSignal.value = {
      claude: { models: ['claude-opus-4-6'], reasoningEfforts: ['high'] },
    }
    state.remoteFleetSignal.value = { remotes: [{ name: 'constructor', online: true, latencyMs: 8 }] }
    state.createSessionDialogSignal.value = {
      groupPath: '', groupName: '', defaultPath: '', tool: 'claude', modelId: 'claude-opus-4-6', remoteName: 'constructor',
    }

    const { CreateSessionDialog } = await import('../../../internal/web/static/app/CreateSessionDialog.js')
    const { container } = render(html`<${CreateSessionDialog}/>`)

    await waitFor(() => expect(fetched).toContain('/api/remotes/constructor/catalog'))
    await waitFor(() => expect(container.textContent).not.toContain('claude-opus-4-6'))

    // Even when picking kimi on a legacy remote, permission mode selector stays hidden.
    const kimiBtn = [...container.querySelectorAll('.seg-btn')].find(b => b.textContent === 'kimi')
    fireEvent.click(kimiBtn)
    expect(container.querySelector('#create-session-kimi-permission')).toBeNull()

    fireEvent.input(container.querySelector('input[placeholder="session-name"]'), { target: { value: 'old-box' } })
    fireEvent.input(container.querySelector('#create-session-path'), { target: { value: '/tmp/old' } })
    fireEvent.submit(container.querySelector('form'))

    await waitFor(() => expect(apiFetch).toHaveBeenCalledWith('POST', '/api/remotes/constructor/sessions', {
      title: 'old-box',
      tool: 'kimi',
      projectPath: '/tmp/old',
    }))
  })

  it('preserves selected local group path across remote host switches', async () => {
    const { apiFetch } = await import(apiPath)
    apiFetch.mockResolvedValue({ sessionId: 'loc-ops' })
    globalThis.fetch = vi.fn(async () => ({ ok: true, json: async () => ({ tools: [{ name: 'claude', kind: 'agent' }], accounts: [] }) }))

    const state = await import(statePath)
    state.sessionsSignal.value = [
      { type: 'group', level: 0, group: { name: 'work', path: 'work', expanded: true, sessionCount: 1 } },
      { type: 'session', level: 1, session: { id: 'b1', title: 'b1', groupPath: 'work', projectPath: '/srv/work', status: 'idle', tool: 'claude' } },
      { type: 'group', level: 0, group: { name: 'ops', path: 'ops', expanded: true, sessionCount: 1 } },
      { type: 'session', level: 1, session: { id: 'o1', title: 'o1', groupPath: 'ops', projectPath: '/srv/ops', status: 'idle', tool: 'claude' } },
    ]
    state.pickerToolsSignal.value = ['claude']
    state.remoteFleetSignal.value = { remotes: [{ name: 'gpu', online: true, latencyMs: 5 }] }
    state.createSessionDialogSignal.value = {
      groupPath: 'work', groupName: 'work', defaultPath: '/srv/work', tool: 'claude', modelId: '', remoteName: '',
    }

    const { CreateSessionDialog } = await import('../../../internal/web/static/app/CreateSessionDialog.js')
    const { container } = render(html`<${CreateSessionDialog} groupPicker=${true}/>`)

    // Switch local group to ops -> path updates to /srv/ops.
    fireEvent.change(container.querySelector('[data-testid="create-session-group-picker"]'), { target: { value: 'ops' } })
    await waitFor(() => expect(container.querySelector('#create-session-path').value).toBe('/srv/ops'))

    // Switch to remote, then back to Local -> must restore ops AND /srv/ops (not /srv/work).
    fireEvent.change(container.querySelector('[data-testid="create-session-host-picker"]'), { target: { value: 'gpu' } })
    await waitFor(() => expect(container.querySelector('#create-session-path').value).toBe(''))
    fireEvent.change(container.querySelector('[data-testid="create-session-host-picker"]'), { target: { value: '' } })
    await waitFor(() => expect(container.querySelector('#create-session-path').value).toBe('/srv/ops'))
    expect(container.querySelector('[data-testid="create-session-group-picker"]').value).toBe('ops')

    // Choosing "(from folder)" clears the auto path; switching to remote and back preserves the empty path.
    fireEvent.change(container.querySelector('[data-testid="create-session-group-picker"]'), { target: { value: '' } })
    await waitFor(() => expect(container.querySelector('#create-session-path').value).toBe(''))
    fireEvent.change(container.querySelector('[data-testid="create-session-host-picker"]'), { target: { value: 'gpu' } })
    fireEvent.change(container.querySelector('[data-testid="create-session-host-picker"]'), { target: { value: '' } })
    await waitFor(() => expect(container.querySelector('[data-testid="create-session-group-picker"]').value).toBe(''))
    expect(container.querySelector('#create-session-path').value).toBe('')
  })

  it('keeps remote UI read-only and hidden when remoteControlEnabledSignal is false', async () => {
    const { apiFetch } = await import(apiPath)
    const state = await import(statePath)
    state.remoteControlEnabledSignal.value = false
    const fleetBody = {
      counts: { remotesOnline: 1, remotesOffline: 0, sessions: 1, running: 1, waiting: 0, idle: 0, error: 0, stopped: 0 },
      remotes: [{ name: 'macbook', online: true, latencyMs: 12, sessions: [{ id: 's-1', title: 'dev', status: 'running', tool: 'claude' }] }],
    }
    state.remoteFleetSignal.value = fleetBody
    apiFetch.mockImplementation(async (_m, path) => (path === '/api/remotes' ? fleetBody : {}))
    globalThis.fetch = vi.fn(async () => ({ ok: true, json: async () => ({}) }))

    const { FleetPane } = await import('../../../internal/web/static/app/panes/FleetPane.js')
    const fleet = render(html`<${FleetPane}/>`)
    await waitFor(() => expect(fleet.container.querySelector('[data-remote-name="macbook"]')).not.toBeNull())
    const tile = fleet.container.querySelector('[data-remote-name="macbook"] [data-testid="fleet-remote-session-tile"]')
    expect(tile.tagName).toBe('DIV')
    expect(fleet.container.querySelector('[data-testid="fleet-remote-new-btn"]')).toBeNull()
    fleet.unmount()

    const { Sidebar } = await import('../../../internal/web/static/app/Sidebar.js')
    const sidebar = render(html`<${Sidebar}/>`)
    expect(sidebar.container.querySelector('[data-testid="sidebar-remote-session"]')).toBeNull()
    sidebar.unmount()

    const { EmptyStateDashboard } = await import('../../../internal/web/static/app/EmptyStateDashboard.js')
    const empty = render(html`<${EmptyStateDashboard}/>`)
    expect(empty.container.textContent).toContain('Your deck is empty')
    empty.unmount()

    state.createSessionDialogSignal.value = { groupPath: '', groupName: '', defaultPath: '', tool: 'claude', modelId: '' }
    const { CreateSessionDialog } = await import('../../../internal/web/static/app/CreateSessionDialog.js')
    const dlg = render(html`<${CreateSessionDialog}/>`)
    expect(dlg.container.querySelector('[data-testid="create-session-host-picker"]')).toBeNull()
    expect(globalThis.fetch).not.toHaveBeenCalledWith('/api/remotes', expect.anything())
    dlg.unmount()
  })
})
