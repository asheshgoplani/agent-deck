// Issue #3472: opening a session in the web UI acknowledges it, as attaching
// in the TUI does. Only a visit acks; background updates never do.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'

vi.mock('../../../internal/web/static/app/api.js', () => ({
  authHeaders: () => ({ Authorization: 'Bearer t' }),
  apiFetch: vi.fn(async () => ({})),
}))

const APP = '../../../internal/web/static/app/'

let state, stop, fetchMock, doc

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

async function start(visibility) {
  const { startSessionVisitAck } = await import(APP + 'sessionVisitAck.js')
  doc = fakeDoc(visibility)
  stop = startSessionVisitAck(doc)
}

describe('session visit acknowledges (#3472)', () => {
  beforeEach(async () => {
    fetchMock = vi.fn(async () => ({ ok: true, json: async () => ({}) }))
    globalThis.fetch = fetchMock
    state = await import(APP + 'state.js')
    state.selectSession(null)
    state.mutationsEnabledSignal.value = true
    state.readOnlySignal.value = false
    state.sessionsSignal.value = [
      { id: 'w1', status: 'waiting' },
      { id: 'r1', status: 'running' },
      { id: 'i1', status: 'idle' },
    ]
  })
  afterEach(() => { stop?.(); stop = null })

  it('acks a waiting session when it is opened', async () => {
    await start()
    state.selectSession('w1')
    const calls = ackCalls()
    expect(calls).toHaveLength(1)
    expect(calls[0][0]).toBe('/api/sessions/w1/acknowledge')
    expect(calls[0][1].method).toBe('POST')
    expect(calls[0][1].headers.Authorization).toBe('Bearer t')
  })

  it('leaves running and idle sessions alone', async () => {
    await start()
    state.selectSession('r1')
    state.selectSession('i1')
    expect(ackCalls()).toHaveLength(0)
  })

  it('does not ack on background updates of the open session', async () => {
    await start()
    state.selectSession('r1')
    // The open session finishes: an SSE snapshot turns it waiting. Nobody
    // revisited it, so nothing is acknowledged (same as an attached TUI).
    state.sessionsSignal.value = [{ id: 'r1', status: 'waiting' }]
    state.sessionsSignal.value = [{ id: 'r1', status: 'waiting' }, { id: 'x', status: 'idle' }]
    expect(ackCalls()).toHaveLength(0)
  })

  it('never acks for a read-only or mutation-disabled viewer', async () => {
    state.readOnlySignal.value = true
    await start()
    state.selectSession('w1')
    state.selectSession(null)
    state.readOnlySignal.value = false
    state.mutationsEnabledSignal.value = false
    state.selectSession('w1')
    expect(ackCalls()).toHaveLength(0)
  })

  it('waits until a hidden tab is shown', async () => {
    await start('hidden')
    state.selectSession('w1')
    expect(ackCalls()).toHaveLength(0)
    doc.show()
    expect(ackCalls()).toHaveLength(1)
    doc.hide()
    doc.show()
    expect(ackCalls()).toHaveLength(1)
  })

  it('sends one request per session while it is in flight', async () => {
    let release
    fetchMock.mockImplementation(() => new Promise((resolve) => { release = () => resolve({ ok: true }) }))
    await start()
    state.selectSession('w1')
    state.selectSession('i1')
    state.selectSession('w1')
    expect(ackCalls()).toHaveLength(1)
    release()
    await new Promise((r) => setTimeout(r, 0))
    state.selectSession('i1')
    state.selectSession('w1')
    expect(ackCalls()).toHaveLength(2)
  })

  it('acks a deep-linked session before the first snapshot arrives', async () => {
    state.sessionsSignal.value = []
    await start()
    state.selectSession('deep')
    expect(ackCalls()).toHaveLength(1)
  })
})
