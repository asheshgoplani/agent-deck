// Issue #3472: opening a session in the web UI acknowledges it, as attaching
// in the TUI does. Only a visit acks; flicking past a session and background
// updates never do.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'

vi.mock('../../../internal/web/static/app/api.js', () => ({
  authHeaders: () => ({ Authorization: 'Bearer t' }),
  apiFetch: vi.fn(async () => ({})),
}))

const APP = '../../../internal/web/static/app/'

let state, ui, mod, stop, fetchMock, doc

function fakeDoc(visibilityState = 'visible') {
  const listeners = new Set()
  return {
    visibilityState,
    addEventListener: (type, fn) => { if (type === 'visibilitychange') listeners.add(fn) },
    removeEventListener: (type, fn) => { if (type === 'visibilitychange') listeners.delete(fn) },
    show() { this.visibilityState = 'visible'; listeners.forEach((fn) => fn()) },
    hide() { this.visibilityState = 'hidden'; listeners.forEach((fn) => fn()) },
  }
}

const ackCalls = () => fetchMock.mock.calls.filter(([url]) => String(url).endsWith('/acknowledge'))
const reply = (acknowledged) => async () => ({ ok: true, json: async () => ({ acknowledged }) })
// dwell lets the visit timer fire and the fetch promise chain settle.
const dwell = async (ms) => { await vi.advanceTimersByTimeAsync(ms ?? mod.VISIT_DWELL_MS) }

async function start(visibility) {
  doc = fakeDoc(visibility)
  stop = mod.startSessionVisitAck(doc)
}

describe('session visit acknowledges (#3472)', () => {
  beforeEach(async () => {
    vi.useFakeTimers()
    vi.resetModules()
    fetchMock = vi.fn(reply(true))
    globalThis.fetch = fetchMock
    state = await import(APP + 'state.js')
    mod = await import(APP + 'sessionVisitAck.js')
    ui = await import(APP + 'uiState.js')
    ui.activeTabSignal.value = 'terminal'
    state.selectSession(null)
    state.mutationsEnabledSignal.value = true
    state.readOnlySignal.value = false
    state.sessionsSignal.value = [
      { id: 'w1', status: 'waiting' },
      { id: 'w2', status: 'waiting' },
      { id: 'r1', status: 'running' },
      { id: 'i1', status: 'idle' },
    ]
  })
  afterEach(() => {
    stop?.()
    stop = null
    vi.useRealTimers()
  })

  it('acks a waiting session that stays open', async () => {
    await start()
    state.selectSession('w1')
    expect(ackCalls()).toHaveLength(0)
    await dwell()
    const calls = ackCalls()
    expect(calls).toHaveLength(1)
    expect(calls[0][0]).toBe('/api/sessions/w1/acknowledge')
    expect(calls[0][1].method).toBe('POST')
    expect(calls[0][1].headers.Authorization).toBe('Bearer t')
  })

  it('does not ack a session selected while another tab hides it', async () => {
    ui.activeTabSignal.value = 'fleet'
    await start()
    state.selectSession('w1') // j/k on the Fleet tab: selected, not shown
    await dwell()
    expect(ackCalls()).toHaveLength(0)
    ui.activeTabSignal.value = 'terminal' // Enter: now it is on screen
    await dwell()
    expect(ackCalls()).toHaveLength(1)
  })

  it('on the phone layout, opening a session shows it', async () => {
    const phone = await import(APP + 'phoneLayout.js')
    phone.phoneViewSignal.value = true
    phone.phoneViewportSignal.value = true
    phone.phoneDesktopSignal.value = false
    ui.activeTabSignal.value = 'fleet' // the phone shell ignores desktop tabs
    await start()
    state.selectSession('w1')
    await dwell()
    expect(ackCalls()).toHaveLength(1)
  })

  it('a group panel over the terminal is not a visit', async () => {
    await start()
    state.selectGroup('work')
    await dwell()
    expect(ackCalls()).toHaveLength(0)
  })

  it('leaving the terminal tab during the dwell is not a visit', async () => {
    await start()
    state.selectSession('w1')
    await dwell(500)
    ui.activeTabSignal.value = 'costs'
    await dwell()
    expect(ackCalls()).toHaveLength(0)
  })

  it('does not ack sessions flicked past', async () => {
    await start()
    state.selectSession('w1')
    await dwell(200)
    state.selectSession('w2')
    await dwell(200)
    state.selectSession('i1')
    await dwell()
    expect(ackCalls()).toHaveLength(0)
  })

  it('leaves running and idle sessions alone', async () => {
    await start()
    state.selectSession('r1')
    await dwell()
    state.selectSession('i1')
    await dwell()
    expect(ackCalls()).toHaveLength(0)
  })

  it('does not ack on background updates of the open session', async () => {
    await start()
    state.selectSession('r1')
    await dwell()
    // The open session finishes: an SSE snapshot turns it waiting. Nobody
    // revisited it, so nothing is acknowledged (same as an attached TUI).
    state.sessionsSignal.value = [{ id: 'r1', status: 'waiting' }]
    await dwell()
    state.sessionsSignal.value = [{ id: 'r1', status: 'waiting' }, { id: 'x', status: 'idle' }]
    await dwell()
    expect(ackCalls()).toHaveLength(0)
  })

  it('never acks for a read-only or mutation-disabled viewer', async () => {
    state.readOnlySignal.value = true
    await start()
    state.selectSession('w1')
    await dwell()
    state.selectSession(null)
    state.readOnlySignal.value = false
    state.mutationsEnabledSignal.value = false
    state.selectSession('w1')
    await dwell()
    expect(ackCalls()).toHaveLength(0)
  })

  it('waits until a hidden tab is shown', async () => {
    await start('hidden')
    state.selectSession('w1')
    await dwell()
    expect(ackCalls()).toHaveLength(0)
    doc.show()
    await dwell()
    expect(ackCalls()).toHaveLength(1)
  })

  it('a tab hidden during the dwell is not a visit', async () => {
    await start()
    state.selectSession('w1')
    await dwell(500)
    doc.hide()
    await dwell()
    expect(ackCalls()).toHaveLength(0)
  })

  it('sends one request per session while it is in flight', async () => {
    let release
    fetchMock.mockImplementation(() => new Promise((resolve) => {
      release = () => resolve({ ok: true, json: async () => ({ acknowledged: false }) })
    }))
    await start()
    state.selectSession('w1')
    await dwell()
    state.selectSession('i1')
    state.selectSession('w1')
    await dwell()
    expect(ackCalls()).toHaveLength(1)
    release()
    await dwell(0)
    state.selectSession('i1')
    state.selectSession('w1')
    await dwell()
    expect(ackCalls()).toHaveLength(2)
  })

  it('does not resend an acked turn until the session leaves waiting', async () => {
    await start()
    state.selectSession('w1')
    await dwell()
    // The snapshot that turns it idle has not arrived yet: a revisit sends nothing.
    state.selectSession('i1')
    state.selectSession('w1')
    await dwell()
    expect(ackCalls()).toHaveLength(1)
    // It turns idle, then a new turn ends: that one is new to see.
    state.sessionsSignal.value = [{ id: 'w1', status: 'idle' }, { id: 'i1', status: 'idle' }]
    state.sessionsSignal.value = [{ id: 'w1', status: 'waiting' }, { id: 'i1', status: 'idle' }]
    state.selectSession('i1')
    state.selectSession('w1')
    await dwell()
    expect(ackCalls()).toHaveLength(2)
  })

  it('acks a deep-linked session before the first snapshot arrives', async () => {
    state.sessionsSignal.value = []
    await start()
    state.selectSession('deep')
    await dwell()
    expect(ackCalls()).toHaveLength(1)
  })
})
