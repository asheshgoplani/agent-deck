// TerminalPanel.js -- Preact component wrapping xterm.js 6.0.0 terminal lifecycle
// Ports createTerminalUI, connectWS from app.js (touch handling: terminalTouch.js)
import { html } from 'htm/preact'
import { useEffect, useRef, useCallback, useState } from 'preact/hooks'
import { effect } from '@preact/signals'
import { selectedIdSignal, sessionsSignal, authTokenSignal, wsStateSignal, readOnlySignal, osc52ClipboardSignal, remoteControlEnabledSignal } from './state.js'
import { apiFetch } from './api.js'
import { EmptyStateDashboard } from './EmptyStateDashboard.js'
import { terminalKeymap } from './terminalKeys.js'
import { createPasteHandler } from './terminalPaste.js'
import { installTerminalTouch } from './terminalTouch.js'
import { fitPreservingScroll } from './terminalFit.js'
import { registerOsc52Handler, trackTerminalGestures } from './terminalClipboard.js'
import { createTerminalLinkHandler, createPlainUrlLinkProvider, installModifierClickLinks } from './terminalLinks.js'
import {
  observeSession, shouldReattach, sessionStartedSignal, noteSessionStarted,
  wakeTerminalConnection, clearTerminalPongTimer,
} from './terminalReconnect.js'
import { parseRemoteSessionKey } from './phoneList.js'

// xterm and its addons are ~145 KB gzipped and only needed once a session is
// selected, so they load on demand instead of in the first-paint payload (the
// page is under the total-byte-weight budget in .lighthouserc.json). All three
// resolve together, before the Terminal is built, so the WebGL renderer is
// attached on first paint exactly as when they were static imports.
let xtermModules = null
function loadXterm() {
  if (!xtermModules) {
    xtermModules = Promise.all([
      import('@xterm/xterm'), import('@xterm/addon-fit'), import('@xterm/addon-webgl'),
    ]).then(([x, f, w]) => ({ Terminal: x.Terminal, FitAddon: f.FitAddon, WebglAddon: w.WebglAddon }))
    xtermModules.catch(() => { xtermModules = null })
  }
  return xtermModules
}

// Mobile detection: pointer:coarse for touch devices
function isMobileDevice() {
  return typeof window.matchMedia === 'function' &&
    window.matchMedia('(pointer: coarse)').matches
}

// Build WebSocket URL for a local or remote session (same pattern as app.js wsURLForSession)
function wsURLForSession(sessionId, token, ignoreSize) {
  const wsProto = window.location.protocol === 'https:' ? 'wss' : 'ws'
  const remote = parseRemoteSessionKey(sessionId)
  const wsPath = remote
    ? '/ws/remotes/' + encodeURIComponent(remote.remoteName) + '/sessions/' + encodeURIComponent(remote.sessionId)
    : '/ws/session/' + encodeURIComponent(sessionId)
  const url = new URL(wsProto + '://' + window.location.host + wsPath)
  // A phone attaches with ignore-size so it never shrinks the shared window.
  if (ignoreSize) url.searchParams.set('ignore-size', '1')
  if (token) url.searchParams.set('token', token)
  return url.toString()
}

// The terminal webfont goes first so Powerline and Nerd Font glyphs render;
// the rest is the list from before it was bundled.
const TERMINAL_FONT_FAMILY = "'MesloLGS NF', 'IBM Plex Mono', Menlo, Consolas, monospace"
const TERMINAL_FONT_FALLBACK = "'IBM Plex Mono', Menlo, Consolas, monospace"

export function TerminalPanel({ visible = true } = {}) {
  const containerRef = useRef(null)
  const ctxRef = useRef(null)  // { terminal, fitAddon, ws, resizeObserver, controller, decoder, reconnectTimer, reconnectAttempt, wsReconnectEnabled, terminalAttached }
  const sessionId = selectedIdSignal.value
  const remoteBlocked = !!parseRemoteSessionKey(sessionId) && !remoteControlEnabledSignal.value
  // A remote socket holds one of the remote host's few terminal slots, so a
  // remote session waits for its first attach until the pane says it is
  // visible (TerminalPane also holds it back while j/k left the row unopened).
  // Once attached it stays false, so tab switches never tear the live socket down.
  const deferRemoteAttach = !visible && !!parseRemoteSessionKey(sessionId) && ctxRef.current?.sessionId !== sessionId
  // #782: terminal-fatal errors (e.g. TMUX_SESSION_NOT_FOUND) render as a
  // banner overlay rather than a `[error:CODE]` line on every WS reconnect.
  // null when there's no fatal error; an object { code, message, hint }
  // when one has been signalled by the server.
  const [fatalError, setFatalError] = useState(null)
  // #782 (codex review): bumping reconnectKey forces the main useEffect to
  // tear down the disabled-reconnect ctx and rebuild a fresh terminal +
  // WebSocket. Without this, after the user clicks "Restart session" the
  // banner clears but ctx.wsReconnectEnabled is stuck at false from the
  // earlier TMUX_SESSION_NOT_FOUND, and the terminal never reattaches.
  const [reconnectKey, setReconnectKey] = useState(0)

  // Signal vanilla app.js to suppress its terminal path while TerminalPanel is mounted
  useEffect(() => {
    window.__preactTerminalActive = true
    return () => { window.__preactTerminalActive = false }
  }, [])

  // Cleanup function: dispose terminal, close WS, remove observers.
  // PERF-E: a single controller.abort() detaches every event listener
  // registered inside the main useEffect (5 touch incl. the tap mousedown guard, 1 window
  // resize, 4 ws).
  const cleanup = useCallback(() => {
    const ctx = ctxRef.current
    if (!ctx) return
    if (ctx.reconnectTimer) clearTimeout(ctx.reconnectTimer)
    clearTerminalPongTimer(ctx)
    if (ctx.ws) { ctx.ws.close(); ctx.ws = null }
    if (ctx.resizeObserver) ctx.resizeObserver.disconnect()
    if (ctx.controller) ctx.controller.abort()
    if (ctx.terminal) ctx.terminal.dispose()
    ctxRef.current = null
    wsStateSignal.value = 'disconnected'
  }, [])

  useEffect(() => {
    if (!containerRef.current || !sessionId) {
      cleanup()
      setFatalError(null)
      return
    }
    if (remoteBlocked) {
      cleanup()
      setFatalError({
        code: 'REMOTE_CONTROL_DISABLED',
        message: 'Remote terminal control is off.',
        hint: 'Set [web] remote_control = true in config.toml to open remote terminals.',
      })
      return
    }
    if (deferRemoteAttach) {
      cleanup()
      // The previous session's banner (and its Reconnect) do not apply to this row.
      setFatalError(null)
      return
    }

    // Prevent double-init. Both sessionId AND reconnectKey are part of
    // the identity: bumping reconnectKey (after a successful Restart from
    // the #782 fatal banner) forces a fresh terminal + ws even though
    // sessionId is unchanged.
    if (
      ctxRef.current &&
      ctxRef.current.sessionId === sessionId &&
      ctxRef.current.reconnectKey === reconnectKey
    ) return
    cleanup()
    // #782: a fresh session connection clears any prior fatal banner.
    setFatalError(null)

    let cancelled = false
    let teardown = null
    loadXterm().then(({ Terminal, FitAddon, WebglAddon }) => {
      if (cancelled) return
      teardown = start(Terminal, FitAddon, WebglAddon)
    }, () => {
      // The chunk fetch failed (offline, server restart, new deploy). loadXterm
      // already dropped its cached rejection, so Retry really re-fetches.
      if (cancelled) return
      setFatalError({
        loadFailed: true,
        message: 'The terminal code could not be downloaded.',
        hint: 'Check your connection, then retry.',
      })
    })
    return () => {
      cancelled = true
      if (teardown) teardown()
    }

    function start(Terminal, FitAddon, WebglAddon) {
    const container = containerRef.current
    const token = authTokenSignal.value
    const mobile = isMobileDevice()
    // macOS gates the Cmd/Option line-editing remaps (terminalKeymap); other
    // platforms keep their native Home/End/Ctrl-arrow behavior untouched.
    const isMac = /mac/i.test(navigator.platform || '') || /mac/i.test(navigator.userAgent || '')

    const linkHandler = createTerminalLinkHandler()

    // Create Terminal
    const terminal = new Terminal({
      convertEol: false,
      cursorBlink: !mobile,
      disableStdin: false,
      fontFamily: TERMINAL_FONT_FAMILY,
      fontSize: 13,
      // Issue #1682: replaces xterm's built-in OSC-8 activate handler, which
      // confirms on every link. Ours skips the confirm for `[web]
      // trusted_domains` hosts and honors `confirm_link_open`.
      linkHandler,
      // Issue #2372: on macOS, Option-drag makes a native selection past an
      // app's mouse capture (Claude Code, tmux `mouse on`), matching iTerm2 and
      // Terminal.app. xterm defaults this off, which leaves no modifier that
      // can select text in those sessions on a Mac.
      macOptionClickForcesSelection: true,
      scrollback: 10000,
      theme: {
        // Match .term-frame so the viewport doesn't look like a tinted patch.
        background: '#0b0f1a',
        foreground: '#d9e2ec',
        cursor: '#9ecbff',
      },
    })

    const fitAddon = new FitAddon()
    terminal.loadAddon(fitAddon)
    terminal.open(container)

    // Issue #2372: copy a selection as it is made, like iTerm2's copy-on-select.
    // An empty selection is skipped so a stray click never clears the
    // clipboard, and navigator.clipboard is absent on plain-http origins other
    // than localhost, where this quietly does nothing.
    terminal.onSelectionChange(() => {
      const text = terminal.getSelection()
      if (text && navigator.clipboard?.writeText) {
        navigator.clipboard.writeText(text).catch(() => {})
      }
    })

    // WebGL renderer with canvas fallback
    try {
      const webglAddon = new WebglAddon()
      webglAddon.onContextLoss(() => {
        webglAddon.dispose()
        // CanvasAddon loaded as UMD global from <script src="/static/vendor/addon-canvas.js">
        if (typeof window.CanvasAddon !== 'undefined') {
          terminal.loadAddon(new window.CanvasAddon.CanvasAddon())
        }
        // xterm DOM renderer is the final fallback (built-in, always available)
      })
      terminal.loadAddon(webglAddon)
    } catch (_e) {
      // WebGL not available, try canvas
      if (typeof window.CanvasAddon !== 'undefined') {
        try {
          terminal.loadAddon(new window.CanvasAddon.CanvasAddon())
        } catch (_e2) { /* DOM renderer fallback */ }
      }
    }

    if (container.offsetWidth && container.offsetHeight) {
      fitPreservingScroll(terminal, fitAddon)
    }

    // PERF-E: single AbortController for every listener registered in this
    // effect. Calling controller.abort() in the cleanup detaches all 8
    // listeners in one call -- replaces the previously incomplete manual
    // cleanup that only removed touchstart.
    const controller = new AbortController()

    // PERF-D: hint the browser to preload the WebGL addon in parallel with
    // the WebSocket open. loadXterm() (top of this file) does the actual
    // load, before the Terminal exists, so there is no renderer switch FOUC
    // or tmux byte race; this tag only nudges an early fetch. Desktop only
    // (mobile skips WebGL).
    // The preload <link> is bound to controller.signal so it is removed
    // when the terminal unmounts, preventing stale tags from accumulating
    // across session reconnects.
    if (!mobile && typeof document !== 'undefined') {
      const preloadLink = document.createElement('link')
      preloadLink.rel = 'preload'
      preloadLink.as = 'script'
      preloadLink.crossOrigin = 'anonymous'
      preloadLink.href = '/static/vendor/addon-webgl.mjs'
      document.head.appendChild(preloadLink)
      controller.signal.addEventListener('abort', () => {
        if (preloadLink.parentNode) preloadLink.parentNode.removeChild(preloadLink)
      })
    }

    // Context object for this session
    const ctx = {
      sessionId,
      reconnectKey, // #782: stamp the key so the double-init guard can detect a forced reconnect
      terminal,
      fitAddon,
      ws: null,
      resizeObserver: null,
      controller,
      decoder: new TextDecoder(),
      reconnectTimer: null,
      pongTimer: null,
      pingsOutstanding: 0,
      reconnectAttempt: 0,
      wsReconnectEnabled: true,
      terminalAttached: false,
    }
    ctxRef.current = ctx

    // Resize observer with debounce
    let resizeTimer = null
    function scheduleFitAndResize(delayMs) {
      clearTimeout(resizeTimer)
      resizeTimer = setTimeout(() => {
        if (!container.offsetWidth || !container.offsetHeight) return
        fitPreservingScroll(terminal, fitAddon)
        const { cols, rows } = terminal
        if (cols >= 10 && rows >= 3 && ctx.ws && ctx.ws.readyState === WebSocket.OPEN && ctx.terminalAttached) {
          ctx.ws.send(JSON.stringify({ type: 'resize', cols, rows }))
        }
      }, delayMs)
    }

    // Once the self-hosted MesloLGS NF webfont has loaded, make xterm measure
    // the cell again, redraw and refit, and tell tmux the new size. xterm 6
    // measures the cell only in open() and when fontFamily really changes (it
    // has no document.fonts listener), so set the list away and back. Await
    // document.fonts.load() explicitly: document.fonts.ready can already be
    // resolved during SPA navigation before the webfont decodes.
    if (typeof document !== 'undefined' && document.fonts) {
      const fontLoads = typeof document.fonts.load === 'function'
        ? [
            document.fonts.load('13px "MesloLGS NF"', '\ue0b0'),
            document.fonts.load('bold 13px "MesloLGS NF"', '\ue0b0'),
          ]
        : []
      if (document.fonts.ready) fontLoads.push(document.fonts.ready)
      Promise.allSettled(fontLoads).then(() => {
        if (cancelled) return
        terminal.options.fontFamily = TERMINAL_FONT_FALLBACK
        terminal.options.fontFamily = TERMINAL_FONT_FAMILY
        terminal.clearTextureAtlas?.()
        if (terminal.rows > 0) terminal.refresh?.(0, terminal.rows - 1)
        scheduleFitAndResize(0)
      })
    }

    if (typeof ResizeObserver === 'function') {
      const observer = new ResizeObserver(() => scheduleFitAndResize(90))
      observer.observe(container)
      ctx.resizeObserver = observer
    }

    // WEB-P1-1: Window resize fallback. ResizeObserver fires on container
    // changes, but the viewport can change without the immediate parent
    // resizing (devtools open, mobile soft keyboard, orientation change).
    // The window resize listener catches those cases. Registered on the
    // shared PERF-E AbortController so cleanup is a single controller.abort().
    window.addEventListener('resize', () => scheduleFitAndResize(120), {
      signal: controller.signal,
    })
    if (window.visualViewport) {
      window.visualViewport.addEventListener('resize', () => scheduleFitAndResize(90), {
        signal: controller.signal,
      })
    }

    // Touch: one-finger drag scrolls, one-finger tap focuses so the phone
    // keyboard opens (#2680; tap-to-focus idea from #2765). Read-only
    // sessions never focus. Listeners attach via the shared AbortController
    // (PERF-E). No local dispose handle is needed.
    installTerminalTouch(container, terminal.element, {
      focus: () => terminal.focus(),
      isReadOnly: () => readOnlySignal.value,
      controller,
    })

    // Issue #3475: plain-text http(s) and file:// URLs are links too, opened
    // through the same handler and policy as OSC 8 links. terminal.dispose()
    // drops the provider with the terminal.
    terminal.registerLinkProvider(createPlainUrlLinkProvider(terminal, linkHandler))

    // Issue #2675: Cmd-click (Ctrl-click off macOS) opens the hovered link even
    // when the app captures the mouse (tmux `mouse on`, Claude Code), where a
    // plain click goes to the app as mouse input.
    installModifierClickLinks(container, linkHandler, { isMac, signal: controller.signal })

    // Keyboard input forwarding (desktop + mobile; server gates on ReadOnly).
    // sendInput is the single guarded path to the pane -- every producer
    // (onData, the key remapper, paste) funnels through it. For remote sockets
    // only (which enforce a 64 KiB read limit), large pastes are chunked at
    // 8192 UTF-16 code units (<=48 KiB even if every character is 6-byte
    // JSON-escaped) without splitting surrogate pairs; local terminals send
    // input in a single frame unchanged.
    const isRemote = !!parseRemoteSessionKey(sessionId)
    const MAX_REMOTE_INPUT_CHUNK = 8192
    const sendInput = (data) => {
      if (!ctx.ws || ctx.ws.readyState !== WebSocket.OPEN || !ctx.terminalAttached || readOnlySignal.value) return
      if (!isRemote || data.length <= MAX_REMOTE_INPUT_CHUNK) {
        ctx.ws.send(JSON.stringify({ type: 'input', data }))
        return
      }
      for (let i = 0; i < data.length; ) {
        let end = Math.min(i + MAX_REMOTE_INPUT_CHUNK, data.length)
        if (end < data.length) {
          const code = data.charCodeAt(end - 1)
          if (code >= 0xd800 && code <= 0xdbff) end -= 1
        }
        ctx.ws.send(JSON.stringify({ type: 'input', data: data.slice(i, end) }))
        i = end
      }
    }
    const inputDisposable = terminal.onData(sendInput)

    // Remap keystrokes the browser/xterm mishandles to the bytes a native
    // terminal would send (Shift+Enter -> newline; Cmd/Option line editing --
    // see terminalKeymap). On a match, send the mapped bytes, preventDefault
    // (stops browser back/forward on Cmd+Arrow, and xterm's own default --
    // xterm skips its preventDefault when the handler returns false), and
    // return false so xterm emits nothing for the key.
    terminal.attachCustomKeyEventHandler((e) => {
      const bytes = terminalKeymap(e, isMac)
      if (bytes === null) return true
      sendInput(bytes)
      e.preventDefault()
      return false
    })

    // WSL2+Chrome paste fix: xterm.js 6.0's default paste path can fail and
    // destroy the system clipboard when focus is not on .xterm-helper-textarea.
    // Capture the paste on the container first and read clipboardData directly,
    // then hand the text to terminal.paste() so xterm still owns the ENCODING
    // (CR line breaks + bracketed-paste markers) and the bytes reach sendInput
    // through onData like any other input. See createPasteHandler.
    if (!mobile) {
      container.addEventListener('paste', createPasteHandler(terminal), {
        capture: true,
        signal: controller.signal,
      })
    }

    // #2370: OSC 52 copies from the pane (tmux copy mode, Claude Code's
    // selection) reach the browser clipboard. Writes only; see
    // registerOsc52Handler. Disposed with the terminal. WUI-1: gated by the
    // live `[web] osc52_clipboard` and by real (trusted) keypresses, clicks
    // and mouse releases in this panel's own container (default: within 2 s
    // of one).
    registerOsc52Handler(terminal, undefined, {
      mode: () => osc52ClipboardSignal.value,
      gestures: trackTerminalGestures(container, { signal: controller.signal }),
    })

    terminal.writeln('Connecting to terminal...')

    // WebSocket connection
    function reconnectDelayMs(attempt) {
      const capped = Math.min(attempt, 8)
      return Math.min(8000, Math.round(350 * Math.pow(1.8, capped - 1)))
    }

    function scheduleReconnect() {
      if (!ctx.wsReconnectEnabled) return
      if (ctx.reconnectTimer || ctx.ws) return
      ctx.reconnectAttempt += 1
      const delay = reconnectDelayMs(ctx.reconnectAttempt)
      wsStateSignal.value = 'connecting'
      ctx.reconnectTimer = setTimeout(() => {
        ctx.reconnectTimer = null
        connectWS(true)
      }, delay)
    }

    function connectWS(reconnecting) {
      clearTerminalPongTimer(ctx)
      ctx.pingsOutstanding = 0
      if (ctx.ws) { ctx.ws.close(); ctx.ws = null }
      ctx.terminalAttached = false
      ctx.wsReconnectEnabled = true
      wsStateSignal.value = 'connecting'

      const ws = new WebSocket(wsURLForSession(sessionId, token, mobile))
      ws.binaryType = 'arraybuffer'
      ctx.ws = ws
      ctx.wsStartedAt = Date.now()

      // PERF-E: extract handlers so each addEventListener call stays compact
      // and the { signal: controller.signal } option sits within a few chars
      // of the call site. This is required by the structural regression spec
      // (bare-addEventListener scanner uses a 300-char window).
      function onWsOpen() {
        if (ctx.ws !== ws) return
        if (ctx.reconnectTimer) { clearTimeout(ctx.reconnectTimer); ctx.reconnectTimer = null }
        ctx.reconnectAttempt = 0
        wsStateSignal.value = 'connected'
        ws.send(JSON.stringify({ type: 'ping' }))
        ctx.pingsOutstanding += 1
      }
      function onWsMessage(event) {
        if (ctx.ws !== ws) return
        if (typeof event.data === 'string') {
          try {
            const payload = JSON.parse(event.data)
            const isRemoteSession = !!parseRemoteSessionKey(sessionId)
            if (payload.type === 'status') {
              // Only the pong proves the server read the wake ping; output
              // buffered before a sleep can still arrive on a dead socket.
              // The server answers pings in order, so the deadline ends only
              // when every ping sent on this socket has its pong (a late pong
              // for the open-time ping must not satisfy a wake ping).
              if (payload.event === 'pong') {
                ctx.pingsOutstanding = Math.max(0, ctx.pingsOutstanding - 1)
                if (ctx.pingsOutstanding === 0) clearTerminalPongTimer(ctx)
              }
              if (payload.event === 'connected') {
                readOnlySignal.value = !!payload.readOnly
                if (terminal) terminal.options.disableStdin = !!payload.readOnly
                wsStateSignal.value = 'connected'
              } else if (payload.event === 'terminal_attached') {
                ctx.terminalAttached = true
                scheduleFitAndResize(0)
              } else if (payload.event === 'session_closed') {
                ctx.terminalAttached = false
                // For remote sessions, SSH exits cleanly when the remote tmux
                // session is stopped, queued, or exits. Stop auto-reconnecting
                // so the browser does not hammer the remote with dedicated SSH
                // handshakes every 350ms; surface the Reconnect banner instead.
                if (isRemoteSession) {
                  if (ctx.pendingRestartUntil && Date.now() <= ctx.pendingRestartUntil && !ctx.reattachQueued) {
                    ctx.pendingRestartUntil = 0
                    ctx.reattachQueued = true
                    setFatalError(null)
                    setReconnectKey((k) => k + 1)
                    return
                  }
                  ctx.pendingRestartUntil = 0
                  ctx.wsReconnectEnabled = false
                  setFatalError({
                    code: 'REMOTE_SESSION_CLOSED',
                    message: 'Remote terminal session disconnected.',
                    hint: 'Use Reconnect below (or Start / Restart above) to attach again.',
                  })
                  wsStateSignal.value = 'disconnected'
                }
              }
            } else if (payload.type === 'error') {
              if (payload.code === 'TERMINAL_ATTACH_FAILED' || payload.code === 'TMUX_SESSION_NOT_FOUND') {
                ctx.terminalAttached = false
              }
              // #782: TMUX_SESSION_NOT_FOUND (and remote TERMINAL_ATTACH_FAILED)
              // is terminal-fatal — stop the reconnect cycle and surface a
              // banner with the actionable hint from the server.
              if (payload.code === 'TMUX_SESSION_NOT_FOUND' || (isRemoteSession && payload.code === 'TERMINAL_ATTACH_FAILED')) {
                ctx.wsReconnectEnabled = false
                setFatalError({
                  code: payload.code,
                  message: payload.message || (isRemoteSession ? 'failed to attach remote terminal' : 'tmux session is not available'),
                  hint: payload.hint || '',
                })
                wsStateSignal.value = 'disconnected'
                return
              }
              terminal.write('\r\n[error:' + (payload.code || 'unknown') + '] ' + (payload.message || 'unknown error') + '\r\n')
            }
          } catch (_e) { /* ignore non-JSON control messages */ }
          return
        }
        if (event.data instanceof ArrayBuffer) {
          const text = ctx.decoder.decode(new Uint8Array(event.data), { stream: true })
          terminal.write(text)
        }
      }
      function onWsError() {
        if (ctx.ws !== ws) return
        wsStateSignal.value = 'error'
      }
      function onWsClose() {
        if (ctx.ws !== ws) return
        clearTerminalPongTimer(ctx)
        ctx.ws = null
        ctx.terminalAttached = false
        if (ctx.pendingRestartUntil && Date.now() <= ctx.pendingRestartUntil && !ctx.reattachQueued) {
          ctx.pendingRestartUntil = 0
          ctx.reattachQueued = true
          setFatalError(null)
          setReconnectKey((k) => k + 1)
          return
        }
        ctx.pendingRestartUntil = 0
        if (ctx.wsReconnectEnabled) {
          scheduleReconnect()
          return
        }
        wsStateSignal.value = 'disconnected'
      }

      ws.addEventListener('open', onWsOpen, { signal: controller.signal })
      ws.addEventListener('message', onWsMessage, { signal: controller.signal })
      ws.addEventListener('error', onWsError, { signal: controller.signal })
      ws.addEventListener('close', onWsClose, { signal: controller.signal })
    }

    function wakeTerminalWS() {
      // A hidden page waits for its visibilitychange wake (e.g. 'online' while hidden).
      if (document.visibilityState !== 'visible') return
      wakeTerminalConnection(ctx, connectWS, { cancelled, openState: WebSocket.OPEN, connectingState: WebSocket.CONNECTING, remote: !!parseRemoteSessionKey(sessionId) })
    }
    function onTerminalPageShow(event) {
      if (event.persisted) wakeTerminalWS()
    }
    function onTerminalVisibilityChange() {
      if (document.visibilityState === 'visible') wakeTerminalWS()
      // A probe pending at hide time must not fire while hidden or shorten the next wake's deadline.
      else clearTerminalPongTimer(ctx)
    }
    window.addEventListener('online', wakeTerminalWS, { signal: controller.signal })
    window.addEventListener('pageshow', onTerminalPageShow, { signal: controller.signal })
    document.addEventListener('visibilitychange', onTerminalVisibilityChange, { signal: controller.signal })

    connectWS(false)
    if (!mobile) terminal.focus()

    // Cleanup on unmount or sessionId change
    return () => {
      inputDisposable.dispose()
      clearTimeout(resizeTimer)
      cleanup()
    }
    }
  }, [sessionId, reconnectKey, cleanup, remoteBlocked, deferRemoteAttach])

  // #2432: a terminal halted by TMUX_SESSION_NOT_FOUND (or remote
  // session_closed / TERMINAL_ATTACH_FAILED) reattaches by itself once its
  // session runs again, however it was started: the banner, the header or
  // sidebar Start/Restart (noteSessionStarted), or the CLI/TUI (local SSE).
  useEffect(() => {
    if (!sessionId) return
    if (parseRemoteSessionKey(sessionId)) {
      let seenSeq = sessionStartedSignal.peek()?.seq ?? 0
      return effect(() => {
        const started = sessionStartedSignal.value
        if (!started || started.seq <= seenSeq) return
        seenSeq = started.seq
        if (started.id !== sessionId) return
        const ctx = ctxRef.current
        if (!ctx || ctx.sessionId !== sessionId || ctx.reattachQueued) return
        if (!ctx.wsReconnectEnabled) {
          ctx.reattachQueued = true
          setFatalError(null)
          setReconnectKey((k) => k + 1)
        } else {
          ctx.pendingRestartUntil = Date.now() + 15000
        }
      })
    }
    let prev = null
    return effect(() => {
      const next = observeSession(sessionsSignal.value, sessionStartedSignal.value, sessionId, prev)
      const ctx = ctxRef.current
      const halted = !!ctx && ctx.sessionId === sessionId && !ctx.wsReconnectEnabled && !ctx.reattachQueued
      if (prev && shouldReattach(prev, next, halted)) {
        ctx.reattachQueued = true // one rebuild per halt; the new ctx starts clear
        setFatalError(null)
        setReconnectKey((k) => k + 1)
      }
      prev = next
    })
  }, [sessionId])

  if (!sessionId) {
    return html`<${EmptyStateDashboard} />`
  }

  const remoteTarget = parseRemoteSessionKey(sessionId)

  // #782: actionable banner for terminal-fatal errors (currently only
  // TMUX_SESSION_NOT_FOUND). The xterm canvas stays mounted underneath so
  // the banner can be dismissed without losing terminal state, and the
  // user gets a one-click Restart action that calls the same endpoint as
  // the sidebar Restart icon.
  async function handleFatalRestart() {
    try {
      await apiFetch('POST', '/api/sessions/' + sessionId + '/restart')
      // #782 (codex review) / #2432: the reattach effect above clears the
      // banner and bumps reconnectKey, rebuilding the terminal + WebSocket
      // that the TMUX_SESSION_NOT_FOUND halt left with reconnect disabled.
      noteSessionStarted(sessionId)
    } catch (_e) {
      // Errors surface via the global toast layer; leave the banner up.
    }
  }

  // PR-B: outer chrome uses the bundle's `.term-frame` look.
  // The `.term-wrap` parent (provided by panes/TerminalPane.js) supplies
  // outer padding and flex sizing, so this component only renders the
  // inner frame + xterm canvas.
  return html`
    <div class="term-frame" style="position: relative;">
      <div class="term-strip">
        <span class="tdots"><i/><i/><i/></span>
        <span class="tpath">${remoteTarget ? `remote · ${remoteTarget.remoteName} · ${remoteTarget.sessionId}` : `session · ${sessionId}`}</span>
        <span style="flex: 1;"/>
      </div>
      <div style="flex: 1; min-height: 0; min-width: 0; overflow: hidden; padding: 14px 16px;">
        <div ref=${containerRef} style="height: 100%; width: 100%; overflow: hidden;"/>
      </div>
      ${fatalError && html`
        <div role="alert"
             style=${{
               position: 'absolute', inset: '12px 12px auto 12px',
               // #2432: above xterm's layers (link canvas, scrollbar at 11),
               // which otherwise take the clicks meant for Restart.
               zIndex: 20,
               border: '1px solid rgba(247,118,142,0.4)',
               background: 'rgba(22,22,30,0.95)',
               borderRadius: 'var(--radius-lg)',
               boxShadow: '0 30px 60px -20px rgba(0,0,0,0.55)',
               padding: '14px 16px',
             }}>
          <div style="display: flex; align-items: flex-start; gap: 12px;">
            <span style="color: var(--tn-red); font-size: 18px; line-height: 1;">⚠</span>
            <div style="flex: 1; min-width: 0;">
              <div style="font-weight: 600; color: var(--text-hi);">${fatalError.loadFailed ? 'Terminal failed to load' : 'Terminal disconnected'}</div>
              <div style="font-size: 12.5px; color: var(--text); margin-top: 4px;">${fatalError.message}</div>
              ${fatalError.hint && html`<div style="font-size: 11.5px; color: var(--muted); margin-top: 6px;">${fatalError.hint}</div>`}
              <div style="display: flex; gap: 8px; margin-top: 10px;">
                ${fatalError.loadFailed || remoteTarget
                  ? html`<button type="button" class="btn primary" onClick=${() => setReconnectKey((k) => k + 1)}>${fatalError.loadFailed ? 'Retry' : 'Reconnect'}</button>`
                  : html`<button type="button" class="btn primary" onClick=${handleFatalRestart}>Restart session</button>`}
                <button type="button" class="btn ghost" onClick=${() => setFatalError(null)}>Dismiss</button>
              </div>
            </div>
          </div>
        </div>
      `}
    </div>
  `
}
