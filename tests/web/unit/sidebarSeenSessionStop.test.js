import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render } from '@testing-library/preact'
import { html } from 'htm/preact'

vi.mock('../../../internal/web/static/app/api.js', () => ({
  apiFetch: vi.fn(),
  authHeaders: () => ({}),
}))

async function renderRow(session) {
  const state = await import('../../../internal/web/static/app/state.js')
  const uiState = await import('../../../internal/web/static/app/uiState.js')
  state.mutationsEnabledSignal.value = true
  state.sessionCostsSignal.value = {}
  state.selectedIdSignal.value = null
  uiState.sidebarFilterSignal.value = ''
  uiState.groupExpandedSignal.value = {}
  uiState.statusFiltersSignal.value = []
  uiState.showColsSignal.value = {}
  state.sessionsSignal.value = [
    { type: 'group', level: 0, group: { name: 'work', path: 'work', expanded: true } },
    {
      type: 'session', level: 1,
      session: { id: 's1', title: 'Worker', groupPath: 'work', projectPath: '/srv/w', tool: 'claude', ...session },
    },
  ]
  const { Sidebar } = await import('../../../internal/web/static/app/Sidebar.js')
  const { container } = render(html`<${Sidebar}/>`)
  const row = container.querySelector('[data-row-key="s:s1"]')
  return {
    stop: row.querySelector('[data-testid="session-stop-btn"]') !== null,
    start: row.querySelector('[data-testid="session-start-btn"]') !== null,
  }
}

describe('sidebar buttons on a seen session', () => {
  beforeEach(() => { document.body.innerHTML = '' })

  it('offers Stop, not Start, once a live session has been looked at', async () => {
    expect(await renderRow({ status: 'idle', substate: 'idle-at-empty-prompt' })).toEqual({ stop: true, start: false })
  })
  it('still offers Start on a stopped session', async () => {
    expect(await renderRow({ status: 'stopped' })).toEqual({ stop: false, start: true })
  })
})
