package tmux

import (
	"strings"
	"sync"
	"time"
)

// Moved from internal/tmux/version_warning.go.
//
// ResetVersionWarningOnceForTest clears the sync.Once so tests can exercise
// the repeat-call path. Not for production use.
func ResetVersionWarningOnceForTest() {
	versionWarningOnce = sync.Once{}
}

// Moved from internal/tmux/viewers_cache.go.
//
// expireViewersCacheForTest makes the socket's next refresh due now.
func expireViewersCacheForTest(socketName string) {
	viewersCacheMu.Lock()
	defer viewersCacheMu.Unlock()
	if entry := viewersCache[socketName]; entry != nil {
		entry.nextRefresh = time.Time{}
	}
}

// Moved from internal/tmux/tmux_socket_recovery.go.
//
// resetSocketMismatchCacheForTest clears every cached verdict.
func resetSocketMismatchCacheForTest() {
	socketMismatchMu.Lock()
	defer socketMismatchMu.Unlock()
	socketMismatchCache = map[string]socketMismatchVerdict{}
}

// Moved from internal/tmux/tmux_socket_recovery.go.
//
// setSocketMismatchProbeForTest swaps the classifier and returns a restore func.
func setSocketMismatchProbeForTest(probe func(string) bool) func() {
	socketMismatchMu.Lock()
	defer socketMismatchMu.Unlock()

	prev := probeSocketProtocolMismatch
	probeSocketProtocolMismatch = probe
	return func() {
		socketMismatchMu.Lock()
		defer socketMismatchMu.Unlock()
		probeSocketProtocolMismatch = prev
	}
}

// Moved from internal/tmux/pipemanager.go.
//
// reapable reports whether this verdict authorises a signal. Exactly one does.
func (v parentageVerdict) reapable() bool { return v == parentageOrphaned }

// Moved from internal/tmux/tmux_session_env.go.
//
// ReconnectSessionWithStatus creates a Session with pre-initialized state based on previous status
// This restores the exact status state across app restarts:
//   - "idle" (gray): acknowledged=true, cooldown expired
//   - "waiting" (yellow): acknowledged=false, cooldown expired
//   - "active" (green): will be recalculated based on actual content changes
func ReconnectSessionWithStatus(tmuxName, displayName, workDir, command string, previousStatus string) *Session {
	sess := ReconnectSession(tmuxName, displayName, workDir, command)

	switch previousStatus {
	case "error":
		// "error" is shared by startup timeouts and live tool failures (auth,
		// connection, unavailable model). Do not make that lossy persisted value
		// terminal. GetStatus reclassifies current pane content; the distinctive
		// timeout hold remains recoverable because a reconnected session has no
		// fresh startup generation.
		sess.lastStableStatus = "error"

	case "idle":
		// Session was acknowledged (user saw it) - restore as GRAY
		sess.stateTracker = &StateTracker{
			lastHash:       "",                                // Will be set on first GetStatus
			lastChangeTime: time.Now().Add(-10 * time.Second), // Cooldown expired
			acknowledged:   true,
		}
		sess.lastStableStatus = "idle"

	case "waiting", "active":
		// Session needs attention - restore as YELLOW
		// Active sessions will show green when content changes
		sess.stateTracker = &StateTracker{
			lastHash:       "",                                // Will be set on first GetStatus
			lastChangeTime: time.Now().Add(-10 * time.Second), // Cooldown expired
			acknowledged:   false,
		}
		sess.lastStableStatus = "waiting"

	default:
		// Unknown status - default to waiting
		sess.lastStableStatus = "waiting"
	}

	return sess
}

// Moved from internal/tmux/frame_classify.go.
//
// ClassifyPaneFrame runs the pane-tail detectors of GetStatus over one frame
// for the given tool and returns the frame-only verdict, in GetStatus order:
// model-unavailable no-op → error banner → busy indicator → background work
// (never over an open menu or an error, issue #2473) → prompt indicator. It
// is the scoring oracle for the golden pane corpus (testdata/status_corpus)
// and shares every helper with GetStatus, so a detector change is scored
// against real frames before it ships.
func ClassifyPaneFrame(tool, content string) FrameVerdict {
	s := &Session{DisplayName: "frame", detectedTool: strings.ToLower(strings.TrimSpace(tool))}
	s.mu.Lock()
	defer s.mu.Unlock()
	content = s.prepareFrame(StripANSI(content))
	if s.classifyFrameLocked(content) == SubstateModelUnavailable {
		return FrameError
	}
	if s.hasErrorBannerIndicator(content) {
		return FrameError
	}
	if s.hasBusyIndicator(content) {
		return FrameActive
	}
	if s.markBackgroundWorkActiveLocked(content, 0, s.DisplayName) {
		return FrameActive
	}
	if s.hasPromptIndicator(content) {
		return FrameWaiting
	}
	return FrameUnknown
}

// Moved from internal/tmux/frame_classify.go.
//
// FrameVerdict is what one captured pane frame says on its own, with no
// history (no spinner grace, no acknowledgement, no debounce): the verdict
// GetStatus would reach for that frame on a first call.
type FrameVerdict string

// Moved from internal/tmux/frame_classify.go.
const (
	FrameActive  FrameVerdict = "active"
	FrameWaiting FrameVerdict = "waiting"
	FrameError   FrameVerdict = "error"
	// FrameUnknown means the frame carries no recognised cue at all;
	// GetStatus then falls back to history (last stable status / waiting).
	FrameUnknown FrameVerdict = "unknown"
)

// Moved from internal/tmux/tmux_theme_statusbar.go.
//
// Moved from internal/tmux/tmux_theme_statusbar.go.
func currentTmuxThemeStyle() tmuxThemeStyle {
	return tmuxThemeStyleFor(resolvedAgentDeckTheme())
}
