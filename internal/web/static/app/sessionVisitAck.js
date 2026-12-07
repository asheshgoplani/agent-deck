// sessionVisitAck.js -- opening a session in the web UI acknowledges it
// (issue #3472), the web counterpart of attaching in the TUI: a waiting
// (yellow) session turns idle (gray) once its owner has looked at it.
//
// Only an actual visit sends the ack: the selected session changing while
// the page is visible, or a selection made in a hidden tab once that tab is
// shown. Background work (SSE snapshots, polling, status changes of the
// session already open) never does. The server applies the TUI's rules
// again (waiting only, never for a read-only or mutation-disabled server),
// so this client check only saves requests that would change nothing.
import { effect } from '@preact/signals'
import { authHeaders } from './api.js'
import {
  selectedIdSignal,
  sessionsSignal,
  mutationsEnabledSignal,
  readOnlySignal,
} from './state.js'

// One request per session at a time: flicking back to a session whose ack
// is still on its way (the snapshot has not turned it idle yet) sends nothing.
const inFlight = new Set()

export function acknowledgeSessionVisit(id) {
  if (inFlight.has(id)) return Promise.resolve()
  inFlight.add(id)
  // Quiet on failure: an ack is a side effect of looking, not an action the
  // user asked for, so a refusal (read-only server, rate limit) gets no toast.
  return fetch('/api/sessions/' + encodeURIComponent(id) + '/acknowledge', {
    method: 'POST',
    headers: authHeaders(),
  })
    .catch(() => {})
    .finally(() => inFlight.delete(id))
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
  let pending = null // selected while the page was hidden: not seen yet
  const visit = (id) => {
    pending = null
    if (mayAcknowledge(id)) acknowledgeSessionVisit(id)
  }
  const stopEffect = effect(() => {
    const id = selectedIdSignal.value
    if (!id) {
      pending = null
      return
    }
    if (doc.visibilityState === 'hidden') pending = id
    else visit(id)
  })
  const onVisibility = () => {
    if (doc.visibilityState !== 'hidden' && pending && pending === selectedIdSignal.peek()) visit(pending)
  }
  doc.addEventListener('visibilitychange', onVisibility)
  return () => {
    stopEffect()
    doc.removeEventListener('visibilitychange', onVisibility)
  }
}
