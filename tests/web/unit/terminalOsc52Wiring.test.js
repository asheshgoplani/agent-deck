// unit/terminalOsc52Wiring.test.js -- WUI-1: `[web] osc52_clipboard` reaches
// the live terminal.
//
// terminalClipboard.test.js pins the gate itself. These pin the two joins
// around it: GET /api/settings `osc52Clipboard` lands in osc52ClipboardSignal
// (applySettings), and TerminalPanel wires its OSC 52 handler to that signal
// and to keypresses and clicks inside its own container.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'

const APP = '../../../internal/web/static/app/'
const b64 = (text) => btoa(String.fromCharCode(...new TextEncoder().encode(text)))

describe('applySettings: osc52Clipboard', () => {
  it('hydrates the signal, defaults to gesture, and maps unknown values to gesture', async () => {
    const state = await import(APP + 'state.js')
    expect(state.osc52ClipboardSignal.value).toBe('gesture')
    state.applySettings({ osc52Clipboard: 'off' })
    expect(state.osc52ClipboardSignal.value).toBe('off')
    state.applySettings({})
    expect(state.osc52ClipboardSignal.value).toBe('off')
    state.applySettings({ osc52Clipboard: 'on' })
    expect(state.osc52ClipboardSignal.value).toBe('on')
    state.applySettings({ osc52Clipboard: 'sometimes' })
    expect(state.osc52ClipboardSignal.value).toBe('gesture')
    state.applySettings({ osc52Clipboard: 'gesture' })
    expect(state.osc52ClipboardSignal.value).toBe('gesture')
  })
})

const h = vi.hoisted(() => ({ terms: [], trustSeam: true }))

describe('TerminalPanel OSC 52 wiring', () => {
  let clipboard
  let savedClipboard

  beforeEach(() => {
    vi.resetModules()
    h.terms.length = 0
    h.trustSeam = true
    // jsdom cannot produce a trusted (isTrusted) event, so by default these
    // tests hand the panel's tracker a predicate that accepts events tagged
    // as user input; the untrusted test below turns the seam off and runs
    // TerminalPanel against the real event.isTrusted check.
    vi.doMock(APP + 'terminalClipboard.js', async (importOriginal) => {
      const real = await importOriginal()
      return {
        ...real,
        trackTerminalGestures: (el, opts = {}) => real.trackTerminalGestures(el, h.trustSeam
          ? { ...opts, trusted: (e) => e.__userInput === true }
          : opts),
      }
    })
    vi.doMock('@xterm/xterm', async () => {
      class Terminal {
        constructor() {
          this.cols = 80; this.rows = 24; this.osc = {}; h.terms.push(this)
          return new Proxy(this, { get: (t, k) => (k in t ? t[k] : () => ({ dispose() {} })) })
        }
        loadAddon() {} focus() {} write() {} attachCustomKeyEventHandler() {}
        open(el) { this.container = el }
        onData() { return { dispose() {} } }
        onResize() { return { dispose() {} } }
        onSelectionChange() { return { dispose() {} } }
        getSelection() { return '' }
        registerLinkProvider() { return { dispose() {} } }
        dispose() {}
        get parser() {
          return { registerOscHandler: (ident, fn) => { this.osc[ident] = fn; return { dispose() {} } } }
        }
        get options() { return {} } set options(_) {}
      }
      return { Terminal, FitAddon: class { fit() {} }, WebglAddon: class { onContextLoss() {} dispose() {} } }
    })
    globalThis.WebSocket = class {
      static OPEN = 1
      constructor(u) { this.url = u; this.readyState = 0 }
      addEventListener() {} close() {} send() {}
    }
    clipboard = { writeText: vi.fn(() => Promise.resolve()) }
    savedClipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
    Object.defineProperty(navigator, 'clipboard', { value: clipboard, configurable: true })
  })

  afterEach(() => {
    vi.useRealTimers()
    if (savedClipboard) Object.defineProperty(navigator, 'clipboard', savedClipboard)
    else delete navigator.clipboard
    document.body.innerHTML = ''
  })

  async function mount() {
    const { render, h: ph } = await import('preact')
    const { act } = await import('preact/test-utils')
    const state = await import(APP + 'state.js')
    const { TerminalPanel } = await import(APP + 'TerminalPanel.js')
    state.sessionsSignal.value = [{ id: 'a', title: 'a' }]
    state.selectedIdSignal.value = 'a'
    const root = document.createElement('div'); document.body.appendChild(root)
    act(() => { render(ph(TerminalPanel, {}), root) })
    await vi.waitFor(() => expect(h.terms.length).toBe(1))
    const term = h.terms[0]
    const inner = document.createElement('textarea')
    term.container.appendChild(inner)
    return { state, term, inner, osc: (text) => term.osc[52](`c;${b64(text)}`) }
  }

  const user = (ev) => { ev.__userInput = true; return ev }
  const keydown = (el) => el.dispatchEvent(user(new KeyboardEvent('keydown', { key: 'y', bubbles: true })))
  const mouse = (el, type) => el.dispatchEvent(user(new MouseEvent(type, { bubbles: true })))
  const written = () => clipboard.writeText.mock.calls.map((c) => c[0])

  it('gesture (the default) writes only after a keypress in the panel, within 2 s', async () => {
    const m = await mount()
    expect(m.state.osc52ClipboardSignal.value).toBe('gesture')
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-01T12:00:00Z'))

    m.osc('no gesture')
    expect(written()).toEqual([])

    keydown(m.inner)
    vi.advanceTimersByTime(1999)
    m.osc('after key')
    expect(written()).toEqual(['after key'])

    keydown(m.inner)
    vi.advanceTimersByTime(2001)
    m.osc('too late')
    expect(written()).toEqual(['after key'])

    // A keypress outside this terminal does not unlock it.
    keydown(document.body)
    m.osc('outside')
    expect(written()).toEqual(['after key'])
  })

  it('follows the live [web] osc52_clipboard value: off drops, on writes', async () => {
    const m = await mount()
    m.state.osc52ClipboardSignal.value = 'off'
    keydown(m.inner)
    m.osc('off write')
    expect(written()).toEqual([])

    m.state.osc52ClipboardSignal.value = 'on'
    m.osc('on write')
    expect(written()).toEqual(['on write'])
    m.state.osc52ClipboardSignal.value = 'gesture'
  })

  it('a drag-select released in the panel more than 2 s after the press still copies', async () => {
    const m = await mount()
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-01T12:00:00Z'))

    mouse(m.inner, 'mousedown')
    vi.advanceTimersByTime(3000)
    mouse(m.inner, 'mousemove')
    mouse(m.inner, 'mouseup')
    m.osc('dragged')
    expect(written()).toEqual(['dragged'])

    // A release outside the panel does not count.
    mouse(m.inner, 'mousedown')
    vi.advanceTimersByTime(3000)
    mouse(document.body, 'mouseup')
    mouse(document.body, 'click')
    m.osc('released outside')
    expect(written()).toEqual(['dragged'])
  })

  it('untrusted synthetic events in the panel do not unlock a write (real isTrusted check)', async () => {
    h.trustSeam = false
    const m = await mount()
    for (const type of ['keydown', 'mousedown', 'pointerdown', 'mouseup', 'pointerup', 'click']) {
      const Ctor = type.startsWith('key') ? KeyboardEvent : MouseEvent
      m.inner.dispatchEvent(new Ctor(type, { bubbles: true }))
    }
    m.osc('forged')
    expect(written()).toEqual([])
  })
})
