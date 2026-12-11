// unit/phoneTerminalKeyboardScroll.test.js -- phone web Terminal acceptance
// test: dismissing the software keyboard keeps scroll position stable
// (idea credited to Guo Mengyue, GitHub Discussion #3124).
//
// Exercises the real TerminalPanel + installViewportInsets lifecycle under
// simulated phone visualViewport keyboard open/dismiss cycles:
//   1. Reading scrollback (scrolled up): opening and dismissing the keyboard
//      keeps the terminal anchored to the same top buffer line instead of
//      drifting or jumping to the bottom.
//   2. Following live output (at bottom): opening and dismissing the keyboard
//      keeps the terminal pinned at the bottom.
//   3. Visual-viewport-only keyboard dismissal (mobile browsers that fire
//      visualViewport.resize without window.resize) still triggers a
//      scroll-preserving fit and cleans up on unmount.
//   4. Outer document scroll offset (iOS Safari scrolling window.scrollY while
//      the keyboard was open) is reset to (0, 0) on keyboard dismissal so the
//      phone shell is not stranded off-screen.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'

const harness = vi.hoisted(() => ({
  terms: [],
  fitCalls: 0,
  containerHeight: 720,
  resizeCallbacks: [],
}))

const xtermMockFactory = () => {
  const TOTAL_LINES = 200
  const ROW_PX = 20

  class Terminal {
    constructor() {
      this.cols = 80
      this.rows = Math.max(4, Math.floor(harness.containerHeight / ROW_PX))
      this.totalLines = TOTAL_LINES
      this.disposed = false
      this.element = document.createElement('div')
      this.element.className = 'xterm'
      const baseY = Math.max(0, this.totalLines - this.rows)
      this._buf = { baseY, viewportY: baseY }
      this.buffer = { active: this._buf }
      this.options = {}
      this.scrollToBottomCalls = 0
      this.scrollToLineCalls = []
      harness.terms.push(this)
    }
    loadAddon(addon) {
      if (addon && typeof addon.fit === 'function') {
        addon.fit = () => {
          harness.fitCalls += 1
          this._fitToHeight(harness.containerHeight)
        }
      }
    }
    open(container) {
      container.appendChild(this.element)
    }
    focus() {}
    write() {}
    writeln() {}
    getSelection() { return '' }
    onSelectionChange() { return { dispose() {} } }
    onData() { return { dispose() {} } }
    onResize() { return { dispose() {} } }
    attachCustomKeyEventHandler() {}
    registerLinkProvider() { return { dispose() {} } }
    get parser() { return { registerOscHandler: () => ({ dispose() {} }) } }
    scrollToBottom() {
      this.scrollToBottomCalls += 1
      this._buf.viewportY = this._buf.baseY
    }
    scrollToLine(line) {
      this.scrollToLineCalls.push(line)
      this._buf.viewportY = Math.max(0, Math.min(this._buf.baseY, line))
    }
    // Simulate xterm's row reflow drift on height change when fitAddon.fit()
    // is called without preserving scroll:
    //   - shrinking rows (keyboard open) increases baseY while leaving
    //     viewportY behind (detaching an at-bottom terminal from live output)
    //     and shifting scrolled-up lines upward;
    //   - expanding rows (keyboard dismiss) decreases baseY and shifts
    //     viewportY by the row delta.
    _fitToHeight(heightPx) {
      const nextRows = Math.max(4, Math.floor(heightPx / ROW_PX))
      const deltaRows = nextRows - this.rows
      this.rows = nextRows
      this._buf.baseY = Math.max(0, this.totalLines - this.rows)
      if (deltaRows < 0) {
        // Keyboard opened (fewer rows): viewportY drifts upward by half the
        // lost rows and no longer tracks the increased baseY.
        this._buf.viewportY = Math.max(0, this._buf.viewportY + deltaRows)
      } else if (deltaRows > 0) {
        // Keyboard dismissed (more rows): viewportY shifts toward bottom.
        this._buf.viewportY = Math.max(0, Math.min(this._buf.baseY, this._buf.viewportY + deltaRows))
      }
    }
    dispose() { this.disposed = true }
  }

  class FitAddon {
    activate(term) { this._term = term }
    fit() {
      harness.fitCalls += 1
      if (this._term) this._term._fitToHeight(harness.containerHeight)
    }
    dispose() {}
  }

  class WebglAddon {
    onContextLoss() {}
    dispose() {}
  }

  return { Terminal, FitAddon, WebglAddon }
}

vi.mock('../helpers/xtermStub.js', () => xtermMockFactory())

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

describe('phone web Terminal: keyboard dismissal keeps scroll position stable', () => {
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
    vi.useRealTimers()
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
    vi.useFakeTimers()
    return { term: harness.terms[0], insetsController }
  }

  function triggerResizeObserver() {
    for (const cb of [...harness.resizeCallbacks]) cb()
  }

  it('keeps scrolled-up scrollback position stable across soft keyboard open and dismiss', async () => {
    const vv = makeVisualViewport(812, 0)
    let scrollY = 0
    Object.defineProperty(window, 'scrollY', { configurable: true, get: () => scrollY })
    window.scrollTo = vi.fn((_x, y) => { scrollY = y })

    const { term, insetsController } = await mountPhoneTerminal(vv)

    // User scrolls up to read line 42 in scrollback (well above baseY=164).
    term.scrollToLine(42)
    expect(term.buffer.active.viewportY).toBe(42)

    // Soft keyboard opens: visualViewport shrinks, iOS shifts window.scrollY,
    // --keyboard-inset shrinks the terminal container from 720px to 384px.
    vv.height = 476
    scrollY = 84
    vv.dispatch('resize')
    expect(document.documentElement.style.getPropertyValue('--keyboard-inset')).toBe('336px')

    harness.containerHeight = 384
    triggerResizeObserver()
    vi.advanceTimersByTime(150)
    expect(term.buffer.active.viewportY).toBe(42)

    // Soft keyboard dismisses: visualViewport restores to 812px,
    // --keyboard-inset returns to 0px, container returns to 720px.
    vv.height = 812
    vv.dispatch('resize')
    expect(document.documentElement.style.getPropertyValue('--keyboard-inset')).toBe('0px')
    expect(window.scrollTo).toHaveBeenCalledWith(0, 0)
    expect(scrollY).toBe(0)

    harness.containerHeight = 720
    triggerResizeObserver()
    vi.advanceTimersByTime(150)

    expect(term.buffer.active.viewportY).toBe(42)
    insetsController.abort()
  })

  it('keeps an at-bottom terminal pinned to the bottom across keyboard open and dismiss', async () => {
    const vv = makeVisualViewport(812, 0)
    const { term, insetsController } = await mountPhoneTerminal(vv)

    expect(term.buffer.active.viewportY).toBe(term.buffer.active.baseY)

    // Keyboard opens -> container shrinks.
    vv.height = 476
    vv.dispatch('resize')
    harness.containerHeight = 384
    triggerResizeObserver()
    vi.advanceTimersByTime(150)
    expect(term.buffer.active.viewportY).toBe(term.buffer.active.baseY)

    // Keyboard dismisses -> container grows back.
    vv.height = 812
    vv.dispatch('resize')
    harness.containerHeight = 720
    triggerResizeObserver()
    vi.advanceTimersByTime(150)
    expect(term.buffer.active.viewportY).toBe(term.buffer.active.baseY)
    insetsController.abort()
  })

  it('refits and preserves scroll on visualViewport resize even without window.resize or ResizeObserver, and cleans up on unmount', async () => {
    const vv = makeVisualViewport(812, 0)
    const { term, insetsController } = await mountPhoneTerminal(vv)

    term.scrollToLine(55)
    const beforeFits = harness.fitCalls

    // Only visualViewport fires resize (no ResizeObserver callback, no window.resize).
    vv.height = 476
    harness.containerHeight = 384
    vv.dispatch('resize')
    vi.advanceTimersByTime(150)

    expect(harness.fitCalls).toBeGreaterThan(beforeFits)
    expect(term.buffer.active.viewportY).toBe(55)

    // Dismiss via visualViewport only.
    vv.height = 812
    harness.containerHeight = 720
    vv.dispatch('resize')
    vi.advanceTimersByTime(150)

    expect(term.buffer.active.viewportY).toBe(55)

    // Unmounting TerminalPanel removes its visualViewport listener via AbortController.
    const countBeforeUnmount = vv.listenerCount('resize')
    renderFn(null, root)
    expect(vv.listenerCount('resize')).toBeLessThan(countBeforeUnmount)
    insetsController.abort()
    expect(vv.listenerCount('resize')).toBe(0)
  })
})
