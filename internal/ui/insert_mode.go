package ui

import (
	"errors"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/terminal"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// defaultInsertBatchDuration is the production debounce window for coalescing
// rune-by-rune typing into a single tmux send-keys call (#1094). Picked to
// be small enough that the user can't feel it (~one frame at 60Hz) but large
// enough that bursts of typing collapse into a single send.
//
// Pre-#1102 this also served as the only defense against per-keystroke
// fork+exec cost — but at realistic typing speeds (>15ms between keys) every
// keystroke still landed in its own batch and paid the full fork+exec. The
// persistent KeySender (#1102) makes the per-call cost sub-millisecond, so
// the batch window now only matters for true bursts and can stay small.
const defaultInsertBatchDuration = 15 * time.Millisecond

// insertFlushMsg is dispatched by the tea.Tick scheduled when the first rune
// of a batch is buffered. When it arrives the buffered text is flushed to
// the focused session.
type insertFlushMsg struct{}

// insertPreviewEchoDelay is how long after an insert keystroke we refresh the
// preview pane (#1131). It must be long enough for tmux to execute the
// send-keys and the pane program to echo (~3ms measured end-to-end in
// internal/tmux), with margin, yet short enough to feel instant. The previous
// behaviour only refreshed on the 2s background tick, so a typed character
// could take up to ~2s to appear in the preview — the reported lag.
const insertPreviewEchoDelay = 60 * time.Millisecond

const (
	embeddedLocalRefreshInterval  = 100 * time.Millisecond
	embeddedRemoteRefreshInterval = 600 * time.Millisecond
	embeddedScrollStep            = 10
)

// insertPreviewRefreshMsg is dispatched by the tick scheduled after an insert
// keystroke. Its handler re-fetches the focused session's preview, bypassing
// the normal 2s previewCacheTTL so the user sees their own typing promptly.
type insertPreviewRefreshMsg struct{}

type embeddedRefreshMsg struct{}

// Insert mode (#1069 feature 1, by @ddorman-dn): vim-style modal type-through
// for the TUI. After pressing `I` on a focused session, subsequent keystrokes
// are forwarded directly to that session's tmux pane via send-keys, instead of
// being interpreted as TUI commands. Esc returns to normal mode.

// enterInsertMode arms insert mode if the cursor is on a session whose tmux
// pane exists (local) or a remote session row. Returns true on success.
// Errors are surfaced via setError so the user sees why nothing happened.
//
// #1102 changes: also accepts ItemTypeRemoteSession rows. The local path
// still requires a live tmux pane; the remote path doesn't (the pane lives
// on the remote agent-deck and is reached by the SSH-backed KeySender).
func (h *Home) enterInsertMode() bool {
	target, ok := h.selectedInsertTarget()
	if !ok {
		return false
	}

	// Open the persistent KeySender FIRST so a bring-up failure (no tmux,
	// no remote, dead session) keeps the TUI in normal mode. If we flipped
	// insertMode=true first and then failed, the user would be stranded.
	ks, err := h.openInsertKeySender(target)
	if err != nil && target.hasWindow {
		h.setError(fmt.Errorf("insert mode: open window %d: %w", target.windowIndex, err))
		return false
	}
	if err != nil && !errors.Is(err, errInsertNoTmuxSession) {
		// errInsertNoTmuxSession is the recoverable case for local
		// sessions whose pane vanished between selection and enter —
		// surface a clear error.  Other errors fall back to per-call
		// SendKeys (legacy path) so the feature stays usable on
		// environments where the persistent client can't open
		// (e.g., container without `tmux -C` support).
		if !errors.Is(err, errInsertNoRemoteConfig) {
			h.insertKeySender = nil
		} else {
			h.setError(fmt.Errorf("insert mode: %w", err))
			return false
		}
	} else if err == nil {
		h.insertKeySender = ks
	} else {
		h.setError(fmt.Errorf("insert mode: %w", err))
		return false
	}

	// Issue #1113: defensively reset the rune-batch buffer so any stale
	// content left by a previous insert session (interrupted flush, race
	// with a tick, future regression) never leaks into the new target.
	// exitInsertMode resets the buffer on the way out, but the user-
	// reported flow (type + Enter + Esc + switch session + re-enter)
	// proves we can't trust the exit path as the sole reset point.
	h.insertBuf.Reset()
	h.insertFlushPending = false
	h.insertTypedChars = 0

	h.insertMode = true
	if target.isRemote() {
		h.insertModeSessionID = ""
		h.insertModeHasWindow, h.insertModeWindowIndex = false, 0
		h.insertModeRemoteName = target.remoteName
		h.insertModeRemoteID = target.remoteID
		h.insertTool = target.remoteTool
		// Keys go to this remote session: hold the chat's unsent messages
		// until exitInsertMode.
		h.pauseRemoteChatForAttach(target.remoteName, target.remoteID)
	} else {
		h.insertModeSessionID = target.local.ID
		h.insertModeHasWindow, h.insertModeWindowIndex = target.hasWindow, target.windowIndex
		h.insertModeRemoteName = ""
		h.insertModeRemoteID = ""
		h.insertTool = h.actionTool(target.local) // #3639: decides the keys sent: the stored tool
	}
	return true
}

func (h *Home) enterEmbeddedMode() bool {
	// Production uses a real attach client in a PTY. Tests that construct Home
	// without the main-owned TTY router retain the legacy seam so focused
	// insert-mode tests do not need a real terminal.
	if h.sessionInput != nil {
		target, ok := h.selectedInsertTarget()
		if !ok {
			return false
		}
		req, ok := h.embeddedAttachRequest(target)
		if !ok {
			h.setError(fmt.Errorf("embedded session: attach target is unavailable"))
			return false
		}
		if h.embeddedMode {
			h.exitInsertMode()
		}
		h.embeddedGeneration++
		h.embeddedRequest = req
		h.insertMode = true
		h.embeddedMode = true
		// Attaching makes the divider inert, so drop any grab or highlight it
		// is holding now — from here on the mouse belongs to the session and
		// the dashboard stops hearing where it goes.
		h.endDividerDrag()
		h.clearDividerHover()
		h.previewScrollOffset = 0
		if target.isRemote() {
			h.insertModeSessionID = ""
			h.insertModeHasWindow, h.insertModeWindowIndex = false, 0
			h.insertModeRemoteName = target.remoteName
			h.insertModeRemoteID = target.remoteID
		} else {
			h.insertModeSessionID = target.local.ID
			h.insertModeHasWindow, h.insertModeWindowIndex = target.hasWindow, target.windowIndex
			h.insertModeRemoteName = ""
			h.insertModeRemoteID = ""
		}
		// Reserve raw input before returning the asynchronous PTY command.
		h.embeddedInput = h.sessionInput.BeginConnectingWithHotkeys(h.ctx, h.embeddedGeneration, h.embeddedPaneRect(), h.embeddedSwitchByte(), h.embeddedHandoffByte())
	} else {
		if !h.enterInsertMode() {
			return false
		}
		h.embeddedMode = true
		h.endDividerDrag()
		h.clearDividerHover()
		h.previewScrollOffset = 0
	}
	if h.insertModeRemoteName != "" {
		// The pane types into this remote session: hold the chat's unsent
		// messages until the pane leaves it (exitInsertMode).
		h.pauseRemoteChatForAttach(h.insertModeRemoteName, h.insertModeRemoteID)
	}
	if inst := h.resolveInsertTarget(); inst != nil {
		h.markSessionVisited(inst) // #2058: embedded focus counts as a visit too
		acknowledgeWaitingVisit(inst)
	}
	return true
}

// embeddedSwitchByte is the configured portable Ctrl+<key> chord that returns
// an embedded local session to the MRU switcher. Remote rows deliberately
// leave it disabled because the switcher re-attaches through local tmux only.
func (h *Home) embeddedSwitchByte() byte {
	if h.insertModeSessionID == "" {
		return 0
	}
	return h.attachOptions(nil).SwitchKeyByte
}

// embeddedHandoffByte is the configured opt-in Ctrl+<key> chord that opens the
// harness/context handoff dialog while an embedded session (local or remote)
// is focused. Disabled when no target is focused.
func (h *Home) embeddedHandoffByte() byte {
	if h.insertModeSessionID == "" && (h.insertModeRemoteName == "" || h.insertModeRemoteID == "") {
		return 0
	}
	return h.attachOptions(nil).HandoffKeyByte
}

func (h *Home) sessionExistsForUI(inst *session.Instance) bool {
	if h.sessionExists != nil {
		return h.sessionExists(inst)
	}
	return inst != nil && inst.Exists()
}

// selectedInsertTarget resolves the row under the cursor to an insertTargetRef
// or returns ok=false (with an error already pushed to the TUI) when the
// selection isn't a valid insert-mode target.
func (h *Home) selectedInsertTarget() (insertTargetRef, bool) {
	if len(h.flatItems) == 0 || h.cursor >= len(h.flatItems) {
		h.setError(fmt.Errorf("insert mode: select a session first"))
		return insertTargetRef{}, false
	}
	item := h.flatItems[h.cursor]
	switch item.Type {
	case session.ItemTypeSession:
		if item.Session == nil {
			h.setError(fmt.Errorf("insert mode: select a session first"))
			return insertTargetRef{}, false
		}
		if item.Session.GetTmuxSession() == nil {
			h.setError(fmt.Errorf("insert mode: session %q has no tmux pane", h.sessionTitle(item.Session)))
			return insertTargetRef{}, false
		}
		return insertTargetRef{local: item.Session}, true
	case session.ItemTypeWindow:
		inst := h.getInstanceByID(item.WindowSessionID)
		if inst == nil || inst.GetTmuxSession() == nil {
			h.setError(fmt.Errorf("insert mode: session has no tmux pane"))
			return insertTargetRef{}, false
		}
		return insertTargetRef{local: inst, hasWindow: true, windowIndex: item.WindowIndex}, true
	case session.ItemTypeRemoteSession:
		if item.RemoteSession == nil || item.RemoteName == "" {
			h.setError(fmt.Errorf("insert mode: remote session row is malformed"))
			return insertTargetRef{}, false
		}
		// A queued remote session has no pane yet to type into (#3274).
		if h.showRemoteQueueNotice(item.RemoteName, item.RemoteSession) {
			return insertTargetRef{}, false
		}
		// An offline host has no pane to type into either; say so now
		// rather than after the key sender's ssh dial times out. The next
		// poll tick retries the host on its own.
		if h.reportOfflineRemote(item.RemoteName) {
			return insertTargetRef{}, false
		}
		return insertTargetRef{
			remoteName: item.RemoteName,
			remoteID:   item.RemoteSession.ID,
			remoteTool: item.RemoteSession.Tool,
		}, true
	default:
		h.setError(fmt.Errorf("insert mode: select a session first"))
		return insertTargetRef{}, false
	}
}

// openInsertKeySender invokes the configured KeySender opener (production
// default or test override) for `target`. Pulled out so enterInsertMode is
// readable and tests can stub the opener without touching production code.
func (h *Home) openInsertKeySender(target insertTargetRef) (insertKeySender, error) {
	if h.insertOpenKeySender == nil {
		return nil, nil // legacy fallback path — flushInsertBuf will use SendKeys
	}
	return h.insertOpenKeySender(target)
}

// exitInsertMode returns the TUI to normal navigation mode. Any pending
// keystrokes in the batch buffer are dropped — they should have been flushed
// by the caller via flushInsertBuf() if the user wanted them preserved.
// A generation cancels unsent input; bytes already accepted by the PTY cannot
// be recalled or safely replayed. The persistent KeySender (if any) is closed
// here, releasing the tmux -C
// subprocess or SSH ControlMaster slot.
func (h *Home) exitInsertMode() {
	h.embeddedGeneration++
	h.embeddedRefreshPending = false
	if h.sessionInput != nil {
		if h.sessionInput.TakeHandoff() {
			target := h.focusedHandoffTarget()
			h.pendingHandoff = &target
		}
		h.sessionInput.Deactivate()
	}
	if h.sessionOutput != nil {
		h.sessionOutput.DeactivateEmbeddedCursor()
	}
	if h.embeddedTerminal != nil {
		_ = h.embeddedTerminal.Close()
		h.embeddedTerminal = nil
	}
	h.embeddedAppliedRect = terminalCellRect{}
	h.embeddedRequest = terminal.AttachRequest{}
	h.embeddedInput = nil
	if h.insertModeRemoteName != "" {
		h.endRemoteChatAttachPause()
	}
	h.insertMode = false
	h.embeddedMode = false
	h.previewScrollOffset = 0
	h.insertModeSessionID = ""
	h.insertModeHasWindow, h.insertModeWindowIndex = false, 0
	h.insertModeRemoteName = ""
	h.insertModeRemoteID = ""
	h.insertBuf.Reset()
	h.insertFlushPending = false
	h.insertTypedChars = 0
	if h.insertKeySender != nil {
		_ = h.insertKeySender.Close()
		h.insertKeySender = nil
	}
}

// handleInsertModeKey is the keyboard handler used while insert mode is
// active. Esc exits, Enter sends a newline, and printable runes (and the
// space key) are buffered then flushed in batches to amortize the per-call
// cost of sending keys (#1094 latency, #1102 perf). Backspace, arrow keys,
// Tab, ShiftTab, Ctrl-C, and Ctrl-D are forwarded as tmux named keys so
// users can edit input and navigate menus inside the focused session
// (claude often shows arrow-driven pickers).
func (h *Home) handleInsertModeKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if h.embeddedMode {
		if msg.Type == tea.KeyCtrlQ {
			h.flushInsertBuf()
			h.exitInsertMode()
			return h, h.fetchSelectedPreview()
		}
		if h.isEmbeddedSessionSwitchKey(msg) {
			fromID := h.insertModeSessionID
			h.exitInsertMode()
			h.openEmbeddedSessionSwitcher(fromID)
			return h, nil
		}
		if h.isHandoffKey(msg) {
			return h, h.leaveInsertModeForHarnessSwitch()
		}
		// SessionInputRouter maps only the dedicated Ctrl+Alt+B chord to
		// Ctrl+G. A literal Ctrl+G remains full-fidelity pane input.
		if msg.Type == tea.KeyCtrlG && h.sessionInput != nil {
			h.toggleEmbeddedSidebar()
			return h, nil
		}
		// The acknowledged input boundary retains the raw suffix before the
		// decoder can see it. Never reconstruct/replay a synthetic KeyMsg:
		// its encoding and ownership cannot be recovered from parsed runes.
		if h.sessionInput != nil {
			return h, nil
		}
		if msg.Type == tea.KeyCtrlUp {
			h.flushInsertBuf()
			h.previewScrollOffset += embeddedScrollStep
			return h, nil
		}
		if msg.Type == tea.KeyCtrlDown {
			h.flushInsertBuf()
			h.previewScrollOffset = max(0, h.previewScrollOffset-embeddedScrollStep)
			return h, nil
		}
		if msg.Alt {
			h.flushInsertBuf()
			if msg.Type == tea.KeyEnter {
				h.dispatchInsertNamedKey("M-Enter")
				return h, nil
			}
			if msg.Type == tea.KeyRunes && len(msg.Runes) > 0 {
				for _, r := range msg.Runes {
					h.dispatchInsertNamedKey("M-" + string(r))
				}
				return h, nil
			}
			if key, ok := embeddedNamedKey(msg.Type); ok {
				h.dispatchInsertNamedKey("M-" + key)
				return h, nil
			}
		}
		if key, ok := embeddedNamedKey(msg.Type); ok {
			h.flushInsertBuf()
			h.dispatchInsertNamedKey(key)
			return h, nil
		}
	}
	if h.isHandoffKey(msg) {
		h.flushInsertBuf()
		return h, h.leaveInsertModeForHarnessSwitch()
	}
	switch msg.Type {
	case tea.KeyEsc:
		h.flushInsertBuf()
		h.exitInsertMode()
		return h, nil
	case tea.KeyEnter:
		h.flushInsertBuf()
		chars, tool := h.insertTypedChars, h.insertTool
		h.insertTypedChars = 0
		// A bare Enter (menu confirmation) is not a message.
		if h.dispatchInsertKey("", true) && chars > 0 {
			return h, telemetrySentFromTUI(tool, chars)
		}
		return h, nil
	case tea.KeySpace:
		h.insertBuf.WriteString(" ")
		h.insertTypedChars++
		return h, h.scheduleInsertFlush()
	case tea.KeyRunes:
		if len(msg.Runes) == 0 {
			return h, nil
		}
		h.insertBuf.WriteString(string(msg.Runes))
		h.insertTypedChars += len(msg.Runes)
		return h, h.scheduleInsertFlush()
	case tea.KeyBackspace:
		h.flushInsertBuf()
		h.dispatchInsertNamedKey("BSpace")
		return h, nil
	case tea.KeyUp:
		h.flushInsertBuf()
		h.dispatchInsertNamedKey("Up")
		return h, nil
	case tea.KeyDown:
		h.flushInsertBuf()
		h.dispatchInsertNamedKey("Down")
		return h, nil
	case tea.KeyLeft:
		h.flushInsertBuf()
		h.dispatchInsertNamedKey("Left")
		return h, nil
	case tea.KeyRight:
		h.flushInsertBuf()
		h.dispatchInsertNamedKey("Right")
		return h, nil
	case tea.KeyTab:
		h.flushInsertBuf()
		h.dispatchInsertNamedKey("Tab")
		return h, nil
	case tea.KeyShiftTab:
		h.flushInsertBuf()
		h.dispatchInsertNamedKey("BTab")
		return h, nil
	case tea.KeyCtrlC:
		h.flushInsertBuf()
		h.dispatchInsertNamedKey("C-c")
		return h, nil
	case tea.KeyCtrlD:
		h.flushInsertBuf()
		h.dispatchInsertNamedKey("C-d")
		return h, nil
	default:
		// Other keys (function keys, more exotic ctrl combos) intentionally
		// dropped — surface them only if a user actually reports needing them.
		return h, nil
	}
}

func (h *Home) isEmbeddedSessionSwitchKey(msg tea.KeyMsg) bool {
	if h.insertModeSessionID == "" {
		return false
	}
	switchByte := h.attachOptions(nil).SwitchKeyByte
	return switchByte != 0 && ctrlByteFromBinding(msg.String()) == switchByte
}

// isHandoffKey matches the opt-in harness switch shortcut for the session
// insert mode is focused on. attachOptions drops a chord that collides with the
// detach or session-switch key.
func (h *Home) isHandoffKey(msg tea.KeyMsg) bool {
	handoffByte := h.embeddedHandoffByte()
	return handoffByte != 0 && ctrlByteFromBinding(msg.String()) == handoffByte
}

// handoffTarget is the session insert mode was focused on when the harness
// shortcut fired: a local session, or a remote one.
type handoffTarget struct {
	sessionID            string
	remoteName, remoteID string
}

func (h *Home) focusedHandoffTarget() handoffTarget {
	return handoffTarget{h.insertModeSessionID, h.insertModeRemoteName, h.insertModeRemoteID}
}

// leaveInsertModeForHarnessSwitch opens the harness switcher for the session
// insert mode was focused on, local or remote.
func (h *Home) leaveInsertModeForHarnessSwitch() tea.Cmd {
	target := h.focusedHandoffTarget()
	h.exitInsertMode()
	h.pendingHandoff = nil
	return h.openHarnessSwitch(target)
}

// takePendingHandoff returns the pane that accepted the harness shortcut when
// insert mode ended before msg, the accepted key, was handled. Without it the
// key would act on the overview's selected row instead.
func (h *Home) takePendingHandoff(msg tea.KeyMsg) *handoffTarget {
	target := h.pendingHandoff
	h.pendingHandoff = nil
	if target == nil || ctrlByteFromBinding(msg.String()) != h.attachOptions(nil).HandoffKeyByte {
		return nil
	}
	return target
}

func (h *Home) openHarnessSwitch(target handoffTarget) tea.Cmd {
	if target.sessionID != "" {
		h.openHarnessSwitchForSessionID(target.sessionID)
		return nil
	}
	return h.openRemoteHarnessSwitchForSessionID(target.remoteName, target.remoteID)
}

// openHarnessSwitchForSessionID opens the same Edit Session dialog used by
// Shift+P for the session that was focused when the in-session shortcut fired.
// Like Shift+P it holds instancesMu across the prefill, which excludes every
// SetField writer such as a web edit (#3639).
func (h *Home) openHarnessSwitchForSessionID(sessionID string) {
	h.instancesMu.RLock()
	defer h.instancesMu.RUnlock()
	inst := h.instanceByID[sessionID]
	if inst == nil {
		return
	}
	h.editSessionDialog.SetSize(h.width, h.height)
	h.editSessionDialog.Show(inst)
}

func embeddedNamedKey(key tea.KeyType) (string, bool) {
	switch key {
	case tea.KeySpace:
		return "Space", true
	case tea.KeyBackspace:
		return "BSpace", true
	case tea.KeyUp:
		return "Up", true
	case tea.KeyDown:
		return "Down", true
	case tea.KeyLeft:
		return "Left", true
	case tea.KeyRight:
		return "Right", true
	case tea.KeyTab:
		return "Tab", true
	case tea.KeyShiftTab:
		return "BTab", true
	case tea.KeyEsc:
		return "Escape", true
	case tea.KeyHome:
		return "Home", true
	case tea.KeyEnd:
		return "End", true
	case tea.KeyPgUp:
		return "PPage", true
	case tea.KeyPgDown:
		return "NPage", true
	case tea.KeyDelete:
		return "DC", true
	case tea.KeyInsert:
		return "IC", true
	case tea.KeyCtrlHome:
		return "C-Home", true
	case tea.KeyCtrlEnd:
		return "C-End", true
	case tea.KeyShiftHome:
		return "S-Home", true
	case tea.KeyShiftEnd:
		return "S-End", true
	case tea.KeyCtrlShiftHome:
		return "C-S-Home", true
	case tea.KeyCtrlShiftEnd:
		return "C-S-End", true
	case tea.KeyCtrlPgUp:
		return "C-PPage", true
	case tea.KeyCtrlPgDown:
		return "C-NPage", true
	case tea.KeyCtrlUp:
		return "C-Up", true
	case tea.KeyCtrlDown:
		return "C-Down", true
	case tea.KeyCtrlLeft:
		return "C-Left", true
	case tea.KeyCtrlRight:
		return "C-Right", true
	case tea.KeyShiftUp:
		return "S-Up", true
	case tea.KeyShiftDown:
		return "S-Down", true
	case tea.KeyShiftLeft:
		return "S-Left", true
	case tea.KeyShiftRight:
		return "S-Right", true
	case tea.KeyCtrlShiftUp:
		return "C-S-Up", true
	case tea.KeyCtrlShiftDown:
		return "C-S-Down", true
	case tea.KeyCtrlShiftLeft:
		return "C-S-Left", true
	case tea.KeyCtrlShiftRight:
		return "C-S-Right", true
	case tea.KeyF1, tea.KeyF2, tea.KeyF3, tea.KeyF4, tea.KeyF5,
		tea.KeyF6, tea.KeyF7, tea.KeyF8, tea.KeyF9, tea.KeyF10,
		tea.KeyF11, tea.KeyF12, tea.KeyF13, tea.KeyF14, tea.KeyF15,
		tea.KeyF16, tea.KeyF17, tea.KeyF18, tea.KeyF19, tea.KeyF20:
		return strings.ToUpper(key.String()), true
	case tea.KeyCtrlA, tea.KeyCtrlB, tea.KeyCtrlE, tea.KeyCtrlF, tea.KeyCtrlG,
		tea.KeyCtrlH, tea.KeyCtrlJ, tea.KeyCtrlK, tea.KeyCtrlL,
		tea.KeyCtrlM, tea.KeyCtrlN, tea.KeyCtrlO, tea.KeyCtrlP, tea.KeyCtrlR,
		tea.KeyCtrlS, tea.KeyCtrlT, tea.KeyCtrlU, tea.KeyCtrlV, tea.KeyCtrlW,
		tea.KeyCtrlX, tea.KeyCtrlY, tea.KeyCtrlZ:
		return "C-" + strings.TrimPrefix(key.String(), "ctrl+"), true
	default:
		return "", false
	}
}

// scheduleInsertFlush returns a tea.Cmd that will deliver insertFlushMsg
// after the batching window, unless one is already pending or batching is
// disabled (insertBatchDuration <= 0, in which case the buffer flushes
// synchronously and no Cmd is returned).
func (h *Home) scheduleInsertFlush() tea.Cmd {
	if h.insertBatchDuration <= 0 {
		h.flushInsertBuf()
		return nil
	}
	if h.insertFlushPending {
		return nil
	}
	h.insertFlushPending = true
	d := h.insertBatchDuration
	return tea.Tick(d, func(time.Time) tea.Msg { return insertFlushMsg{} })
}

// scheduleInsertPreviewRefresh returns a tea.Cmd that fires insertPreviewRefreshMsg
// after insertPreviewEchoDelay, unless one is already pending. The pending
// guard means a burst of keystrokes arms a single refresh tick rather than one
// per key; once the tick fires (and the flag clears) the next keystroke re-arms
// it, giving a steady ~60ms echo cadence while the user is actively typing.
func (h *Home) scheduleInsertPreviewRefresh() tea.Cmd {
	if h.insertPreviewRefreshPending {
		return nil
	}
	h.insertPreviewRefreshPending = true
	return tea.Tick(insertPreviewEchoDelay, func(time.Time) tea.Msg { return insertPreviewRefreshMsg{} })
}

func (h *Home) scheduleEmbeddedRefresh() tea.Cmd {
	if !h.embeddedMode || h.embeddedRefreshPending {
		return nil
	}
	h.embeddedRefreshPending = true
	if h.sessionInput != nil {
		if h.embeddedTerminal == nil {
			return h.startEmbeddedTerminalCmd()
		}
		return waitEmbeddedTerminalCmd(h.embeddedGeneration, h.embeddedTerminal)
	}
	delay := embeddedLocalRefreshInterval
	if h.insertModeRemoteName != "" {
		delay = embeddedRemoteRefreshInterval
	}
	return tea.Tick(delay, func(time.Time) tea.Msg { return embeddedRefreshMsg{} })
}

func (h *Home) startEmbeddedModeCmd() tea.Cmd {
	if h.sessionInput != nil {
		return tea.Batch(h.scheduleEmbeddedRefresh(), waitEmbeddedInputCmd(h.embeddedInput))
	}
	return tea.Batch(h.fetchSelectedPreview(), h.scheduleEmbeddedRefresh())
}

func (h *Home) embeddedSessionIs(sessionID string) bool {
	return h.embeddedMode && h.insertModeSessionID == sessionID
}

func (h *Home) embeddedRemoteSessionIs(remoteName, sessionID string) bool {
	return h.embeddedMode && h.insertModeRemoteName == remoteName && h.insertModeRemoteID == sessionID
}

// flushInsertBuf dispatches any buffered runes to the focused session as a
// single send-keys call, then clears the buffer. Called from the periodic
// timer (insertFlushMsg) and synchronously before any non-rune key (Enter,
// Esc, Backspace, arrows, ...) so the keystroke ordering observed by the
// target pane matches the order in which the user pressed them.
func (h *Home) flushInsertBuf() {
	h.insertFlushPending = false
	if h.insertBuf.Len() == 0 {
		return
	}
	text := h.insertBuf.String()
	h.insertBuf.Reset()
	h.dispatchInsertKey(text, false)
}

// dispatchInsertKey forwards literal text (optionally followed by Enter) to
// the target session and reports whether it was delivered. Dispatch order:
//  1. insertKeySink — test override that captures calls
//  2. insertKeySender — production persistent client (local tmux -C OR
//     remote SSH RPC; opened in enterInsertMode)
//  3. legacy fallback — fork+exec one tmux send-keys per call (slow but
//     unconditional; used when the persistent client failed to open)
func (h *Home) dispatchInsertKey(text string, sendEnter bool) bool {
	// Tests use insertKeySink to inspect calls without running tmux.
	if h.insertKeySink != nil {
		inst := h.resolveInsertTarget()
		if inst == nil {
			return false
		}
		if err := h.insertKeySink(inst, text, sendEnter); err != nil {
			h.setError(fmt.Errorf("insert mode send failed: %w", err))
			return false
		}
		return true
	}

	// Production: prefer the persistent KeySender. One fork+exec at
	// enterInsertMode; per-keystroke calls become stdin writes (local)
	// or amortize over SSH ControlMaster (remote).
	if h.insertKeySender != nil {
		if text != "" {
			if err := h.insertKeySender.SendKeys(text); err != nil {
				h.setError(fmt.Errorf("insert mode send-keys failed: %w", err))
				return false
			}
		}
		if sendEnter {
			if err := h.insertKeySender.SendEnter(); err != nil {
				h.setError(fmt.Errorf("insert mode send-enter failed: %w", err))
				return false
			}
		}
		return true
	}

	// Legacy fallback: per-call fork+exec via the Session's tmux helpers.
	// Hit only when OpenKeySender failed at enterInsertMode (rare). Remote
	// sessions never reach here because they error out at enterInsertMode
	// when no SSHRunner is configured.
	inst := h.resolveInsertTarget()
	if inst == nil {
		return false
	}
	tmuxSess := inst.GetTmuxSession()
	if tmuxSess == nil {
		h.exitInsertMode()
		h.setError(fmt.Errorf("insert mode: tmux session vanished"))
		return false
	}
	if text != "" {
		if err := tmuxSess.SendKeys(text); err != nil {
			h.setError(fmt.Errorf("insert mode send-keys failed: %w", err))
			return false
		}
	}
	if sendEnter {
		if err := tmuxSess.SendEnter(); err != nil {
			h.setError(fmt.Errorf("insert mode send-enter failed: %w", err))
			return false
		}
	}
	return true
}

// dispatchInsertNamedKey forwards a tmux named key (Up/Down/Left/Right/Tab/
// BTab/BSpace/C-c/C-d) to the focused session. Same dispatch precedence as
// dispatchInsertKey: test sink → persistent KeySender → legacy fork+exec.
func (h *Home) dispatchInsertNamedKey(key string) {
	if h.insertNamedKeySink != nil {
		inst := h.resolveInsertTarget()
		if inst == nil {
			return
		}
		if err := h.insertNamedKeySink(inst, key); err != nil {
			h.setError(fmt.Errorf("insert mode send named key failed: %w", err))
		}
		return
	}

	if h.insertKeySender != nil {
		if err := h.insertKeySender.SendNamedKey(key); err != nil {
			h.setError(fmt.Errorf("insert mode send-named-key failed: %w", err))
		}
		return
	}

	inst := h.resolveInsertTarget()
	if inst == nil {
		return
	}
	tmuxSess := inst.GetTmuxSession()
	if tmuxSess == nil {
		h.exitInsertMode()
		h.setError(fmt.Errorf("insert mode: tmux session vanished"))
		return
	}
	if err := tmuxSess.SendNamedKey(key); err != nil {
		h.setError(fmt.Errorf("insert mode send-named-key failed: %w", err))
	}
}

// resolveInsertTarget returns the local Instance for insert mode, or nil if
// the target is remote or has disappeared. Remote sessions never have an
// Instance — callers that need them (test sinks, legacy fork+exec fallback)
// will see nil here and bail; the dispatchInsert* functions already route
// remote sessions through h.insertKeySender before reaching this fallback.
func (h *Home) resolveInsertTarget() *session.Instance {
	if h.insertModeSessionID == "" {
		// Remote sessions are valid insert-mode targets but have no local
		// Instance. The non-sink dispatch path uses insertKeySender for
		// them; only test sinks call this resolver, and they're set up by
		// local-session tests.
		if h.insertModeRemoteID == "" {
			h.exitInsertMode()
			h.setError(fmt.Errorf("insert mode: no target session"))
		}
		return nil
	}
	inst := h.getInstanceByID(h.insertModeSessionID)
	if inst == nil {
		h.exitInsertMode()
		h.setError(fmt.Errorf("insert mode: target session no longer exists"))
		return nil
	}
	return inst
}

// renderInsertModeBar renders the bottom-of-screen indicator shown while
// insert mode is active. It replaces the standard help bar so the indicator
// is visible at every terminal width and so the help text (with its TUI
// navigation hints) doesn't mislead the user into thinking those bindings
// still apply.
func (h *Home) renderInsertModeBar() string {
	borderStyle := lipgloss.NewStyle().Foreground(ColorBorder)
	border := borderStyle.Render(repeatRune('─', max(0, h.width)))

	targetTitle := h.insertTargetDisplayName()

	badgeText := " -- INSERT -- "
	hint := "Esc to exit · Enter to submit"
	if h.embeddedMode {
		badgeText = " -- SESSION -- "
		if h.sessionInput != nil {
			sidebarAction := "hide sidebar"
			if h.embeddedSidebarHidden {
				sidebarAction = "show sidebar"
			}
			hint = "Ctrl+Alt+B " + sidebarAction + " · Ctrl+Q detach · direct tmux input"
		} else {
			hint = "Ctrl+Q detach · Ctrl+↑/↓ scroll · Esc forwarded · Enter submit"
		}
	}
	badge := lipgloss.NewStyle().
		Foreground(ColorBg).
		Background(ColorYellow).
		Bold(true).
		Padding(0, 1).
		Render(badgeText)

	infoStyle := lipgloss.NewStyle().Foreground(ColorText)
	hintStyle := lipgloss.NewStyle().Foreground(ColorComment)

	line := badge
	if targetTitle != "" {
		line += " " + infoStyle.Render("→ "+targetTitle)
	}
	line += "  " + hintStyle.Render(hint)

	return lipgloss.JoinVertical(lipgloss.Left, border, line)
}

// insertTargetDisplayName returns the title (or remote-qualified label) for
// the insert-mode target, so the bottom-bar indicator names something the
// user recognises even when typing into a remote session.
func (h *Home) insertTargetDisplayName() string {
	if h.insertModeRemoteName != "" {
		// Look up the remote session row for its title.
		h.remoteSessionsMu.RLock()
		defer h.remoteSessionsMu.RUnlock()
		for _, s := range h.remoteSessions[h.insertModeRemoteName] {
			if s.ID == h.insertModeRemoteID {
				return h.insertModeRemoteName + "/" + termtext.CleanField(s.Title)
			}
		}
		return h.insertModeRemoteName + "/" + h.insertModeRemoteID
	}
	if inst := h.getInstanceByID(h.insertModeSessionID); inst != nil {
		// #3639: the title as a non-blocking copy, cleaned where drawn.
		return termtext.CleanField(h.sessionTitle(inst))
	}
	return ""
}

// repeatRune is a thin wrapper so insert_mode.go doesn't introduce strings
// into the import set just for one call (matches the rest of home.go's
// pattern of building border lines).
func repeatRune(r rune, n int) string {
	if n <= 0 {
		return ""
	}
	buf := make([]rune, n)
	for i := range buf {
		buf[i] = r
	}
	return string(buf)
}
