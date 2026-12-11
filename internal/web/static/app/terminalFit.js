// terminalFit.js -- scroll-preserving wrapper around xterm's FitAddon.fit().
//
// When a phone's software keyboard opens and shrinks the terminal container,
// xterm's default resize keeps scrolled-up normal-buffer lines bottom-anchored
// (shifting viewportY down by the lost rows while the keyboard is open).
// Wrapping fitAddon.fit() keeps scrolled-up normal-buffer scrollback
// top-anchored to the line the user was reading, keeps at-bottom sessions
// pinned to baseY, and acts as a safe no-op on the alternate screen buffer
// (baseY === 0, viewportY === 0, used by tmux attach-session).
// Idea credited to Guo Mengyue (GitHub Discussion #3124).

export function fitPreservingScroll(terminal, fitAddon) {
  const before = terminal?.buffer?.active
  const hasBuffer = before && typeof before.baseY === 'number' && typeof before.viewportY === 'number'
  const wasAtBottom = hasBuffer ? before.viewportY >= before.baseY : false
  const savedViewportY = hasBuffer ? before.viewportY : 0

  fitAddon.fit()

  if (!hasBuffer) return
  if (wasAtBottom) {
    if (typeof terminal.scrollToBottom === 'function') terminal.scrollToBottom()
    return
  }
  const after = terminal?.buffer?.active
  if (!after || typeof after.baseY !== 'number' || typeof after.viewportY !== 'number') return
  const target = Math.max(0, Math.min(savedViewportY, after.baseY))
  if (after.viewportY !== target && typeof terminal.scrollToLine === 'function') {
    terminal.scrollToLine(target)
  }
}
