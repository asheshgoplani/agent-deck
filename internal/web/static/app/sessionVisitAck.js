// sessionVisitAck.js -- opening a session in the web UI acknowledges it
// (issue #3472), the web counterpart of attaching in the TUI: a waiting
// (yellow) session turns idle (gray) once its owner has looked at it.
//
// Only a visit sends the ack: a session whose terminal or chat is on screen
// (see sessionShown) for VISIT_DWELL_MS, on a visible page. Moving the
// selection with j/k on another tab is not a visit, nor is flicking past rows
// on the terminal tab (the TUI acks on attach, not on moving the cursor), and
// a session opened in a hidden browser tab counts once that tab is shown. Background work (SSE snapshots,
// polling, status changes of the session already open) never sends one. The
// server applies the TUI's rules again (waiting only, never for a read-only
// or mutation-disabled server), so this client check only saves requests
// that would change nothing.
import { effect } from '@preact/signals'
import { authHeaders } from './api.js'
import {
  selectedIdSignal,
  selectedGroupSignal,
  sessionsSignal,
  mutationsEnabledSignal,
  readOnlySignal,
} from './state.js'
import { activeTabSignal } from './uiState.js'
import { phoneShellSignal } from './phoneLayout.js'

export const VISIT_DWELL_MS = 1000

// One ack per waiting turn: a session is not sent again while its request is
// on its way, nor after the server acked it until a snapshot shows it no
// longer waiting (the next turn is then a new one to see). A failed or
// refused request is forgotten, so the next visit tries again.
const inFlight = new Set()
const acked = new Set()

export function acknowledgeSessionVisit(id) {
  if (inFlight.has(id) || acked.has(id)) return Promise.resolve()
  inFlight.add(id)
  // Quiet on failure: an ack is a side effect of looking, not an action the
  // user asked for, so a refusal (read-only server, rate limit) gets no toast.
  return fetch('/api/sessions/' + encodeURIComponent(id) + '/acknowledge', {
    method: 'POST',
    headers: authHeaders(),
  })
    .then(async (res) => {
      if (!res || !res.ok) return
      const body = await res.json().catch(() => null)
      if (body && body.acknowledged) acked.add(id)
    })
    .catch(() => {})
    .finally(() => inFlight.delete(id))
}

// forgetSeenTurns drops the acked mark of every session the snapshot no
// longer shows as waiting.
function forgetSeenTurns(sessions) {
  if (acked.size === 0) return
  const waiting = new Set((sessions || []).filter((s) => s && s.status === 'waiting').map((s) => s.id))
  for (const id of acked) if (!waiting.has(id)) acked.delete(id)
}

// sessionShown is the id of the session whose output is on screen, or null.
// Desktop: the selected session while the terminal tab (terminal or chat
// view) is active and no group panel covers it; j/k only moves the selection
// and Enter is what opens. Phone layout: selecting a session opens its screen.
// It reads signals, so an effect that calls it re-runs when any of them moves.
export function sessionShown() {
  const id = selectedIdSignal.value
  if (!id || selectedGroupSignal.value) return null
  if (phoneShellSignal.value) return id
  return activeTabSignal.value === 'terminal' ? id : null
}

function mayAcknowledge(id) {
  if (!id || !mutationsEnabledSignal.peek() || readOnlySignal.peek()) return false
  const sessions = sessionsSignal.peek() || []
  const shown = sessions.find((s) => s && s.id === id)
  // Unknown yet (a /s/{id} link before the first snapshot): let the server,
  // which knows the status, decide.
  return !shown || shown.status === 'waiting'
}

// startSessionVisitAck wires the visit ack and returns a function that
// unwires it. main.js calls it once at boot.
export function startSessionVisitAck(doc = document) {
  let timer = null
  const cancel = () => {
    if (timer !== null) clearTimeout(timer)
    timer = null
  }
  let shown = null
  // arm starts the dwell for the session on screen when the page is shown.
  const arm = () => {
    cancel()
    const id = shown
    if (!id || doc.visibilityState === 'hidden') return
    timer = setTimeout(() => {
      timer = null
      if (shown === id && doc.visibilityState !== 'hidden' && mayAcknowledge(id)) {
        acknowledgeSessionVisit(id)
      }
    }, VISIT_DWELL_MS)
  }
  const stopForget = effect(() => forgetSeenTurns(sessionsSignal.value))
  // Depends only on what decides the session on screen (selection, tab,
  // group panel, layout), never on the session list: SSE updates of the open
  // session do not restart the visit.
  const stopShown = effect(() => {
    const next = sessionShown()
    if (next === shown) return
    shown = next
    arm()
  })
  const onVisibility = () => (doc.visibilityState === 'hidden' ? cancel() : arm())
  doc.addEventListener('visibilitychange', onVisibility)
  return () => {
    cancel()
    stopForget()
    stopShown()
    doc.removeEventListener('visibilitychange', onVisibility)
  }
}
