// unit/terminalReconnect.test.js -- a halted web terminal reattaches (#2432).
//
// TMUX_SESSION_NOT_FOUND stops TerminalPanel's reconnect loop and shows the
// #782 banner. Before #2432 only the banner's own Restart button rebuilt the
// connection, so starting the session from the header, the sidebar or the
// CLI left the open terminal on "Terminal disconnected" until the viewer
// switched sessions and back. These pin the pure decision in
// terminalReconnect.js; the rendered terminal (banner hit testing, header
// Start, a CLI start seen over SSE) is pinned in a real browser by
// e2e/terminal-restart-in-place.spec.js.

import { describe, it, expect } from 'vitest'

const APP = '../../../internal/web/static/app/'
const reconnect = () => import(APP + 'terminalReconnect.js')

const sessionItem = (id, status) => ({ type: 'session', session: { id, status } })

describe('terminalReconnect: pure decisions', () => {
  it('treats running, waiting and idle as live; starting, stopped and error as not', async () => {
    const { isLiveStatus } = await reconnect()
    for (const s of ['running', 'waiting', 'idle']) expect(isLiveStatus(s)).toBe(true)
    for (const s of ['starting', 'stopped', 'error', 'queued', '', undefined]) expect(isLiveStatus(s)).toBe(false)
  })

  it('reads the status of one session out of the raw SSE items', async () => {
    const { sessionStatus } = await reconnect()
    const items = [{ type: 'group', group: { path: 'g' } }, sessionItem('a', 'error'), sessionItem('b', 'running')]
    expect(sessionStatus(items, 'b')).toBe('running')
    expect(sessionStatus(items, 'a')).toBe('error')
    expect(sessionStatus(items, 'missing')).toBe('')
    expect(sessionStatus(null, 'a')).toBe('')
  })

  it('a start for another session does not count as a start for this one', async () => {
    const { observeSession } = await reconnect()
    const prev = observeSession([sessionItem('a', 'error')], { id: 'a', seq: 3 }, 'a', null)
    expect(prev).toEqual({ status: 'error', started: 3 })
    const other = observeSession([sessionItem('a', 'error')], { id: 'b', seq: 4 }, 'a', prev)
    expect(other.started).toBe(3)
    const mine = observeSession([sessionItem('a', 'error')], { id: 'a', seq: 5 }, 'a', other)
    expect(mine.started).toBe(5)
  })

  it('reattaches a halted terminal on a turn to live or a fresh start, and never otherwise', async () => {
    const { shouldReattach } = await reconnect()
    const obs = (status, started = 0) => ({ status, started })
    // Halted terminal.
    expect(shouldReattach(obs('error'), obs('running'), true)).toBe(true)
    expect(shouldReattach(obs('stopped'), obs('waiting'), true)).toBe(true)
    expect(shouldReattach(obs('starting'), obs('idle'), true)).toBe(true)
    expect(shouldReattach(obs('error'), obs('starting'), true)).toBe(false)
    expect(shouldReattach(obs('running'), obs('waiting'), true)).toBe(false)
    expect(shouldReattach(obs('error'), obs('error'), true)).toBe(false)
    // A start/restart that succeeded counts even when the status did not move.
    expect(shouldReattach(obs('running', 1), obs('running', 2), true)).toBe(true)
    // A healthy terminal is left alone: its own reconnect loop is in charge.
    expect(shouldReattach(obs('error'), obs('running'), false)).toBe(false)
    expect(shouldReattach(obs('running', 1), obs('running', 2), false)).toBe(false)
  })
})

describe('terminalReconnect: one stopped-then-started sequence', () => {
  // Replays the observations TerminalPanel makes while its terminal is
  // halted and counts the reattaches, the way the component's effect does.
  async function replay(steps) {
    const { observeSession, shouldReattach } = await reconnect()
    let prev = observeSession(steps[0].items, steps[0].started, 'a', null)
    let reattaches = 0
    for (const step of steps.slice(1)) {
      const next = observeSession(step.items, step.started, 'a', prev)
      if (shouldReattach(prev, next, step.halted)) reattaches += 1
      prev = next
    }
    return reattaches
  }
  const none = { id: null, seq: 0 }

  it('header Start: stopped -> starting -> running reattaches exactly once', async () => {
    const n = await replay([
      { items: [sessionItem('a', 'stopped')], started: none, halted: true },
      { items: [sessionItem('a', 'starting')], started: { id: 'a', seq: 1 }, halted: true },
      // The first reattach rebuilt the connection; it is not halted now.
      { items: [sessionItem('a', 'running')], started: { id: 'a', seq: 1 }, halted: false },
      { items: [sessionItem('a', 'waiting')], started: { id: 'a', seq: 1 }, halted: false },
    ])
    expect(n).toBe(1)
  })

  it('CLI start: only the status feed moves, and the turn to live reattaches', async () => {
    const n = await replay([
      { items: [sessionItem('a', 'error')], started: none, halted: true },
      { items: [sessionItem('a', 'starting')], started: none, halted: true },
      { items: [sessionItem('a', 'running')], started: none, halted: true },
    ])
    expect(n).toBe(1)
  })

  it('a start that raced tmux and halted again still reattaches when the status turns live', async () => {
    const n = await replay([
      { items: [sessionItem('a', 'stopped')], started: none, halted: true },
      { items: [sessionItem('a', 'starting')], started: { id: 'a', seq: 1 }, halted: true },
      { items: [sessionItem('a', 'running')], started: { id: 'a', seq: 1 }, halted: true },
    ])
    expect(n).toBe(2)
  })

  it('starting a different session never touches this terminal', async () => {
    const n = await replay([
      { items: [sessionItem('a', 'error'), sessionItem('b', 'stopped')], started: none, halted: true },
      { items: [sessionItem('a', 'error'), sessionItem('b', 'running')], started: { id: 'b', seq: 1 }, halted: true },
    ])
    expect(n).toBe(0)
  })
})

describe('terminalReconnect: mobile wake and pong deadline', () => {
  it('null ws with pending backoff cancels timer, resets attempt, and reconnects immediately', async () => {
    const { wakeTerminalConnection } = await reconnect()
    let connected = 0
    let timerFired = false
    const ctx = {
      ws: null,
      wsReconnectEnabled: true,
      reconnectAttempt: 4,
      reconnectTimer: setTimeout(() => { timerFired = true }, 200),
      pongTimer: null,
    }
    expect(wakeTerminalConnection(ctx, (reconnecting) => {
      expect(reconnecting).toBe(true)
      connected += 1
    })).toBe('reconnecting')
    expect(ctx.reconnectTimer).toBeNull()
    expect(ctx.reconnectAttempt).toBe(0)
    expect(connected).toBe(1)
    await new Promise((r) => setTimeout(r, 250))
    expect(timerFired).toBe(false)
  })

  it('OPEN ws that is not yet attached returns pending without pinging or closing', async () => {
    const { wakeTerminalConnection } = await reconnect()
    const sent = []
    let closed = 0
    const attachingWS = { readyState: 1, send: (m) => sent.push(m), close: () => { closed += 1 } }
    const ctx = { ws: attachingWS, terminalAttached: false, wsReconnectEnabled: true, reconnectTimer: null, pongTimer: null }
    expect(wakeTerminalConnection(ctx, () => {}, { timeoutMs: 25 })).toBe('pending')
    expect(sent).toEqual([])
    expect(ctx.pongTimer).toBeNull()
    await new Promise((r) => setTimeout(r, 60))
    expect(closed).toBe(0)
  })

  it('attached OPEN ws stays open when pong clears timer, and reconnects directly on deadline or send error', async () => {
    const { wakeTerminalConnection, clearTerminalPongTimer } = await reconnect()
    const sent = []
    let healthyReconnects = 0
    const healthyWS = { readyState: 1, send: (m) => sent.push(m), close: () => {} }
    const healthyCtx = { ws: healthyWS, terminalAttached: true, wsReconnectEnabled: true, reconnectTimer: null, pongTimer: null }
    expect(wakeTerminalConnection(healthyCtx, () => { healthyReconnects += 1 }, { timeoutMs: 30 })).toBe('pinged')
    expect(sent).toEqual([JSON.stringify({ type: 'ping' })])
    clearTerminalPongTimer(healthyCtx)
    await new Promise((r) => setTimeout(r, 60))
    expect(healthyReconnects).toBe(0)

    // Half-open dead socket: pong deadline must call connectWS(true) directly
    // rather than waiting on browser ws.close() timeout (~60s in Chromium).
    let deadReconnects = 0
    const deadWS = { readyState: 1, send: () => {}, close: () => {} }
    const deadCtx = { ws: deadWS, terminalAttached: true, wsReconnectEnabled: true, reconnectAttempt: 3, reconnectTimer: null, pongTimer: null }
    expect(wakeTerminalConnection(deadCtx, (reconnecting) => {
      expect(reconnecting).toBe(true)
      deadReconnects += 1
    }, { timeoutMs: 25 })).toBe('pinged')
    await new Promise((r) => setTimeout(r, 60))
    expect(deadReconnects).toBe(1)
    expect(deadCtx.reconnectAttempt).toBe(0)

    // Send failure on an OPEN socket also triggers immediate connectWS(true).
    let errReconnects = 0
    const errWS = { readyState: 1, send: () => { throw new Error('broken pipe') }, close: () => {} }
    const errCtx = { ws: errWS, terminalAttached: true, wsReconnectEnabled: true, reconnectAttempt: 2, reconnectTimer: null, pongTimer: null }
    expect(wakeTerminalConnection(errCtx, (reconnecting) => {
      expect(reconnecting).toBe(true)
      errReconnects += 1
    })).toBe('reconnecting')
    expect(errReconnects).toBe(1)
    expect(errCtx.reconnectAttempt).toBe(0)
  })

  it('a CONNECTING ws is left alone: no ping, no close, no reconnect, no deadline', async () => {
    const { wakeTerminalConnection } = await reconnect()
    const sent = []
    let closed = 0
    let connected = 0
    const ws = { readyState: 0, send: (m) => sent.push(m), close: () => { closed += 1 } }
    const ctx = { ws, terminalAttached: false, wsReconnectEnabled: true, reconnectAttempt: 2, reconnectTimer: null, pongTimer: null }
    expect(wakeTerminalConnection(ctx, () => { connected += 1 }, { timeoutMs: 25 })).toBe('pending')
    await new Promise((r) => setTimeout(r, 60))
    expect([sent.length, closed, connected, ctx.pongTimer, ctx.reconnectAttempt]).toEqual([0, 0, 0, null, 2])
  })

  it('a CONNECTING or unattached ws waits while young and is replaced once past the connect limit, longer for a remote', async () => {
    const { wakeTerminalConnection, WAKE_CONNECT_LIMIT_MS, WAKE_REMOTE_CONNECT_LIMIT_MS } = await reconnect()
    const wake = ({ readyState, ageMs, remote = false }) => {
      let connected = 0
      const ws = { readyState, send: () => {}, close: () => {} }
      const ctx = { ws, wsStartedAt: 1000, terminalAttached: false, wsReconnectEnabled: true, reconnectTimer: null, pongTimer: null }
      return [wakeTerminalConnection(ctx, () => { connected += 1 }, { remote, now: 1000 + ageMs }), connected]
    }
    expect(WAKE_REMOTE_CONNECT_LIMIT_MS).toBeGreaterThan(WAKE_CONNECT_LIMIT_MS)
    for (const readyState of [0, 1]) {
      expect(wake({ readyState, ageMs: WAKE_CONNECT_LIMIT_MS - 1 })).toEqual(['pending', 0])
      expect(wake({ readyState, ageMs: WAKE_CONNECT_LIMIT_MS })).toEqual(['reconnecting', 1])
      expect(wake({ readyState, ageMs: WAKE_CONNECT_LIMIT_MS, remote: true })).toEqual(['pending', 0])
      expect(wake({ readyState, ageMs: WAKE_REMOTE_CONNECT_LIMIT_MS, remote: true })).toEqual(['reconnecting', 1])
    }
  })

  for (const [name, readyState] of [['CLOSING', 2], ['CLOSED', 3]]) {
    it(`a ${name} ws still in ctx.ws reconnects right away instead of waiting for its close event`, async () => {
      const { wakeTerminalConnection } = await reconnect()
      let connected = 0
      const ws = { readyState, send: () => { throw new Error('send on a closing socket') }, close: () => {} }
      const ctx = { ws, terminalAttached: true, wsReconnectEnabled: true, reconnectAttempt: 3, reconnectTimer: null, pongTimer: null }
      expect(wakeTerminalConnection(ctx, (reconnecting) => {
        expect(reconnecting).toBe(true)
        connected += 1
      })).toBe('reconnecting')
      expect(connected).toBe(1)
      expect(ctx.reconnectAttempt).toBe(0)
    })
  }

  it('an intentionally disconnected terminal (wsReconnectEnabled false) is never reconnected on wake', async () => {
    const { wakeTerminalConnection } = await reconnect()
    for (const ws of [null, { readyState: 3, send: () => {}, close: () => {} }]) {
      let connected = 0
      const ctx = { ws, terminalAttached: false, wsReconnectEnabled: false, reconnectAttempt: 5, reconnectTimer: null, pongTimer: null }
      expect(wakeTerminalConnection(ctx, () => { connected += 1 })).toBe('ignored')
      expect([connected, ctx.reconnectAttempt, ctx.pongTimer]).toEqual([0, 5, null])
    }
  })

  it('two wakes on an attached OPEN ws keep one deadline, and clearing it leaves no orphan timer', async () => {
    const { wakeTerminalConnection, clearTerminalPongTimer } = await reconnect()
    const sent = []
    let reconnects = 0
    const ws = { readyState: 1, send: (m) => sent.push(m), close: () => {} }
    const ctx = { ws, terminalAttached: true, wsReconnectEnabled: true, reconnectTimer: null, pongTimer: null }
    expect(wakeTerminalConnection(ctx, () => { reconnects += 1 }, { timeoutMs: 30 })).toBe('pinged')
    const first = ctx.pongTimer
    expect(wakeTerminalConnection(ctx, () => { reconnects += 1 }, { timeoutMs: 30 })).toBe('pinged')
    expect(sent).toHaveLength(2)
    expect(ctx.pingsOutstanding).toBe(2)
    expect(ctx.pongTimer).not.toBe(first)
    clearTerminalPongTimer(ctx)
    await new Promise((r) => setTimeout(r, 70))
    expect(reconnects).toBe(0)
    // Without a pong, the two pings still cause one reconnect, not two.
    expect(wakeTerminalConnection(ctx, () => { reconnects += 1 }, { timeoutMs: 30 })).toBe('pinged')
    expect(wakeTerminalConnection(ctx, () => { reconnects += 1 }, { timeoutMs: 30 })).toBe('pinged')
    await new Promise((r) => setTimeout(r, 70))
    expect(reconnects).toBe(1)
  })
})
