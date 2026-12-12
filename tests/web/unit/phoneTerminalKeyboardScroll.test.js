// unit/phoneTerminalKeyboardScroll.test.js -- phone web Terminal acceptance
// test: opening and dismissing the software keyboard keeps scroll position
// stable (idea credited to Guo Mengyue, GitHub Discussion #3124).
//
// Runs against the real vendored xterm.js 6.0.0 engine
// (internal/web/static/vendor/xterm.mjs) — no invented scroll-drift model —
// together with the real TerminalPanel and installViewportInsets modules:
//   1. Normal buffer, scrolled up: real xterm's native resize shifts
//      viewportY down (42 -> 59) while the keyboard shrinks the viewport;
//      TerminalPanel's fitPreservingScroll keeps it top-anchored (42 -> 42 -> 42)
//      and installViewportInsets clears stranded outer window.scrollY on
//      keyboard dismissal.
//   2. Normal buffer, at bottom: real xterm stays pinned at baseY across
//      keyboard open and dismissal (165 -> 182 -> 165).
//   3. Alternate screen (ESC[?1049h, as emitted by tmux attach-session):
//      baseY and viewportY remain 0 across keyboard open and dismissal while
//      visualViewport resize still refits and outer window.scrollY resets to 0.
//   4. Visual-viewport-only keyboard dismissal refits even without
//      window.resize or ResizeObserver, and unmounting cleans up the listener.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { Terminal as RealXterm } from '../../../internal/web/static/vendor/xterm.mjs'

const harness = vi.hoisted(() => ({
  terms: [],
  fitCalls: 0,
  containerHeight: 720,
  resizeCallbacks: [],
}))

const ROW_PX = 20

// Thin jsdom adapter over the real vendored xterm.js Terminal. Buffer state,
// write/VT parsing, alternate screen (ESC[?1049h), resize reflow, scrollToLine
// and scrollToBottom all run on real xterm.mjs; only DOM open() is stubbed so
// jsdom does not need a canvas renderer.
const xtermFactory = () => {
  class Terminal extends RealXterm {
    constructor(opts = {}) {
      const rows = Math.max(4, Math.floor(harness.containerHeight / ROW_PX))
      super({ ...opts, cols: 80, rows, allowProposedApi: true })
      this._domEl = document.createElement('div')
      this._domEl.className = 'xterm'
      harness.terms.push(this)
    }
    get element() { return this._domEl }
    loadAddon(addon) {
      if (addon && typeof addon.fit === 'function') {
        addon.fit = () => {
          harness.fitCalls += 1
          const nextRows = Math.max(4, Math.floor(harness.containerHeight / ROW_PX))
          this.resize(80, nextRows)
        }
      }
    }
    open(container) { container.appendChild(this._domEl) }
    focus() {}
    getSelection() { return '' }
    onSelectionChange() { return { dispose() {} } }
    attachCustomKeyEventHandler() {}
    registerLinkProvider() { return { dispose() {} } }
  }

  class FitAddon {
    fit() {}
    dispose() {}
  }

  class WebglAddon {
    onContextLoss() {}
    dispose() {}
  }

  return { Terminal, FitAddon, WebglAddon }
}

vi.mock('../helpers/xtermStub.js', () => xtermFactory())

function makeVisualViewport(height = 812, offsetTop = 0) {
  const listeners = new Map()
  return {
    height,
    offsetTop,
    addEventListener(type, fn, opts) {
      if (!listeners.has(type)) listeners.set(type, new Set())
      const entry = { fn, opts }
      listeners.get(type).add(entry)
      if (opts?.signal) {
        opts.signal.addEventListener('abort', () => listeners.get(type)?.delete(entry), { once: true })
      }
    },
    listenerCount(type) {
      return listeners.get(type)?.size || 0
    },
    dispatch(type) {
      for (const { fn } of [...(listeners.get(type) || [])]) fn()
    },
  }
}

async function writeLines(term, count) {
  let payload = ''
  for (let i = 0; i < count; i++) payload += `line ${i}\r\n`
  await new Promise((resolve) => term.write(payload, resolve))
}

describe('phone web Terminal (real xterm.mjs): keyboard dismissal scroll stability', () => {
  let root
  let renderFn
  let origVisualViewport
  let origInnerHeight
  let origScrollY
  let origScrollTo
  let origResizeObserver
  let origMatchMedia
  let origOffsetWidth
  let origOffsetHeight

  beforeEach(() => {
    vi.resetModules()
    harness.terms.length = 0
    harness.fitCalls = 0
    harness.containerHeight = 720
    harness.resizeCallbacks.length = 0

    origVisualViewport = window.visualViewport
    origInnerHeight = Object.getOwnPropertyDescriptor(window, 'innerHeight')
    origScrollY = Object.getOwnPropertyDescriptor(window, 'scrollY')
    origScrollTo = window.scrollTo
    origResizeObserver = globalThis.ResizeObserver
    origMatchMedia = window.matchMedia
    origOffsetWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'offsetWidth')
    origOffsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'offsetHeight')

    Object.defineProperty(HTMLElement.prototype, 'offsetWidth', { configurable: true, get: () => 393 })
    Object.defineProperty(HTMLElement.prototype, 'offsetHeight', { configurable: true, get: () => harness.containerHeight })
    Object.defineProperty(window, 'innerHeight', { configurable: true, value: 812 })
    window.matchMedia = vi.fn((q) => ({ matches: q === '(pointer: coarse)', addListener() {}, removeListener() {} }))

    globalThis.ResizeObserver = class {
      constructor(cb) { this._cb = cb; harness.resizeCallbacks.push(cb) }
      observe() {}
      disconnect() {
        const idx = harness.resizeCallbacks.indexOf(this._cb)
        if (idx >= 0) harness.resizeCallbacks.splice(idx, 1)
      }
    }
    globalThis.WebSocket = class {
      static OPEN = 1
      constructor(u) { this.url = u; this.readyState = 1 }
      addEventListener() {}
      close() {}
      send() {}
    }
  })

  afterEach(() => {
    vi.useRealTimers()
    if (renderFn && root) renderFn(null, root)
    if (root) root.remove()
    root = null
    renderFn = null

    Object.defineProperty(window, 'visualViewport', { configurable: true, value: origVisualViewport })
    if (origInnerHeight) Object.defineProperty(window, 'innerHeight', origInnerHeight)
    if (origScrollY) Object.defineProperty(window, 'scrollY', origScrollY)
    window.scrollTo = origScrollTo
    globalThis.ResizeObserver = origResizeObserver
    window.matchMedia = origMatchMedia
    if (origOffsetWidth) Object.defineProperty(HTMLElement.prototype, 'offsetWidth', origOffsetWidth)
    if (origOffsetHeight) Object.defineProperty(HTMLElement.prototype, 'offsetHeight', origOffsetHeight)
    vi.restoreAllMocks()
  })

  async function mountPhoneTerminal(visualViewport) {
    Object.defineProperty(window, 'visualViewport', { configurable: true, value: visualViewport })
    const { render, h } = await import('preact')
    const { act } = await import('preact/test-utils')
    const state = await import('../../../internal/web/static/app/state.js')
    const { TerminalPanel } = await import('../../../internal/web/static/app/TerminalPanel.js')
    const { installViewportInsets } = await import('../../../internal/web/static/app/viewportInsets.js')

    renderFn = render
    state.sessionsSignal.value = [{ id: 'sess-phone', title: 'phone-shell', tool: 'shell' }]
    state.selectedIdSignal.value = 'sess-phone'

    root = document.createElement('div')
    document.body.appendChild(root)

    const insetsController = new AbortController()
    installViewportInsets(window, document.documentElement, insetsController.signal)

    act(() => { render(h(TerminalPanel, {}), root) })
    await vi.waitFor(() => expect(harness.terms).toHaveLength(1))
    expect(harness.fitCalls).toBeGreaterThan(0)
    return { term: harness.terms[0], insetsController }
  }

  function triggerResizeObserver() {
    for (const cb of [...harness.resizeCallbacks]) cb()
  }

  it('keeps scrolled-up normal-buffer history top-anchored across keyboard open/dismiss and resets stranded window.scrollY', async () => {
    const vv = makeVisualViewport(812, 0)
    let scrollY = 0
    Object.defineProperty(window, 'scrollY', { configurable: true, get: () => scrollY })
    window.scrollTo = vi.fn((_x, y) => { scrollY = y })

    const { term, insetsController } = await mountPhoneTerminal(vv)
    await writeLines(term, 200)
    vi.useFakeTimers()

    expect(term.rows).toBe(36)
    expect(term.buffer.active.baseY).toBeGreaterThan(150)

    // User scrolls up to read line 42 in scrollback.
    term.scrollToLine(42)
    expect(term.buffer.active.viewportY).toBe(42)

    // Keyboard opens: container shrinks 720 -> 384 (36 -> 19 rows) and iOS
    // scrolls outer window.scrollY to 84. Real xterm natively shifts viewportY
    // to 59 on shrink; fitPreservingScroll keeps line 42 anchored at top.
    vv.height = 476
    scrollY = 84
    vv.dispatch('resize')
    expect(document.documentElement.style.getPropertyValue('--keyboard-inset')).toBe('336px')

    harness.containerHeight = 384
    triggerResizeObserver()
    vi.advanceTimersByTime(150)
    expect(term.rows).toBe(19)
    expect(term.buffer.active.viewportY).toBe(42)

    // Keyboard dismisses: visualViewport restores to 812, outer window.scrollY
    // resets to 0, container grows back 384 -> 720 (19 -> 36 rows).
    vv.height = 812
    vv.dispatch('resize')
    expect(document.documentElement.style.getPropertyValue('--keyboard-inset')).toBe('0px')
    expect(window.scrollTo).toHaveBeenCalledWith(0, 0)
    expect(scrollY).toBe(0)

    harness.containerHeight = 720
    triggerResizeObserver()
    vi.advanceTimersByTime(150)
    expect(term.rows).toBe(36)
    expect(term.buffer.active.viewportY).toBe(42)

    insetsController.abort()
  })

  it('keeps an at-bottom normal-buffer terminal pinned to baseY across keyboard open and dismiss', async () => {
    const vv = makeVisualViewport(812, 0)
    const { term, insetsController } = await mountPhoneTerminal(vv)
    await writeLines(term, 200)
    vi.useFakeTimers()

    expect(term.buffer.active.viewportY).toBe(term.buffer.active.baseY)

    vv.height = 476
    vv.dispatch('resize')
    harness.containerHeight = 384
    triggerResizeObserver()
    vi.advanceTimersByTime(150)
    expect(term.rows).toBe(19)
    expect(term.buffer.active.viewportY).toBe(term.buffer.active.baseY)

    vv.height = 812
    vv.dispatch('resize')
    harness.containerHeight = 720
    triggerResizeObserver()
    vi.advanceTimersByTime(150)
    expect(term.rows).toBe(36)
    expect(term.buffer.active.viewportY).toBe(term.buffer.active.baseY)

    insetsController.abort()
  })

  it('stays stable on the alternate screen (tmux attach-session) and resets outer window.scrollY on keyboard dismissal', async () => {
    const vv = makeVisualViewport(812, 0)
    let scrollY = 0
    Object.defineProperty(window, 'scrollY', { configurable: true, get: () => scrollY })
    window.scrollTo = vi.fn((_x, y) => { scrollY = y })

    const { term, insetsController } = await mountPhoneTerminal(vv)
    // Enter alternate screen buffer just as `tmux attach-session` does.
    await new Promise((resolve) => term.write('\x1b[?1049h\x1b[Htmux pane', resolve))
    vi.useFakeTimers()

    expect(term.buffer.active.type).toBe('alternate')
    expect(term.buffer.active.baseY).toBe(0)
    expect(term.buffer.active.viewportY).toBe(0)

    vv.height = 476
    scrollY = 96
    harness.containerHeight = 384
    vv.dispatch('resize')
    vi.advanceTimersByTime(150)
    expect(term.rows).toBe(19)
    expect(term.buffer.active.baseY).toBe(0)
    expect(term.buffer.active.viewportY).toBe(0)

    vv.height = 812
    harness.containerHeight = 720
    vv.dispatch('resize')
    vi.advanceTimersByTime(150)
    expect(term.rows).toBe(36)
    expect(term.buffer.active.baseY).toBe(0)
    expect(term.buffer.active.viewportY).toBe(0)
    expect(window.scrollTo).toHaveBeenCalledWith(0, 0)
    expect(scrollY).toBe(0)

    insetsController.abort()
  })

  it('refits on visualViewport resize without window.resize or ResizeObserver and cleans up on unmount', async () => {
    const vv = makeVisualViewport(812, 0)
    const { term, insetsController } = await mountPhoneTerminal(vv)
    await writeLines(term, 200)
    vi.useFakeTimers()

    term.scrollToLine(55)
    const beforeFits = harness.fitCalls

    // Only visualViewport fires resize (no ResizeObserver callback, no window.resize).
    vv.height = 476
    harness.containerHeight = 384
    vv.dispatch('resize')
    vi.advanceTimersByTime(150)

    expect(harness.fitCalls).toBeGreaterThan(beforeFits)
    expect(term.rows).toBe(19)
    expect(term.buffer.active.viewportY).toBe(55)

    // Dismiss via visualViewport only.
    vv.height = 812
    harness.containerHeight = 720
    vv.dispatch('resize')
    vi.advanceTimersByTime(150)

    expect(term.rows).toBe(36)
    expect(term.buffer.active.viewportY).toBe(55)

    // Unmounting TerminalPanel removes its visualViewport listener via AbortController.
    const countBeforeUnmount = vv.listenerCount('resize')
    renderFn(null, root)
    expect(vv.listenerCount('resize')).toBeLessThan(countBeforeUnmount)
    insetsController.abort()
    expect(vv.listenerCount('resize')).toBe(0)
  })
})
