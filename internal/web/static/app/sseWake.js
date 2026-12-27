// sseWake.js -- pure wake-recovery decisions for EventSource streams.
// Kept free of DOM/Preact dependencies so both unit tests and main.js share one source of truth.
export const MOBILE_STALE_HIDE_MS = 15000
export const DESKTOP_STALE_HIDE_MS = 120000
// A stream younger than this (ageMs since its EventSource was created) has
// just started: a wake leaves it CONNECTING instead of replacing it.
export const SSE_YOUNG_STREAM_MS = 10000

// shouldRecycleSSESource reports whether a non-CLOSED EventSource should be
// closed on wake so the recovery probe opens a fresh stream.
export function shouldRecycleSSESource(
  source,
  { kind, connectionState, force = false, ageMs = Infinity, connectingState = 0, closedState = 2 } = {},
) {
  if (!source || source.readyState === closedState) return false
  if (force) return true
  if (source.readyState === connectingState) return ageMs >= SSE_YOUNG_STREAM_MS
  return kind === 'menu' && connectionState !== 'connected'
}

// isHiddenHideStale uses a shorter hidden threshold on touch/mobile devices
// (where OS backgrounding severs idle TCP sockets aggressively) while leaving
// short desktop tab switches undisturbed.
export function isHiddenHideStale(hiddenMs, isCoarsePointer) {
  const limit = isCoarsePointer ? MOBILE_STALE_HIDE_MS : DESKTOP_STALE_HIDE_MS
  return hiddenMs >= limit
}
