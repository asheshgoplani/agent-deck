// Which lifecycle buttons a session row offers.
//
// `idle` is a live session the user has already looked at, so it needs Stop
// just as running and waiting do. Two kinds of idle row differ: an exited
// process has nothing to stop, and a row with no substate may never have been
// started, so that one offers both.
const EXITED = new Set(['process-exited', 'unknown-exit'])

export function lifecycleActions(session) {
  const status = session && session.status
  if (status === 'running' || status === 'waiting') return { stop: true, start: false }
  if (status !== 'idle') return { stop: false, start: true }
  const substate = (session.raw && session.raw.substate) || ''
  if (EXITED.has(substate)) return { stop: false, start: true }
  return { stop: true, start: substate === '' }
}
