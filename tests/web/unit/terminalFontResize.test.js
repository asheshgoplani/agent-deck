// unit/terminalFontResize.test.js -- the terminal webfont (MesloLGS NF) can
// finish loading after the terminal opened. Its cell is smaller than the
// fallback font's, so once it loads the panel must make xterm measure the
// cell again, refit, and send the new size to the server, or tmux keeps
// drawing at the old one.
//
// The stub Terminal behaves like xterm.js 6.0.0's CharSizeService: it measures
// the cell in open() and again only when the fontFamily option really changes
// (xterm has no document.fonts listener), and fit() uses that measurement.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'

const APP = '../../../internal/web/static/app/'
const MESLO_CELL = { cols: 96, rows: 27 }
const FALLBACK_CELL = { cols: 80, rows: 24 }
const h = vi.hoisted(() => ({ terms: [], sockets: [], fontLoaded: false }))

describe('TerminalPanel: webfont load resizes the attached tmux client', () => {
  let savedFonts
  let savedWebSocket
  let savedOffsetWidth
  let savedOffsetHeight
  let resolveFont
  let root
  let render

  beforeEach(() => {
    vi.resetModules()
    h.terms.length = 0
    h.sockets.length = 0
    h.fontLoaded = false
    // @xterm/* alias to this stub under Vitest.
    vi.doMock('../helpers/xtermStub.js', async () => {
      class Terminal {
        constructor(opts = {}) {
          this.cols = 0; this.rows = 0; this.cell = null; this.refreshes = 0
          const term = this
          let fontFamily = opts.fontFamily
          this.fontFamilySets = []
          this.options = {
            get fontFamily() { return fontFamily },
            set fontFamily(v) {
              term.fontFamilySets.push(v)
              if (v === fontFamily) return // xterm ignores an unchanged value
              fontFamily = v
              if (term.cell) term.measure()
            },
          }
          h.terms.push(this)
          return new Proxy(this, { get: (t, k) => (k in t ? t[k] : () => ({ dispose() {} })) })
        }
        measure() {
          this.cell = h.fontLoaded && String(this.options.fontFamily).includes('MesloLGS NF') ? MESLO_CELL : FALLBACK_CELL
        }
        // Patch fit on whichever FitAddon class arrives (as phoneTerminalKeyboardScroll does).
        loadAddon(addon) {
          if (addon && typeof addon.fit === 'function') {
            addon.fit = () => { const c = this.cell || FALLBACK_CELL; this.cols = c.cols; this.rows = c.rows }
          }
        }
        refresh() { this.refreshes++ }
        open() { this.measure() }
        focus() {} write() {} attachCustomKeyEventHandler() {} dispose() {}
        onData() { return { dispose() {} } }
        onResize() { return { dispose() {} } }
        onSelectionChange() { return { dispose() {} } }
        registerLinkProvider() { return { dispose() {} } }
        get parser() { return { registerOscHandler: () => ({ dispose() {} }) } }
      }
      return { Terminal, FitAddon: class { fit() {} }, WebglAddon: class { onContextLoss() {} dispose() {} } }
    })
    savedWebSocket = globalThis.WebSocket
    globalThis.WebSocket = class {
      static OPEN = 1
      constructor(u) { this.url = u; this.readyState = 1; this.sent = []; this.on = {}; h.sockets.push(this) }
      addEventListener(type, fn) { this.on[type] = fn }
      close() {}
      send(msg) { this.sent.push(JSON.parse(msg)) }
    }
    const fontLoad = new Promise((resolve) => { resolveFont = () => { h.fontLoaded = true; resolve() } })
    savedFonts = Object.getOwnPropertyDescriptor(document, 'fonts')
    Object.defineProperty(document, 'fonts', {
      configurable: true,
      value: { load: () => fontLoad, ready: fontLoad },
    })
    savedOffsetWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'offsetWidth')
    savedOffsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'offsetHeight')
    Object.defineProperty(HTMLElement.prototype, 'offsetWidth', { configurable: true, get: () => 800 })
    Object.defineProperty(HTMLElement.prototype, 'offsetHeight', { configurable: true, get: () => 480 })
  })

  afterEach(() => {
    if (root && render) render(null, root)
    root = undefined
    globalThis.WebSocket = savedWebSocket
    if (savedFonts) Object.defineProperty(document, 'fonts', savedFonts)
    else delete document.fonts
    if (savedOffsetWidth) Object.defineProperty(HTMLElement.prototype, 'offsetWidth', savedOffsetWidth)
    else delete HTMLElement.prototype.offsetWidth
    if (savedOffsetHeight) Object.defineProperty(HTMLElement.prototype, 'offsetHeight', savedOffsetHeight)
    else delete HTMLElement.prototype.offsetHeight
    document.body.innerHTML = ''
  })

  async function mount() {
    const preact = await import('preact')
    render = preact.render
    const { act } = await import('preact/test-utils')
    const state = await import(APP + 'state.js')
    const { TerminalPanel } = await import(APP + 'TerminalPanel.js')
    state.sessionsSignal.value = [{ id: 'font-1', title: 'font-1', tool: 'shell' }]
    state.selectedIdSignal.value = 'font-1'
    root = document.createElement('div'); document.body.appendChild(root)
    act(() => { render(preact.h(TerminalPanel, {}), root) })
    await vi.waitFor(() => expect(h.sockets).toHaveLength(1))
    const ws = h.sockets[0]
    const resizes = () => ws.sent.filter((m) => m.type === 'resize')
    const attach = () => {
      ws.on.open()
      ws.on.message({ data: JSON.stringify({ type: 'status', event: 'terminal_attached' }) })
    }
    return { ws, resizes, attach, act }
  }

  it('measures the cell again and sends the refitted size once the font has loaded', async () => {
    const { resizes, attach } = await mount()
    expect(h.terms[0].cols).toBe(FALLBACK_CELL.cols)
    attach()
    await vi.waitFor(() => expect(resizes()).toEqual([{ type: 'resize', ...FALLBACK_CELL }]))

    resolveFont()
    await vi.waitFor(() => expect(resizes().at(-1)).toEqual({ type: 'resize', ...MESLO_CELL }))
    expect(h.terms[0].cols).toBe(MESLO_CELL.cols)
    expect(h.terms[0].options.fontFamily).toMatch(/^'MesloLGS NF', /)
  })

  it('keeps the webfont size when the font was already loaded', async () => {
    resolveFont() // as in a browser that has the font cached: load() settles at once
    const { resizes, attach } = await mount()
    expect(h.terms[0].cols).toBe(MESLO_CELL.cols)
    await new Promise((r) => setTimeout(r, 50)) // let the post-load step run
    expect(h.terms[0].options.fontFamily).toMatch(/^'MesloLGS NF', /)
    expect(h.terms[0].cols).toBe(MESLO_CELL.cols)
    attach()
    await vi.waitFor(() => expect(resizes().at(-1)).toEqual({ type: 'resize', ...MESLO_CELL }))
  })

  it('sends no resize before tmux is attached, then the webfont size after it', async () => {
    const { resizes, attach } = await mount()
    resolveFont()
    await vi.waitFor(() => expect(h.terms[0].cols).toBe(MESLO_CELL.cols))
    await new Promise((r) => setTimeout(r, 50))
    expect(resizes()).toEqual([])
    attach()
    await vi.waitFor(() => expect(resizes().at(-1)).toEqual({ type: 'resize', ...MESLO_CELL }))
  })

  it('does nothing when the font loads after the panel is gone', async () => {
    const { ws, resizes, attach, act } = await mount()
    attach()
    await vi.waitFor(() => expect(resizes()).toHaveLength(1))
    const term = h.terms[0]
    const sets = term.fontFamilySets.length
    const refreshes = term.refreshes
    act(() => { render(null, root) })
    root = undefined
    resolveFont()
    await new Promise((r) => setTimeout(r, 50))
    expect(term.fontFamilySets).toHaveLength(sets)
    expect(term.refreshes).toBe(refreshes)
    expect(ws.sent.filter((m) => m.type === 'resize')).toHaveLength(1)
  })
})
