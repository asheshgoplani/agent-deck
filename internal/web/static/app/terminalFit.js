// terminalFit.js -- scroll-preserving wrapper around xterm's FitAddon.fit().
//
// When a phone's software keyboard opens or dismisses, the terminal container
// shrinks and grows again and fitAddon.fit() changes terminal.rows. Without
// anchoring the viewport across fit(), an at-bottom session can detach from
// live output and a scrolled-up session can drift to different scrollback
// lines. Idea credited to Guo Mengyue (GitHub Discussion #3124).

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
