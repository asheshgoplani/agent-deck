// Each remote card on the Fleet pane names the agent-deck version that remote
// runs, and marks it calmly when it is behind (CONTRACT.md "Outdated rule").
import { describe, expect, it, vi } from 'vitest'
import { render } from 'preact'
import { waitFor } from '@testing-library/preact'
import { html } from 'htm/preact'

vi.mock('../../../internal/web/static/app/api.js', () => ({
  authHeaders: () => ({}),
  apiFetch: vi.fn(async (method, path) => {
    if (path === '/api/remotes') {
      return {
        counts: { remotesOnline: 4, remotesOffline: 0, sessions: 0, running: 0, waiting: 0, idle: 0, error: 0, stopped: 0 },
        remotes: [
          { name: 'new', online: true, version: '1.16.41', sessions: [] },
          { name: 'old', online: true, version: '1.16.39', outdated: true, sessions: [] },
          { name: 'devbox', online: true, version: 'dev', sessions: [] },
          { name: 'legacy', online: true, sessions: [] },
        ],
      }
    }
    return {}
  }),
}))

describe('Fleet pane remote versions', () => {
  it('shows each version and marks only the older one', async () => {
    const { sessionsSignal, sessionCostsSignal, settingsSignal } = await import('../../../internal/web/static/app/state.js')
    sessionCostsSignal.value = {}
    sessionsSignal.value = []
    settingsSignal.value = { version: '1.16.41' }
    const { FleetPane } = await import('../../../internal/web/static/app/panes/FleetPane.js')
    const c = document.createElement('div')
    document.body.appendChild(c)
    render(html`<${FleetPane}/>`, c)
    const card = name => c.querySelector(`[data-testid="fleet-remote-card"][data-remote-name="${name}"]`)
    await waitFor(() => expect(card('new')).not.toBeNull())
    const ver = name => card(name).querySelector('[data-testid="fleet-remote-version"]')
    const mark = name => card(name).querySelector('[data-testid="fleet-remote-outdated"]')

    expect(ver('new').textContent.trim()).toBe('v1.16.41')
    expect(mark('new')).toBeNull()
    expect(ver('old').textContent.trim()).toBe('v1.16.39')
    expect(mark('old').textContent.trim()).toBe('update available: 1.16.41')
    expect(ver('devbox').textContent.trim()).toBe('dev')
    expect(mark('devbox')).toBeNull()
    expect(ver('legacy')).toBeNull()
    expect(mark('legacy')).toBeNull()
  })
})
