// unit/terminalIconFont.test.js -- the terminal's icon webfont (MesloLGS NF cut
// down to its Nerd Fonts icons, listed after the text fonts) can finish
// loading after the terminal has drawn. xterm's WebGL renderer caches every
// glyph it rasterised, including the empty boxes drawn before the icons
// arrived, so once the face loads the panel must clear that cache and redraw.
// The face never supplies letters, so the cell size and the tmux size stay.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'

const APP = '../../../internal/web/static/app/'
const CELL = { cols: 80, rows: 24 }
const h = vi.hoisted(() => ({ terms: [], sockets: [], loads: [] }))

describe('TerminalPanel: icon webfont load redraws the terminal', () => {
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
    h.loads.length = 0
    // @xterm/* alias to this stub under Vitest.
    vi.doMock('../helpers/xtermStub.js', async () => {
      class Terminal {
        constructor(opts = {}) {
          this.cols = 0; this.rows = 0; this.refreshes = []; this.atlasClears = 0
          const term = this
          let fontFamily = opts.fontFamily
          this.fontFamilySets = []
          this.options = {
            get fontFamily() { return fontFamily },
            set fontFamily(v) { term.fontFamilySets.push(v); fontFamily = v },
          }
          h.terms.push(this)
          return new Proxy(this, { get: (t, k) => (k in t ? t[k] : () => ({ dispose() {} })) })
        }
        // Patch fit on whichever FitAddon class arrives (as phoneTerminalKeyboardScroll does).
        loadAddon(addon) {
          if (addon && typeof addon.fit === 'function') {
            addon.fit = () => { this.cols = CELL.cols; this.rows = CELL.rows }
          }
        }
        clearTextureAtlas() { this.atlasClears++ }
        refresh(start, end) { this.refreshes.push([start, end]) }
        open() {}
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
    const fontLoad = new Promise((resolve) => { resolveFont = resolve })
    savedFonts = Object.getOwnPropertyDescriptor(document, 'fonts')
    Object.defineProperty(document, 'fonts', {
      configurable: true,
      // ready stays pending, as while another stylesheet's webfont (the page's
      // Google Fonts) is slow or blocked: the redraw must not wait for it.
      value: { load: (...args) => { h.loads.push(args); return fontLoad }, ready: new Promise(() => {}) },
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
    return { resizes, attach, act }
  }

  it('asks for the icon face with an icon as the sample, so unicode-range lets it load', async () => {
    await mount()
    expect(h.loads.length).toBeGreaterThan(0)
    for (const [font, sample] of h.loads) {
      expect(font).toContain('"MesloLGS NF Icons"')
      // A face with unicode-range loads only for text in its range; the
      // default sample is a space.
      const cp = sample?.codePointAt(0)
      expect((cp >= 0xe0a0 && cp <= 0xf8ff) || (cp >= 0xf0001 && cp <= 0xf1af0)).toBe(true)
    }
  })

  it('clears the glyph cache and redraws once the icon face has loaded, keeping the font list and size', async () => {
    const { resizes, attach } = await mount()
    attach()
    await vi.waitFor(() => expect(resizes()).toEqual([{ type: 'resize', ...CELL }]))
    const term = h.terms[0]
    expect(term.atlasClears).toBe(0)
    expect(term.refreshes).toEqual([])

    resolveFont()
    await vi.waitFor(() => expect(term.atlasClears).toBe(1))
    expect(term.refreshes).toEqual([[0, CELL.rows - 1]])
    expect(term.fontFamilySets).toEqual([])
    await new Promise((r) => setTimeout(r, 50))
    expect(resizes()).toEqual([{ type: 'resize', ...CELL }])
  })

  it('does nothing when the font loads after the panel is gone', async () => {
    const { attach, act } = await mount()
    attach()
    const term = h.terms[0]
    act(() => { render(null, root) })
    root = undefined
    resolveFont()
    await new Promise((r) => setTimeout(r, 50))
    expect(term.atlasClears).toBe(0)
    expect(term.refreshes).toEqual([])
  })
})
