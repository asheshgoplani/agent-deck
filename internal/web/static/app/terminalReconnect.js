// terminalReconnect.js -- when a halted web terminal reattaches (#2432).
//
// TMUX_SESSION_NOT_FOUND stops TerminalPanel's reconnect loop (#782). Once
// the session runs again the open terminal must reattach by itself, whether
// it was started from the banner, the header, the sidebar or the CLI.
import { signal } from '@preact/signals'

// A tmux pane exists in these states. `starting` is left out on purpose:
// tmux may not exist yet, and the step on to running/waiting/idle follows.
const LIVE = new Set(['running', 'waiting', 'idle'])

export function isLiveStatus(status) {
  return LIVE.has(status)
}

// The status of session `id` in the raw SSE menu items, or '' when absent.
export function sessionStatus(items, id) {
  for (const it of items || []) {
    if (it && it.type === 'session' && it.session && it.session.id === id) {
      return it.session.status || ''
    }
  }
  return ''
}

// Bumped whenever a start or restart POST succeeds in this tab.
export const sessionStartedSignal = signal({ id: null, seq: 0 })

export function noteSessionStarted(id) {
  sessionStartedSignal.value = { id, seq: sessionStartedSignal.value.seq + 1 }
}

// One observation of session `id`: its status, and the seq of the last
// start/restart that was for it (a start for another session keeps `prev`).
export function observeSession(items, started, id, prev) {
  return {
    status: sessionStatus(items, id),
    started: started.id === id ? started.seq : (prev ? prev.started : 0),
  }
}

// shouldReattach compares two observations of the open session. Only a
// halted terminal reattaches: when the session turned live, or a
// start/restart for it succeeded, since the previous observation.
export function shouldReattach(prev, next, halted) {
  if (!halted) return false
  if (next.started !== prev.started) return true
  return isLiveStatus(next.status) && !isLiveStatus(prev.status)
}

export const WAKE_PONG_TIMEOUT_MS = 4000
// How long a socket may stay CONNECTING or unattached before a wake replaces
// it. A remote attach waits on an SSH handshake, so it gets longer.
export const WAKE_CONNECT_LIMIT_MS = 10000
export const WAKE_REMOTE_CONNECT_LIMIT_MS = 30000

export function clearTerminalPongTimer(ctx) {
  if (ctx && ctx.pongTimer) {
    clearTimeout(ctx.pongTimer)
    ctx.pongTimer = null
  }
}

// wakeTerminalConnection recovers a terminal WebSocket after mobile sleep,
// network change, or bfcache restore: reconnects immediately if waiting on
// backoff, or sends a ping with a bounded pong deadline to detect half-open
// sockets that still report OPEN.
export function wakeTerminalConnection(
  ctx,
  connectWS,
  { cancelled = false, openState = 1, connectingState = 0, timeoutMs = WAKE_PONG_TIMEOUT_MS, remote = false, now = Date.now() } = {},
) {
  if (cancelled || !ctx || !ctx.wsReconnectEnabled) return 'ignored'
  const reconnectNow = () => {
    if (ctx.reconnectTimer) {
      clearTimeout(ctx.reconnectTimer)
      ctx.reconnectTimer = null
    }
    ctx.reconnectAttempt = 0
    connectWS(true)
  }
  // No socket, or one already CLOSING/CLOSED whose close event has not fired
  // yet (a close handshake can wait ~60s after sleep): replace it now.
  if (!ctx.ws || (ctx.ws.readyState !== openState && ctx.ws.readyState !== connectingState)) {
    reconnectNow()
    return 'reconnecting'
  }
  // Do not ping or tear down a socket that is still connecting or completing
  // its initial attach (for example a remote SSH handshake before the server
  // starts its WS read loop), unless it has been at it since before the sleep.
  if (ctx.ws.readyState === connectingState || !ctx.terminalAttached) {
    const limit = remote ? WAKE_REMOTE_CONNECT_LIMIT_MS : WAKE_CONNECT_LIMIT_MS
    if (now - (ctx.wsStartedAt || now) < limit) return 'pending'
    reconnectNow()
    return 'reconnecting'
  }
  const ws = ctx.ws
  try { ws.send(JSON.stringify({ type: 'ping' })) } catch (_e) {
    clearTerminalPongTimer(ctx)
    reconnectNow()
    return 'reconnecting'
  }
  ctx.pingsOutstanding = (ctx.pingsOutstanding || 0) + 1
  // Each wake ping gets a full deadline (a second wake, e.g. 'online' right
  // after the screen came on, may follow a network change). TerminalPanel
  // clears it only when every ping on this socket has its pong. A ping the
  // server drops (RATE_LIMITED on a remote) costs at most one extra reconnect,
  // which resets the count.
  clearTerminalPongTimer(ctx)
  ctx.pongTimer = setTimeout(() => {
    ctx.pongTimer = null
    // On a half-open TCP socket, ws.close() alone waits up to ~60s for a
    // server Close frame before firing close. Call connectWS(true) directly
    // so it closes/replaces ctx.ws immediately (the old socket's onWsClose
    // exits on its ctx.ws !== ws guard).
    if (ctx.ws === ws && ctx.wsReconnectEnabled) {
      reconnectNow()
    }
  }, timeoutMs)
  return 'pinged'
}
