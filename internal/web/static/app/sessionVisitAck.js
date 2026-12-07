// sessionVisitAck.js -- opening a session in the web UI acknowledges it
// (issue #3472), the web counterpart of attaching in the TUI: a waiting
// (yellow) session turns idle (gray) once its owner has looked at it.
//
// Only a visit sends the ack: a session that stays the selected one, on a
// visible page, for VISIT_DWELL_MS. Flicking past it with j/k is not a visit
// (the TUI acks on attach, not on moving the cursor), and a selection made in
// a hidden tab counts once the tab is shown. Background work (SSE snapshots,
// polling, status changes of the session already open) never sends one. The
// server applies the TUI's rules again (waiting only, never for a read-only
// or mutation-disabled server), so this client check only saves requests
// that would change nothing.
import { effect } from '@preact/signals'
import { authHeaders } from './api.js'
import {
  selectedIdSignal,
  sessionsSignal,
  mutationsEnabledSignal,
  readOnlySignal,
} from './state.js'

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
  // arm starts the dwell for the selected session when the page is shown.
  const arm = () => {
    cancel()
    const id = selectedIdSignal.peek()
    if (!id || doc.visibilityState === 'hidden') return
    timer = setTimeout(() => {
      timer = null
      if (selectedIdSignal.peek() === id && doc.visibilityState !== 'hidden' && mayAcknowledge(id)) {
        acknowledgeSessionVisit(id)
      }
    }, VISIT_DWELL_MS)
  }
  const stopForget = effect(() => forgetSeenTurns(sessionsSignal.value))
  const stopSelect = effect(() => {
    selectedIdSignal.value // the only dependency: a new selection is a new visit
    arm()
  })
  const onVisibility = () => (doc.visibilityState === 'hidden' ? cancel() : arm())
  doc.addEventListener('visibilitychange', onVisibility)
  return () => {
    cancel()
    stopForget()
    stopSelect()
    doc.removeEventListener('visibilitychange', onVisibility)
  }
}
