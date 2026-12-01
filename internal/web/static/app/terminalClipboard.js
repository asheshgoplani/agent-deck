// terminalClipboard.js -- OSC 52 clipboard writes for the web terminal (#2370).
//
// Programs in a pane copy text by printing OSC 52: ESC ] 52 ; <targets> ;
// <base64 payload> BEL. tmux forwards it (set-clipboard on, and the bridge's
// TERM=xterm-256color advertises the clipboard feature), and Claude Code's own
// fullscreen selection emits it too. xterm.js parses the sequence but has no
// default handler, so without this the copy never left the pane, and only the
// host machine's own pasteboard (via tmux's copy command) ever saw it.
//
// Writes only. A payload of "?" asks the terminal to report the clipboard back
// into the pane; answering that would let anything running in a session read
// the viewer's clipboard, so queries are consumed and never answered. An empty
// or undecodable payload is ignored rather than clearing the clipboard.
//
// WUI-1: a write the viewer did not ask for is a write anything running in a
// pane can make at any time, so `[web] osc52_clipboard` gates it: "off" drops
// every write, "gesture" (the default) allows one only within
// OSC52_GESTURE_WINDOW_MS of a keypress or click inside that same terminal,
// and "on" allows every write (the #2370 behaviour).
//
// No xterm import here: the terminal and the clipboard are passed in, which
// keeps this module unit-testable on its own.

export const OSC52 = 52

// Upper bound on the base64 payload, so a runaway or hostile program cannot
// push an arbitrarily large string into the viewer's clipboard.
export const OSC52_MAX_PAYLOAD = 1024 * 1024

// A write in gesture mode must come within this many ms of a keypress or
// click in the same terminal.
export const OSC52_GESTURE_WINDOW_MS = 2000

// normalizeOsc52Mode maps a `[web] osc52_clipboard` value to "off", "on" or
// "gesture"; anything else (unset, unknown) is "gesture".
export function normalizeOsc52Mode(mode) {
  return mode === 'off' || mode === 'on' ? mode : 'gesture'
}

// trackTerminalGestures records the time of the last keypress or click inside
// element (one terminal's container). Listeners run in the capture phase so a
// key xterm handles and stops from bubbling still counts. Only DOM input
// events count: pane output, and the replies xterm sends for it through
// onData, never do. Listeners go away when signal aborts.
export function trackTerminalGestures(element, { signal } = {}) {
  let last = null
  const mark = () => { last = Date.now() }
  for (const type of ['keydown', 'mousedown', 'pointerdown']) {
    element.addEventListener(type, mark, { capture: true, signal })
  }
  return {
    // recent reports a gesture within windowMs. A clock that moved backwards
    // since the gesture does not count as recent.
    recent(windowMs = OSC52_GESTURE_WINDOW_MS) {
      if (last === null) return false
      const elapsed = Date.now() - last
      return elapsed >= 0 && elapsed <= windowMs
    },
  }
}

// decodeOsc52 returns the text an OSC 52 write carries, or null when the
// sequence is a query, empty, too large, or not valid base64 UTF-8. data is
// everything after "52;", i.e. "<targets>;<payload>".
export function decodeOsc52(data) {
  const sep = data.indexOf(';')
  if (sep < 0) return null
  const payload = data.slice(sep + 1)
  if (!payload || payload === '?' || payload.length > OSC52_MAX_PAYLOAD) return null
  try {
    const binary = atob(payload)
    const bytes = Uint8Array.from(binary, (ch) => ch.charCodeAt(0))
    return new TextDecoder('utf-8', { fatal: true }).decode(bytes)
  } catch (_e) {
    return null
  }
}

// registerOsc52Handler installs the handler on terminal and returns xterm's
// disposable. clipboard defaults to navigator.clipboard, which only exists on
// secure origins (HTTPS or localhost); without it the sequence is dropped. A
// rejected write (no focus, browser policy) is swallowed so it never
// interrupts the terminal. mode returns the live `[web] osc52_clipboard`
// value and is read on every write; gestures is this terminal's
// trackTerminalGestures. Without a tracker, gesture mode drops every write.
export function registerOsc52Handler(terminal, clipboard = globalThis.navigator?.clipboard, { mode = () => 'gesture', gestures = null } = {}) {
  return terminal.parser.registerOscHandler(OSC52, (data) => {
    const text = decodeOsc52(data)
    if (text !== null && clipboard?.writeText && osc52WriteAllowed(normalizeOsc52Mode(mode()), gestures)) {
      clipboard.writeText(text).catch(() => {})
    }
    return true
  })
}

function osc52WriteAllowed(mode, gestures) {
  if (mode === 'on') return true
  if (mode === 'off') return false
  return !!gestures && gestures.recent()
}
