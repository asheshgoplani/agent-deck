// A Fleet group card lists at most six session tiles. When a group holds
// more, the card must say how many are hidden ("+N more") and let the viewer
// expand it to see them all, instead of silently dropping the rest (QA-4).
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render } from 'preact'
import { html } from 'htm/preact'

const stateModulePath = '../../../internal/web/static/app/state.js'
const paneModulePath = '../../../internal/web/static/app/panes/FleetPane.js'

function mount(vnode) {
  const container = document.createElement('div')
  document.body.appendChild(container)
  render(vnode, container)
  return container
}

const tick = (ms = 0) => new Promise(r => setTimeout(r, ms))

const sess = (id, group = 'work') => ({
  type: 'session',
  session: { id, title: id, groupPath: group, tool: 'claude', status: 'idle' },
})

const group = (path, order) => ({
  type: 'group', level: 0, group: { name: path, path, expanded: true, order },
})

async function mountFleet(rows) {
  const { sessionsSignal, sessionCostsSignal } = await import(stateModulePath)
  sessionCostsSignal.value = {}
  sessionsSignal.value = rows
  const { FleetPane } = await import(paneModulePath)
  const c = mount(html`<${FleetPane}/>`)
  await tick()
  return c
}

const card = (c, name) => c.querySelector(`[data-testid="fleet-group-card"][data-group-name="${name}"]`)
const tiles = (el) => el.querySelectorAll('[data-testid="fleet-session-tile"]')

describe('Fleet group card overflow', () => {
  beforeEach(() => {
    localStorage.clear()
    vi.resetModules()
    document.body.innerHTML = ''
  })

  it('shows a "+N more" control for hidden sessions and expands to show them all', async () => {
    const ids = Array.from({ length: 9 }, (_, i) => `s${i + 1}`)
    const c = await mountFleet([group('work', 0), ...ids.map(id => sess(id))])
    const work = card(c, 'WORK')
    expect(tiles(work).length).toBe(6)

    const more = work.querySelector('[data-testid="fleet-group-more"]')
    expect(more).not.toBeNull()
    expect(more.textContent.trim()).toBe('+3 more')
    expect(more.getAttribute('aria-expanded')).toBe('false')

    more.click()
    await tick()
    expect([...tiles(work)].map(t => t.dataset.sessionId)).toEqual(ids)
    const less = work.querySelector('[data-testid="fleet-group-more"]')
    expect(less.textContent.trim()).toBe('Show fewer')
    expect(less.getAttribute('aria-expanded')).toBe('true')

    less.click()
    await tick()
    expect(tiles(work).length).toBe(6)
    expect(work.querySelector('[data-testid="fleet-group-more"]').textContent.trim()).toBe('+3 more')
  })

  it('shows no overflow control when every session fits', async () => {
    const ids = Array.from({ length: 6 }, (_, i) => `s${i + 1}`)
    const c = await mountFleet([group('work', 0), ...ids.map(id => sess(id))])
    const work = card(c, 'WORK')
    expect(tiles(work).length).toBe(6)
    expect(work.querySelector('[data-testid="fleet-group-more"]')).toBeNull()
  })
})
