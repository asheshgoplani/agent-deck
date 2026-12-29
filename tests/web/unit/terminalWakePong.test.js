// After a wake, TerminalPanel pings its OPEN terminal socket and replaces it
// if no pong arrives within the deadline (half-open after sleep). Only the
// pong proves the server read the ping: terminal output buffered before the
// sleep can still be delivered on a dead socket (PR #3803 review).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const h = vi.hoisted(() => ({ ws: [] }))

// vitest.config aliases all three @xterm/* specifiers to one file, so this mock serves all.
vi.mock('@xterm/xterm', () => {
  class Terminal {
    constructor() {
      this.cols = 80; this.rows = 24
      return new Proxy(this, { get: (t, k) => (k in t ? t[k] : () => ({ dispose() {} })) })
    }
    loadAddon() {} open() {} focus() {} write() {} onData() { return { dispose() {} } }
    onResize() { return { dispose() {} } } attachCustomKeyEventHandler() {}
    registerLinkProvider() { return { dispose() {} } }
    dispose() {}
    get parser() { return { registerOscHandler: () => ({ dispose() {} }) } }
    get options() { return {} } set options(_) {}
  }
  return { Terminal, FitAddon: class { fit() {} }, WebglAddon: class { onContextLoss() {} dispose() {} } }
})

describe('TerminalPanel wake ping deadline', () => {
  let root
  let originalWebSocket

  beforeEach(() => {
    h.ws.length = 0
    originalWebSocket = globalThis.WebSocket
    globalThis.WebSocket = class {
      static CONNECTING = 0
      static OPEN = 1
      static CLOSING = 2
      static CLOSED = 3
      constructor(url) { this.url = url; this.readyState = 1; this.sent = []; this.listeners = {}; h.ws.push(this) }
      addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn) }
      send(data) { this.sent.push(data) }
      close() { this.readyState = 3 }
      emit(type, event) { for (const fn of this.listeners[type] || []) fn(event) }
    }
  })

  afterEach(async () => {
    delete document.visibilityState // drop the per-test override, back to jsdom's 'visible'
    vi.useRealTimers()
    const { render } = await import('preact')
    if (root) render(null, root)
    globalThis.WebSocket = originalWebSocket
  })

  // Mount the panel for local session 'a': returns its first socket.
  async function mount() {
    const { render, h: ph } = await import('preact')
    const { act } = await import('preact/test-utils')
    const state = await import('../../../internal/web/static/app/state.js')
    const { TerminalPanel } = await import('../../../internal/web/static/app/TerminalPanel.js')
    state.sessionsSignal.value = [{ type: 'session', session: { id: 'a', title: 'a', status: 'running' } }]
    state.selectedIdSignal.value = 'a'
    root = document.createElement('div'); document.body.appendChild(root)
    act(() => { render(ph(TerminalPanel, {}), root) })
    await vi.waitFor(() => expect(h.ws).toHaveLength(1))
    return h.ws[0]
  }

  // Mount, attach, then wake: returns the socket that got the wake ping.
  async function attachAndWake() {
    const ws = await mount()
    ws.emit('message', { data: JSON.stringify({ type: 'status', event: 'terminal_attached' }) })
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    document.dispatchEvent(new Event('visibilitychange'))
    expect(ws.sent.at(-1)).toBe(JSON.stringify({ type: 'ping' }))
    return ws
  }

  it('terminal output after the wake ping does not cancel the pong deadline', async () => {
    const ws = await attachAndWake()
    ws.emit('message', { data: new TextEncoder().encode('buffered before sleep').buffer })
    vi.advanceTimersByTime(4000)
    expect(h.ws).toHaveLength(2)
  })

  const setVisibility = (v) => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => v })
    document.dispatchEvent(new Event('visibilitychange'))
  }

  it('hiding the page drops a pending deadline, and the next wake starts a fresh one', async () => {
    await attachAndWake()
    vi.advanceTimersByTime(1000)
    setVisibility('hidden')
    vi.advanceTimersByTime(5000)
    expect(h.ws).toHaveLength(1)
    setVisibility('visible')
    vi.advanceTimersByTime(3900)
    expect(h.ws).toHaveLength(1)
    vi.advanceTimersByTime(200)
    expect(h.ws).toHaveLength(2)
  })

  // Mount and attach with the open-time ping sent, as a real socket does on 'open'.
  async function attachWithOpenPing() {
    const ws = await mount()
    ws.emit('open', {})
    ws.emit('message', { data: JSON.stringify({ type: 'status', event: 'terminal_attached' }) })
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    return ws
  }

  it('a late pong for the open-time ping does not satisfy the wake ping', async () => {
    const ws = await attachWithOpenPing()
    document.dispatchEvent(new Event('visibilitychange'))
    expect(ws.sent.filter(m => m === JSON.stringify({ type: 'ping' }))).toHaveLength(2)
    ws.emit('message', { data: JSON.stringify({ type: 'status', event: 'pong' }) })
    vi.advanceTimersByTime(4000)
    expect(h.ws).toHaveLength(2)
  })

  it('pongs for both pings keep the socket', async () => {
    const ws = await attachWithOpenPing()
    document.dispatchEvent(new Event('visibilitychange'))
    ws.emit('message', { data: JSON.stringify({ type: 'status', event: 'pong' }) })
    ws.emit('message', { data: JSON.stringify({ type: 'status', event: 'pong' }) })
    vi.advanceTimersByTime(4000)
    expect(h.ws).toHaveLength(1)
  })

  it('an online event while hidden sends no wake ping and replaces nothing', async () => {
    const ws = await attachWithOpenPing()
    ws.emit('message', { data: JSON.stringify({ type: 'status', event: 'pong' }) })
    const sentBefore = ws.sent.length
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' })
    window.dispatchEvent(new Event('online'))
    expect(ws.sent).toHaveLength(sentBefore)
    vi.advanceTimersByTime(5000)
    expect(h.ws).toHaveLength(1)
  })

  it('a second wake ping gets its own full deadline', async () => {
    const ws = await attachAndWake()
    vi.advanceTimersByTime(3700)
    window.dispatchEvent(new Event('online')) // the radio reassociates right after the screen came on
    vi.advanceTimersByTime(150)
    ws.emit('message', { data: JSON.stringify({ type: 'status', event: 'pong' }) }) // pong for the first ping
    vi.advanceTimersByTime(3000)
    expect(h.ws).toHaveLength(1)
    ws.emit('message', { data: JSON.stringify({ type: 'status', event: 'pong' }) })
    vi.advanceTimersByTime(2000)
    expect(h.ws).toHaveLength(1)
  })

  it('a second wake ping that never gets its pong still replaces the socket', async () => {
    const ws = await attachAndWake()
    vi.advanceTimersByTime(3700)
    document.dispatchEvent(new Event('visibilitychange'))
    ws.emit('message', { data: JSON.stringify({ type: 'status', event: 'pong' }) })
    vi.advanceTimersByTime(3900)
    expect(h.ws).toHaveLength(1)
    vi.advanceTimersByTime(200)
    expect(h.ws).toHaveLength(2)
  })

  it('a socket still CONNECTING since before the sleep is replaced on wake, a young one is kept', async () => {
    const { WAKE_CONNECT_LIMIT_MS } = await import('../../../internal/web/static/app/terminalReconnect.js')
    const ws = await mount()
    ws.readyState = 0
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] })
    document.dispatchEvent(new Event('visibilitychange'))
    expect(h.ws).toHaveLength(1)
    vi.advanceTimersByTime(WAKE_CONNECT_LIMIT_MS)
    document.dispatchEvent(new Event('visibilitychange'))
    expect(h.ws).toHaveLength(2)
  })

  it('a pong keeps the socket', async () => {
    const ws = await attachAndWake()
    ws.emit('message', { data: JSON.stringify({ type: 'status', event: 'pong' }) })
    vi.advanceTimersByTime(4000)
    expect(h.ws).toHaveLength(1)
  })
})
