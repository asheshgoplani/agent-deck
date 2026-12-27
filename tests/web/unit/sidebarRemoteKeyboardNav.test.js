// Keyboard navigation over the Sidebar's remote session rows (follow-up to
// PR #3739). j/k and the arrows walk the rows the sidebar renders, local and
// remote alike, and Enter opens the selected remote row in Terminal.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render } from '@testing-library/preact'
import { html } from 'htm/preact'

const statePath = '../../../internal/web/static/app/state.js'
const uiStatePath = '../../../internal/web/static/app/uiState.js'

vi.mock('../../../internal/web/static/app/api.js', () => ({
  apiFetch: vi.fn(async () => ({})),
  authHeaders: () => ({}),
}))

// The panes are not under test; a stub keeps the terminal from opening sockets.
vi.mock('../../../internal/web/static/app/paneRegistry.js', () => ({
  WEB_CAPABILITIES: new Set(),
  PANES: {},
  tabStrip: () => [],
  resolvePane: () => ({ component: () => null, props: {} }),
}))

const LOCAL_MENU = [
  { type: 'group', level: 0, group: { name: 'work', path: 'work', expanded: true, order: 0 } },
  { type: 'session', session: { id: 's1', title: 'api', groupPath: 'work', tool: 'claude', status: 'running' } },
]

const press = (key, init = {}) => fireEvent.keyDown(document.body, { key, ...init })

// Where j lands, pressed until the selection stops moving.
async function walkDown() {
  const state = await import(statePath)
  const seen = []
  for (let i = 0; i < 20; i++) {
    press('j')
    const cur = state.selectedGroupSignal.value ? `g:${state.selectedGroupSignal.value}` : state.selectedIdSignal.value
    if (seen[seen.length - 1] === cur) break
    seen.push(cur)
  }
  return seen
}

describe('Sidebar remote rows in keyboard navigation', () => {
  let originalFetch

  beforeEach(async () => {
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
    state.remoteFleetSignal.value = null
    uiState.activeTabSignal.value = 'fleet'
    uiState.sidebarFilterSignal.value = ''
    uiState.statusFiltersSignal.value = []
    uiState.groupExpandedSignal.value = {}
    // Guarded so the file also runs against an app without the signal (revert check).
    if (uiState.remoteClosedSignal) uiState.remoteClosedSignal.value = {}
    if (uiState.remotePendingSignal) uiState.remotePendingSignal.value = null
  })

  afterEach(() => {
    globalThis.fetch = originalFetch
  })

  async function renderShell() {
    const { AppShell } = await import('../../../internal/web/static/app/AppShell.js')
    return render(html`<${AppShell}/>`)
  }

  it('moves j/k and the arrows through remote rows when there are no local rows', async () => {
    const state = await import(statePath)
    const { activeTabSignal } = await import(uiStatePath)
    state.remoteFleetSignal.value = {
      remotes: [{ name: 'macbook', online: true, sessions: [
        { id: 'm-1', title: 'one', status: 'running' },
        { id: 'm-2', title: 'two', status: 'idle' },
      ] }],
    }
    await renderShell()

    press('j')
    expect(state.selectedIdSignal.value).toBe('remote:macbook:m-1')
    press('ArrowDown')
    expect(state.selectedIdSignal.value).toBe('remote:macbook:m-2')
    press('j')
    expect(state.selectedIdSignal.value).toBe('remote:macbook:m-2')
    press('k')
    expect(state.selectedIdSignal.value).toBe('remote:macbook:m-1')
    press('ArrowUp')
    expect(state.selectedIdSignal.value).toBe('remote:macbook:m-1')
    // Moving only selects; Enter is what opens.
    expect(activeTabSignal.value).toBe('fleet')
  })

  it('walks from local rows into remote rows in render order and back', async () => {
    const state = await import(statePath)
    state.sessionsSignal.value = LOCAL_MENU
    state.remoteFleetSignal.value = {
      remotes: [{ name: 'macbook', online: true, sessions: [{ id: 'm-1', title: 'one', status: 'running' }] }],
    }
    await renderShell()

    expect(await walkDown()).toEqual(['g:work', 's1', 'remote:macbook:m-1'])
    press('k')
    expect(state.selectedIdSignal.value).toBe('s1')
  })

  it('opens the selected remote row in Terminal on Enter', async () => {
    const state = await import(statePath)
    const { activeTabSignal } = await import(uiStatePath)
    state.remoteFleetSignal.value = {
      remotes: [{ name: 'macbook', online: true, sessions: [{ id: 'm-1', title: 'one', status: 'running' }] }],
    }
    await renderShell()

    press('j')
    press('Enter')
    expect(state.selectedIdSignal.value).toBe('remote:macbook:m-1')
    expect(activeTabSignal.value).toBe('terminal')
  })

  it('does not open a remote row whose host is offline or stale', async () => {
    const state = await import(statePath)
    const { activeTabSignal } = await import(uiStatePath)
    state.remoteFleetSignal.value = {
      remotes: [
        { name: 'nas', online: false, sessions: [{ id: 'n-1', title: 'off', status: 'idle' }] },
        { name: 'pi', online: true, stale: true, sessions: [{ id: 'p-1', title: 'old', status: 'idle' }] },
      ],
    }
    await renderShell()

    for (const key of ['remote:nas:n-1', 'remote:pi:p-1']) {
      state.selectedIdSignal.value = key
      press('Enter')
      expect(activeTabSignal.value).toBe('fleet')
    }
  })

  it('skips exactly the remote rows the sidebar does not render', async () => {
    const state = await import(statePath)
    const uiState = await import(uiStatePath)
    state.remoteFleetSignal.value = {
      remotes: [
        { name: 'macbook', online: true, sessions: [
          { id: 'm-run', title: 'build', status: 'running' },
          { id: 'm-idle', title: 'notes', status: 'idle' },
          { id: 'm-arch', title: 'build-old', status: 'running', archived: true },
        ] },
        { name: 'nas', online: false, sessions: [{ id: 'n-1', title: 'build', status: 'running' }] },
        { name: 'pi', online: true, stale: true, sessions: [{ id: 'p-1', title: 'build', status: 'running' }] },
        { name: 'shut', online: true, sessions: [{ id: 'c-1', title: 'build', status: 'running' }] },
      ],
    }
    const { container } = await renderShell()
    const rendered = () => [...container.querySelectorAll('[data-testid="sidebar-remote-session"]')]
      .map(el => `remote:${el.dataset.remoteName}:${el.dataset.sessionId}`)

    // A collapsed remote section hides its rows.
    fireEvent.click(container.querySelector('[data-testid="sidebar-remote-head-shut"]'))
    expect(rendered()).toEqual(['remote:macbook:m-run', 'remote:macbook:m-idle'])
    expect(await walkDown()).toEqual(rendered())

    // A status chip hides rows outside its bucket.
    await act(() => {
      state.selectedIdSignal.value = null
      uiState.statusFiltersSignal.value = ['running']
    })
    expect(rendered()).toEqual(['remote:macbook:m-run'])
    expect(await walkDown()).toEqual(rendered())

    // A text filter narrows the rows and forces collapsed sections open.
    await act(() => {
      state.selectedIdSignal.value = null
      uiState.statusFiltersSignal.value = []
      uiState.sidebarFilterSignal.value = 'build'
    })
    expect(rendered()).toEqual(['remote:macbook:m-run', 'remote:shut:c-1'])
    expect(await walkDown()).toEqual(rendered())
  })

  it('keeps a remote row selected when its section collapses, and Enter still opens it', async () => {
    const state = await import(statePath)
    const { activeTabSignal } = await import(uiStatePath)
    state.remoteFleetSignal.value = {
      remotes: [{ name: 'shut', online: true, sessions: [{ id: 'c-1', title: 'build', status: 'running' }] }],
    }
    const { container } = await renderShell()

    press('j')
    expect(state.selectedIdSignal.value).toBe('remote:shut:c-1')
    fireEvent.click(container.querySelector('[data-testid="sidebar-remote-head-shut"]'))
    expect(container.querySelectorAll('[data-testid="sidebar-remote-session"]')).toHaveLength(0)
    expect(state.selectedIdSignal.value).toBe('remote:shut:c-1')
    press('Enter')
    expect(activeTabSignal.value).toBe('terminal')
    expect(state.selectedIdSignal.value).toBe('remote:shut:c-1')
  })

  it('leaves local-only navigation and Enter unchanged', async () => {
    const state = await import(statePath)
    const { activeTabSignal } = await import(uiStatePath)
    state.sessionsSignal.value = LOCAL_MENU
    // Remote control off: the fleet is ignored even when a snapshot is present.
    state.remoteControlEnabledSignal.value = false
    state.remoteFleetSignal.value = {
      remotes: [{ name: 'macbook', online: true, sessions: [{ id: 'm-1', title: 'one', status: 'running' }] }],
    }
    await renderShell()

    expect(await walkDown()).toEqual(['g:work', 's1'])
    press('Enter')
    expect(activeTabSignal.value).toBe('terminal')
    expect(state.selectedIdSignal.value).toBe('s1')
  })
})
