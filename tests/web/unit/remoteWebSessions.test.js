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
    expect(onCreated).toHaveBeenCalledWith('mac-99', 'ml/lift', 'macbook')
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
})
