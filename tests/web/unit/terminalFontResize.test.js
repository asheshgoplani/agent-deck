// unit/terminalFontResize.test.js -- the terminal webfont (MesloLGS NF) can
// finish loading after tmux is attached. Its glyph metrics differ from the
// fallback font, so the post-load refit changes cols/rows; the panel must
// then send the new size to the server, or tmux keeps drawing at the old one.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'

const APP = '../../../internal/web/static/app/'
const h = vi.hoisted(() => ({ terms: [], sockets: [], fit: { cols: 80, rows: 24 } }))

describe('TerminalPanel: webfont load resizes the attached tmux client', () => {
  let savedFonts
  let savedOffsetWidth
  let savedOffsetHeight
  let resolveFont

  beforeEach(() => {
    vi.resetModules()
    h.terms.length = 0
    h.sockets.length = 0
    h.fit = { cols: 80, rows: 24 }
    // @xterm/* alias to this stub under Vitest.
    vi.doMock('../helpers/xtermStub.js', async () => {
      class Terminal {
        constructor() {
          this.cols = 0; this.rows = 0; this.options = {}; h.terms.push(this)
          return new Proxy(this, { get: (t, k) => (k in t ? t[k] : () => ({ dispose() {} })) })
        }
        // Patch fit on whichever FitAddon class arrives (as phoneTerminalKeyboardScroll does).
        loadAddon(addon) {
          if (addon && typeof addon.fit === 'function') {
            addon.fit = () => { this.cols = h.fit.cols; this.rows = h.fit.rows }
          }
        }
        open() {} focus() {} write() {} attachCustomKeyEventHandler() {} dispose() {}
        onData() { return { dispose() {} } }
        onResize() { return { dispose() {} } }
        onSelectionChange() { return { dispose() {} } }
        registerLinkProvider() { return { dispose() {} } }
        get parser() { return { registerOscHandler: () => ({ dispose() {} }) } }
      }
      return { Terminal, FitAddon: class { fit() {} }, WebglAddon: class { onContextLoss() {} dispose() {} } }
    })
    globalThis.WebSocket = class {
      static OPEN = 1
      constructor(u) { this.url = u; this.readyState = 1; this.sent = []; this.on = {}; h.sockets.push(this) }
      addEventListener(type, fn) { this.on[type] = fn }
      close() {}
      send(msg) { this.sent.push(JSON.parse(msg)) }
    }
    const fontLoad = new Promise((resolve) => { resolveFont = resolve })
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
    if (savedFonts) Object.defineProperty(document, 'fonts', savedFonts)
    else delete document.fonts
    if (savedOffsetWidth) Object.defineProperty(HTMLElement.prototype, 'offsetWidth', savedOffsetWidth)
    else delete HTMLElement.prototype.offsetWidth
    if (savedOffsetHeight) Object.defineProperty(HTMLElement.prototype, 'offsetHeight', savedOffsetHeight)
    else delete HTMLElement.prototype.offsetHeight
    document.body.innerHTML = ''
  })

  it('sends a resize with the refitted size once the font has loaded', async () => {
    const { render, h: ph } = await import('preact')
    const { act } = await import('preact/test-utils')
    const state = await import(APP + 'state.js')
    const { TerminalPanel } = await import(APP + 'TerminalPanel.js')
    state.sessionsSignal.value = [{ id: 'font-1', title: 'font-1', tool: 'shell' }]
    state.selectedIdSignal.value = 'font-1'
    const root = document.createElement('div'); document.body.appendChild(root)
    act(() => { render(ph(TerminalPanel, {}), root) })
    await vi.waitFor(() => expect(h.sockets).toHaveLength(1))

    const ws = h.sockets[0]
    expect(h.terms[0].cols).toBe(80) // the mocked FitAddon ran
    const resizes = () => ws.sent.filter((m) => m.type === 'resize')
    ws.on.open()
    ws.on.message({ data: JSON.stringify({ type: 'status', event: 'terminal_attached' }) })
    await vi.waitFor(() => expect(resizes()).toEqual([{ type: 'resize', cols: 80, rows: 24 }]))

    // The webfont's cell is narrower and shorter than the fallback's.
    h.fit = { cols: 96, rows: 27 }
    resolveFont()
    await vi.waitFor(() => expect(resizes().at(-1)).toEqual({ type: 'resize', cols: 96, rows: 27 }))
    expect(h.terms[0].cols).toBe(96)
    act(() => { render(null, root) })
  })
})
