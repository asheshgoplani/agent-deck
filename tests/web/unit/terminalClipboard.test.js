// unit/terminalClipboard.test.js -- OSC 52 clipboard writes (#2370).
//
// Programs in a pane copy by printing OSC 52 with a base64 payload. The web
// terminal must put that text on the browser clipboard, and must never answer
// a "?" query, which would let a pane read the viewer's clipboard.
//
// WUI-1: a write is a clipboard write the viewer did not ask for unless they
// just touched that terminal. `[web] osc52_clipboard` picks off (drop every
// write), gesture (the default: allow a write only within 2 s of a keypress or
// click in the same terminal) or on (every write, the #2370 behaviour).

import { describe, it, expect, vi, afterEach } from 'vitest'

const modulePath = '../../../internal/web/static/app/terminalClipboard.js'

const b64 = (text) => btoa(String.fromCharCode(...new TextEncoder().encode(text)))

// Captures the handler registerOsc52Handler installs, the way xterm's parser
// would call it with everything after "52;".
function fakeTerminal() {
  const terminal = {
    handler: null,
    ident: null,
    parser: {
      registerOscHandler: vi.fn((ident, handler) => {
        terminal.ident = ident
        terminal.handler = handler
        return { dispose: vi.fn() }
      }),
    },
  }
  return terminal
}

const fakeClipboard = () => ({ writeText: vi.fn(() => Promise.resolve()) })

describe('decodeOsc52', () => {
  it('decodes a UTF-8 payload for any selection target', async () => {
    const { decodeOsc52 } = await import(modulePath)
    expect(decodeOsc52(`c;${b64('git status')}`)).toBe('git status')
    expect(decodeOsc52(`;${b64('héllo ✓')}`)).toBe('héllo ✓')
    expect(decodeOsc52(`p;${b64('line 1\nline 2')}`)).toBe('line 1\nline 2')
  })

  it('refuses queries, empty and malformed payloads', async () => {
    const { decodeOsc52 } = await import(modulePath)
    expect(decodeOsc52('c;?')).toBeNull()
    expect(decodeOsc52('c;')).toBeNull()
    expect(decodeOsc52('no-separator')).toBeNull()
    expect(decodeOsc52('c;not base64!')).toBeNull()
    expect(decodeOsc52(`c;${btoa('\xff\xfe')}`)).toBeNull()
  })

  it('refuses a payload over the size cap', async () => {
    const { decodeOsc52, OSC52_MAX_PAYLOAD } = await import(modulePath)
    expect(decodeOsc52(`c;${'A'.repeat(OSC52_MAX_PAYLOAD + 4)}`)).toBeNull()
  })
})

describe('registerOsc52Handler', () => {
  it('registers on OSC 52 and writes decoded text to the clipboard', async () => {
    const { registerOsc52Handler } = await import(modulePath)
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()

    const disposable = registerOsc52Handler(terminal, clipboard, { mode: () => 'on' })

    expect(terminal.ident).toBe(52)
    expect(typeof disposable.dispose).toBe('function')
    expect(terminal.handler(`c;${b64('copied text')}`)).toBe(true)
    expect(clipboard.writeText).toHaveBeenCalledWith('copied text')
  })

  it('consumes a query without reading or writing the clipboard', async () => {
    const { registerOsc52Handler } = await import(modulePath)
    const terminal = fakeTerminal()
    const clipboard = { ...fakeClipboard(), readText: vi.fn() }

    registerOsc52Handler(terminal, clipboard, { mode: () => 'on' })

    expect(terminal.handler('c;?')).toBe(true)
    expect(clipboard.writeText).not.toHaveBeenCalled()
    expect(clipboard.readText).not.toHaveBeenCalled()
  })

  it('survives a missing clipboard and a rejected write', async () => {
    const { registerOsc52Handler } = await import(modulePath)
    const noClipboard = fakeTerminal()
    registerOsc52Handler(noClipboard, undefined, { mode: () => 'on' })
    expect(noClipboard.handler(`c;${b64('x')}`)).toBe(true)

    const rejecting = fakeTerminal()
    const clipboard = { writeText: vi.fn(() => Promise.reject(new Error('not focused'))) }
    registerOsc52Handler(rejecting, clipboard, { mode: () => 'on' })
    expect(rejecting.handler(`c;${b64('x')}`)).toBe(true)
    await Promise.resolve()
    expect(clipboard.writeText).toHaveBeenCalledWith('x')
  })
})

// A terminal element with one nested child, standing in for xterm's helper
// textarea and screen inside the panel container.
function terminalElement() {
  const el = document.createElement('div')
  const child = document.createElement('textarea')
  el.appendChild(child)
  document.body.appendChild(el)
  return { el, child }
}

// Only trusted events (event.isTrusted, i.e. real user input) may unlock a
// write. jsdom marks every dispatchEvent() event untrusted and the flag cannot
// be forged, so these tests stand in for real input by tagging an event and
// handing the tracker a predicate that accepts the tag (the `trusted` seam).
// The default predicate, event.isTrusted === true, is pinned separately.
const asUser = (event) => { event.__userInput = true; return event }
const testTrusted = (event) => event.__userInput === true
// trackerFactory is the imported trackTerminalGestures; each test sets it.
let trackerFactory = null
const tracker = (el, opts = {}) => trackerFactory(el, { trusted: testTrusted, ...opts })
const userEvent = (target, type, init = {}) => {
  const Ctor = type.startsWith('key') ? KeyboardEvent : (type.startsWith('pointer') && globalThis.PointerEvent ? PointerEvent : MouseEvent)
  return target.dispatchEvent(asUser(new Ctor(type, { bubbles: true, ...init })))
}
const key = (target) => userEvent(target, 'keydown', { key: 'y' })
const click = (target) => userEvent(target, 'mousedown')

describe('normalizeOsc52Mode', () => {
  it('keeps off, gesture and on, and maps anything else to gesture', async () => {
    const { normalizeOsc52Mode } = await import(modulePath)
    expect(normalizeOsc52Mode('off')).toBe('off')
    expect(normalizeOsc52Mode('gesture')).toBe('gesture')
    expect(normalizeOsc52Mode('on')).toBe('on')
    expect(normalizeOsc52Mode('')).toBe('gesture')
    expect(normalizeOsc52Mode(undefined)).toBe('gesture')
    expect(normalizeOsc52Mode('always')).toBe('gesture')
  })
})

describe('osc52_clipboard modes', () => {
  afterEach(() => { vi.useRealTimers(); document.body.innerHTML = '' })

  it('off drops every write, even right after a keypress', async () => {
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    const { el, child } = terminalElement()
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()
    registerOsc52Handler(terminal, clipboard, { mode: () => 'off', gestures: tracker(el) })

    key(child)
    expect(terminal.handler(`c;${b64('secret')}`)).toBe(true)
    click(child)
    expect(terminal.handler(`c;${b64('secret')}`)).toBe(true)
    expect(clipboard.writeText).not.toHaveBeenCalled()
  })

  it('on writes with no gesture at all', async () => {
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    const { el } = terminalElement()
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()
    registerOsc52Handler(terminal, clipboard, { mode: () => 'on', gestures: tracker(el) })

    expect(terminal.handler(`c;${b64('copied')}`)).toBe(true)
    expect(clipboard.writeText).toHaveBeenCalledWith('copied')
  })

  it('gesture is the default and drops a write with no recent gesture', async () => {
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    const { el } = terminalElement()
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()
    registerOsc52Handler(terminal, clipboard, { gestures: tracker(el) })

    expect(terminal.handler(`c;${b64('unasked')}`)).toBe(true)
    expect(clipboard.writeText).not.toHaveBeenCalled()

    // No tracker at all: gesture mode has nothing to go on and drops.
    const bare = fakeTerminal()
    registerOsc52Handler(bare, clipboard)
    expect(bare.handler(`c;${b64('unasked')}`)).toBe(true)
    expect(clipboard.writeText).not.toHaveBeenCalled()
  })

  it('gesture allows a write after a keypress or a click in that terminal', async () => {
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    const { el, child } = terminalElement()
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()
    registerOsc52Handler(terminal, clipboard, { mode: () => 'gesture', gestures: tracker(el) })

    key(child)
    terminal.handler(`c;${b64('after key')}`)
    click(child)
    terminal.handler(`c;${b64('after click')}`)
    expect(clipboard.writeText.mock.calls).toEqual([['after key'], ['after click']])
  })

  it('a keypress xterm stops from bubbling still counts (capture phase)', async () => {
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    const { el, child } = terminalElement()
    child.addEventListener('keydown', (e) => e.stopPropagation())
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()
    registerOsc52Handler(terminal, clipboard, { mode: () => 'gesture', gestures: tracker(el) })

    key(child)
    terminal.handler(`c;${b64('handled key')}`)
    expect(clipboard.writeText).toHaveBeenCalledWith('handled key')
  })

  it('reads the mode at write time, so a settings change applies to an open terminal', async () => {
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    const { el } = terminalElement()
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()
    let mode = 'off'
    registerOsc52Handler(terminal, clipboard, { mode: () => mode, gestures: tracker(el) })

    terminal.handler(`c;${b64('one')}`)
    mode = 'on'
    terminal.handler(`c;${b64('two')}`)
    expect(clipboard.writeText.mock.calls).toEqual([['two']])
  })

  it('a query stays unanswered in every mode', async () => {
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    for (const mode of ['off', 'gesture', 'on']) {
      const { el, child } = terminalElement()
      const terminal = fakeTerminal()
      const clipboard = { ...fakeClipboard(), readText: vi.fn() }
      registerOsc52Handler(terminal, clipboard, { mode: () => mode, gestures: tracker(el) })
      key(child)
      expect(terminal.handler('c;?')).toBe(true)
      expect(clipboard.writeText).not.toHaveBeenCalled()
      expect(clipboard.readText).not.toHaveBeenCalled()
    }
  })
})

describe('osc52_clipboard gesture window', () => {
  afterEach(() => { vi.useRealTimers(); document.body.innerHTML = '' })

  it('allows a write 1999 ms after a keypress and drops one 2001 ms after', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-01T12:00:00Z'))
    const { registerOsc52Handler, trackTerminalGestures, OSC52_GESTURE_WINDOW_MS } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    expect(OSC52_GESTURE_WINDOW_MS).toBe(2000)
    const { el, child } = terminalElement()
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()
    registerOsc52Handler(terminal, clipboard, { mode: () => 'gesture', gestures: tracker(el) })

    key(child)
    vi.advanceTimersByTime(1999)
    terminal.handler(`c;${b64('in time')}`)
    expect(clipboard.writeText.mock.calls).toEqual([['in time']])

    key(child)
    vi.advanceTimersByTime(2001)
    terminal.handler(`c;${b64('too late')}`)
    expect(clipboard.writeText.mock.calls).toEqual([['in time']])
  })

  it('the same edge holds for a click', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-01T12:00:00Z'))
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    const { el, child } = terminalElement()
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()
    registerOsc52Handler(terminal, clipboard, { mode: () => 'gesture', gestures: tracker(el) })

    click(child)
    vi.advanceTimersByTime(1999)
    terminal.handler(`c;${b64('in time')}`)
    click(child)
    vi.advanceTimersByTime(2001)
    terminal.handler(`c;${b64('too late')}`)
    expect(clipboard.writeText.mock.calls).toEqual([['in time']])
  })

  it('a gesture in another terminal panel does not count', async () => {
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    const a = terminalElement()
    const b = terminalElement()
    const termA = fakeTerminal()
    const termB = fakeTerminal()
    const clipboard = fakeClipboard()
    registerOsc52Handler(termA, clipboard, { mode: () => 'gesture', gestures: tracker(a.el) })
    registerOsc52Handler(termB, clipboard, { mode: () => 'gesture', gestures: tracker(b.el) })

    key(a.child)
    click(a.child)
    termB.handler(`c;${b64('from b')}`)
    expect(clipboard.writeText).not.toHaveBeenCalled()
    termA.handler(`c;${b64('from a')}`)
    expect(clipboard.writeText.mock.calls).toEqual([['from a']])
  })

  it('pane output and the data xterm generates for it do not count as a gesture', async () => {
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    const { el } = terminalElement()
    const terminal = fakeTerminal()
    // xterm fires onData for replies it makes to pane output (device
    // attributes, cursor reports) as well as for typing; neither the output
    // nor those replies may unlock a write.
    const dataListeners = []
    terminal.onData = vi.fn((fn) => { dataListeners.push(fn); return { dispose: vi.fn() } })
    terminal.write = vi.fn()
    const clipboard = fakeClipboard()
    registerOsc52Handler(terminal, clipboard, { mode: () => 'gesture', gestures: tracker(el) })

    terminal.write('\x1b[c')
    for (const fn of dataListeners) fn('\x1b[?1;2c')
    el.dispatchEvent(new Event('input', { bubbles: true }))
    el.dispatchEvent(new Event('focus'))
    terminal.handler(`c;${b64('first')}`)
    terminal.handler(`c;${b64('second')}`)
    expect(clipboard.writeText).not.toHaveBeenCalled()
  })

  it('stops tracking when the abort signal fires', async () => {
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    const { el, child } = terminalElement()
    const controller = new AbortController()
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()
    registerOsc52Handler(terminal, clipboard, {
      mode: () => 'gesture',
      gestures: tracker(el, { signal: controller.signal }),
    })
    controller.abort()
    key(child)
    terminal.handler(`c;${b64('after dispose')}`)
    expect(clipboard.writeText).not.toHaveBeenCalled()
  })
})

describe('osc52_clipboard gesture: release and click (drag-select)', () => {
  afterEach(() => { vi.useRealTimers(); document.body.innerHTML = '' })

  // tmux mouse mode and Claude Code copy when a drag-select is RELEASED. A
  // careful selection can take longer than the 2 s window measured from the
  // press, so the release itself must count as a gesture.
  for (const release of [['mouseup'], ['pointerup'], ['mouseup', 'click'], ['click']]) {
    it(`press, more than 2 s, ${release.join('+')}, write => allowed`, async () => {
      vi.useFakeTimers()
      vi.setSystemTime(new Date('2026-12-01T12:00:00Z'))
      const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
      trackerFactory = trackTerminalGestures
      const { el, child } = terminalElement()
      const terminal = fakeTerminal()
      const clipboard = fakeClipboard()
      registerOsc52Handler(terminal, clipboard, { mode: () => 'gesture', gestures: tracker(el) })

      userEvent(child, 'mousedown')
      userEvent(child, 'pointerdown')
      vi.advanceTimersByTime(3000)
      userEvent(child, 'mousemove')
      for (const type of release) userEvent(child, type)
      terminal.handler(`c;${b64('long selection')}`)
      expect(clipboard.writeText.mock.calls).toEqual([['long selection']])
    })
  }

  it('the release edge is the same 2 s window', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-01T12:00:00Z'))
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    const { el, child } = terminalElement()
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()
    registerOsc52Handler(terminal, clipboard, { mode: () => 'gesture', gestures: tracker(el) })

    userEvent(child, 'mouseup')
    vi.advanceTimersByTime(2001)
    terminal.handler(`c;${b64('too late')}`)
    expect(clipboard.writeText).not.toHaveBeenCalled()
  })

  it('a release outside the terminal container does not count', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-01T12:00:00Z'))
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    const { el, child } = terminalElement()
    const other = terminalElement()
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()
    registerOsc52Handler(terminal, clipboard, { mode: () => 'gesture', gestures: tracker(el) })

    userEvent(child, 'mousedown')
    vi.advanceTimersByTime(3000)
    for (const type of ['mouseup', 'pointerup', 'click']) {
      userEvent(document.body, type)
      userEvent(other.child, type)
    }
    terminal.handler(`c;${b64('released elsewhere')}`)
    expect(clipboard.writeText).not.toHaveBeenCalled()
  })

  it('keyup, mousemove, wheel and focus still do not count', async () => {
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    const { el, child } = terminalElement()
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()
    registerOsc52Handler(terminal, clipboard, { mode: () => 'gesture', gestures: tracker(el) })

    userEvent(child, 'keyup', { key: 'y' })
    userEvent(child, 'mousemove')
    child.dispatchEvent(asUser(new WheelEvent('wheel', { bubbles: true })))
    child.dispatchEvent(asUser(new FocusEvent('focus')))
    terminal.handler(`c;${b64('no gesture')}`)
    expect(clipboard.writeText).not.toHaveBeenCalled()
  })
})

describe('osc52_clipboard gesture: only trusted (real user) events count', () => {
  afterEach(() => { vi.useRealTimers(); document.body.innerHTML = '' })

  it('an untrusted synthetic event does not unlock a write', async () => {
    const { registerOsc52Handler, trackTerminalGestures } = await import(modulePath)
    trackerFactory = trackTerminalGestures
    const { el, child } = terminalElement()
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()
    registerOsc52Handler(terminal, clipboard, { mode: () => 'gesture', gestures: tracker(el) })

    // Same events a page script could dispatch, without the user tag.
    for (const type of ['keydown', 'mousedown', 'pointerdown', 'mouseup', 'pointerup', 'click']) {
      const Ctor = type.startsWith('key') ? KeyboardEvent : MouseEvent
      child.dispatchEvent(new Ctor(type, { bubbles: true }))
    }
    terminal.handler(`c;${b64('forged')}`)
    expect(clipboard.writeText).not.toHaveBeenCalled()

    // The same tracker still unlocks on real input.
    key(child)
    terminal.handler(`c;${b64('real')}`)
    expect(clipboard.writeText.mock.calls).toEqual([['real']])
  })

  it('by default a gesture counts only when event.isTrusted is true', async () => {
    const { registerOsc52Handler, trackTerminalGestures, isTrustedGesture } = await import(modulePath)
    expect(isTrustedGesture({ isTrusted: true })).toBe(true)
    expect(isTrustedGesture({ isTrusted: false })).toBe(false)
    expect(isTrustedGesture({})).toBe(false)
    expect(isTrustedGesture({ isTrusted: 'true' })).toBe(false)

    // No predicate passed: jsdom's dispatchEvent() events are untrusted, as a
    // page script's would be in a browser, so none of them unlocks a write.
    const { el, child } = terminalElement()
    const terminal = fakeTerminal()
    const clipboard = fakeClipboard()
    registerOsc52Handler(terminal, clipboard, { mode: () => 'gesture', gestures: trackTerminalGestures(el) })
    for (const type of ['keydown', 'mousedown', 'pointerdown', 'mouseup', 'pointerup', 'click']) {
      const ev = new (type.startsWith('key') ? KeyboardEvent : MouseEvent)(type, { bubbles: true })
      expect(ev.isTrusted).toBe(false)
      asUser(ev)
      child.dispatchEvent(ev)
    }
    terminal.handler(`c;${b64('forged')}`)
    expect(clipboard.writeText).not.toHaveBeenCalled()
  })
})
