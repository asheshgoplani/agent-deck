package send

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// DefaultAgentReadyTimeout is the readiness budget for launch / StartWithMessage.
// Matches `session send --timeout` default so cold-start TUIs (Cursor, Claude+MCP)
// are not cut off early.
const DefaultAgentReadyTimeout = 10 * time.Minute

// startupPromptConfirmations is how many consecutive polls must see the tool
// prompt before the startup-window bypass below accepts it.
//
// A prompt drawn during the startup window is not proof the tool will keep
// what we type next. Claude Code paints its composer box early and then keeps
// mounting - MCP servers connecting, hooks firing, the remote-control bridge
// dialing - and keystrokes delivered into that window can be dropped as the
// input component remounts. Because the send is a single tmux send-keys of the
// whole message, what survives is a *tail*: the caller then presses Enter on a
// fragment, the agent answers the fragment, and the session looks entirely
// healthy afterwards. verifyPromptConsumedAfterLaunchAttributed cannot catch it either -
// it polls until the composer is rendered and holds no draft, i.e. until
// *something* was submitted, and never compares what landed against what was
// sent, so a submitted fragment reads as a clean delivery.
//
// Observed on a Claude launch carrying a 2183-byte --message-file: 88 bytes
// arrived, the closing paragraph, and the session sat idle for 18 hours.
//
// One sighting was the old bar. Requiring the prompt to still be there three
// polls later costs 400ms on a launch and takes the bypass out of the window
// where the pane is still being repainted. It cannot deadlock: a prompt that
// is really up stays up, and the surrounding timeout is unchanged.
const startupPromptConfirmations = 3

// shellReadyConfirmations is how many consecutive waiting/idle polls make a
// plain shell ready when it was never seen active. An agent TUI that reads
// idle may still be starting up (its status goes active a moment later), which
// is what the 16-poll floor below waits out: about 3.5 s on every send to an
// already idle session. A shell has no such startup phase (its "starting"
// window is handled by the prompt probe), so the floor buys it nothing.
//
// Two polls only keep a single unreadable or non-idle reading from counting.
// They are not a busy check: a shell that is running a quiet command reads
// waiting as well, with this floor as with the 16-poll one. What is typed
// then waits in the terminal until the shell reads it.
const shellReadyConfirmations = 2

// AgentReadyChecker abstracts the tmux surface readiness polling needs.
// *tmux.Session satisfies this interface.
type AgentReadyChecker interface {
	GetStatus() (string, error)
	CapturePaneFresh() (string, error)
}

// PromptGates enables tool-specific prompt visibility checks once GetStatus
// reports waiting/idle (or during the startup-window prompt probe below).
type PromptGates struct {
	ClaudeComposer      bool // IsClaudeCompatible tools: require ❯ composer line
	CodexPrompt         bool // IsCodexCompatible tools: require codex>/› prompt
	AntigravityComposer bool // IsAntigravityCompatible tools: require the composer, not a menu

	// RefuseOpenMenu (with CodexPrompt) makes an open Codex menu or dialog
	// end the wait with ErrMenuOpen at the point the session would otherwise
	// read ready, instead of waiting for the operator to answer it. Set for
	// a guarded `session send` (--require-input-prompt), which refuses rather
	// than waits. The Codex launch kickoff leaves it unset: it waits for a
	// startup dialog to clear, then types once (issue #3463).
	//
	// With AntigravityComposer it makes an Antigravity sign-in,
	// workspace-trust or first-run menu end the wait with an
	// *AntigravityMenuError (an ErrMenuOpen) once seen on
	// startupPromptConfirmations polls in a row, whatever the status. The
	// Antigravity launch kickoff sets it and queues the kickoff instead
	// (issue #3625).
	RefuseOpenMenu bool
}

// ErrMenuOpen is returned (wrapped) by WaitForAgentReady when
// PromptGates.RefuseOpenMenu is set and the pane shows an open menu or
// dialog. Nothing has been typed when it is returned.
var ErrMenuOpen = errors.New("interactive menu open")

// errMenuOpenNoKeys is the ErrMenuOpen WaitForAgentReady returns.
var errMenuOpenNoKeys = fmt.Errorf("%w: input prompt unavailable; no keys typed", ErrMenuOpen)

// codexPane is what a codex pane offers a sender.
type codexPane int

const (
	codexPaneNotReady codexPane = iota // no composer (busy, drawing, unreadable)
	codexPaneComposer                  // the composer, no menu open
	codexPaneMenu                      // a picker or dialog is open
)

func classifyCodexPane(content string) codexPane {
	if tmux.CodexMenuOpen(content) {
		return codexPaneMenu
	}
	if tmux.NewPromptDetector("codex").HasPrompt(content) {
		return codexPaneComposer
	}
	return codexPaneNotReady
}

// captureCodexPane classifies a fresh capture; an unreadable pane is not ready.
func captureCodexPane(target AgentReadyChecker) codexPane {
	raw, err := target.CapturePaneFresh()
	if err != nil {
		return codexPaneNotReady
	}
	return classifyCodexPane(tmux.StripANSI(raw))
}

// WaitForAgentReady waits until the agent accepts keyboard input.
//
// Primary path: GetStatus active → waiting/idle transition (same as the TUI).
// Secondary path (#cursor-launch): during tmux's startup window GetStatus can
// return "starting" without re-capturing the pane when window_activity is flat,
// even though the tool prompt is already on screen and the user can type.
// When status is "starting", probe CapturePaneFresh directly for a tool prompt.
func WaitForAgentReady(target AgentReadyChecker, tool string, timeout time.Duration, gates PromptGates) error {
	const pollInterval = 200 * time.Millisecond
	if timeout <= 0 {
		timeout = DefaultAgentReadyTimeout
	}
	maxAttempts := int(timeout / pollInterval)
	if maxAttempts < 1 {
		maxAttempts = 1
	}

	sawActive := false
	readyCount := 0
	startupPromptSeen := 0
	startupMenuSeen := 0
	codex := gates.CodexPrompt || strings.EqualFold(tool, "codex")
	antigravity := gates.AntigravityComposer || tool == "antigravity"
	antigravityMenuSeen := 0
	paneGoneSeen := 0

	for attempt := 0; attempt < maxAttempts; attempt++ {
		time.Sleep(pollInterval)

		// Issue #3625: an Antigravity pane whose process exited (for
		// example "No, exit" at the workspace-trust menu) never shows a
		// composer. Two readings in a row, so one indeterminate probe does
		// not end the wait.
		if antigravity {
			if paneProcessGone(target) {
				paneGoneSeen++
				if paneGoneSeen >= paneGoneConfirmations {
					return fmt.Errorf("%w before the Antigravity composer was ready", ErrPaneExited)
				}
			} else {
				paneGoneSeen = 0
			}
		}

		status, err := target.GetStatus()
		if err != nil {
			// A poll that could not read the session is not evidence the
			// prompt is still up. Only an unbroken run of sightings counts,
			// so an unreadable poll restarts it rather than carrying it.
			startupPromptSeen = 0
			startupMenuSeen = 0
			antigravityMenuSeen = 0
			readyCount = 0
			continue
		}

		// Issue #3625: a guarded wait (the launch kickoff, a guarded send)
		// ends at an Antigravity sign-in, workspace-trust or first-run menu
		// instead of waiting for a person to answer it. Nothing is typed.
		if antigravity && gates.RefuseOpenMenu {
			if menu := captureAntigravityMenu(target); menu != "" {
				antigravityMenuSeen++
				if antigravityMenuSeen >= startupPromptConfirmations {
					return &AntigravityMenuError{Menu: menu}
				}
			} else {
				antigravityMenuSeen = 0
			}
		}

		// Startup-window bypass: prompt visible in pane but GetStatus still
		// "starting" because prompt detection only runs on activity changes.
		if status == "starting" && codex {
			// One capture answers both questions. A menu seen on as many
			// polls in a row as a prompt needs ends a guarded wait.
			switch captureCodexPane(target) {
			case codexPaneComposer:
				startupMenuSeen = 0
				startupPromptSeen++
				if startupPromptSeen >= startupPromptConfirmations {
					time.Sleep(300 * time.Millisecond)
					return nil
				}
			case codexPaneMenu:
				startupPromptSeen = 0
				if gates.RefuseOpenMenu {
					startupMenuSeen++
					if startupMenuSeen >= startupPromptConfirmations {
						return errMenuOpenNoKeys
					}
				}
			default:
				startupPromptSeen = 0
				startupMenuSeen = 0
			}
			readyCount = 0
			continue
		}
		if status == "starting" {
			if paneShowsReadyPrompt(target, tool, gates) {
				startupPromptSeen++
				if startupPromptSeen >= startupPromptConfirmations {
					time.Sleep(300 * time.Millisecond)
					return nil
				}
				readyCount = 0
				continue
			}
			// A prompt that came and went was a transient paint, not a
			// tool waiting for input. Start counting again.
			startupPromptSeen = 0
			readyCount = 0
			continue
		}

		// Out of the startup window. A later return to "starting" is a fresh
		// startup, not a continuation of the run we were counting.
		startupPromptSeen = 0
		startupMenuSeen = 0

		if status == "active" {
			sawActive = true
			readyCount = 0
			continue
		}

		if status == "waiting" || status == "idle" {
			readyCount++
		} else {
			readyCount = 0
		}

		alreadyReady := readyCount >= 10 && attempt >= 15
		if IsShellLikeTool(tool) {
			alreadyReady = readyCount >= shellReadyConfirmations
		}
		if (sawActive && (status == "waiting" || status == "idle")) || alreadyReady {
			// Antigravity's login and workspace-trust menus may be idle but
			// must never receive a startup prompt or its submitting Enter.
			if antigravity && !paneShowsReadyPrompt(target, tool, gates) {
				continue
			}
			if gates.ClaudeComposer {
				if rawContent, captureErr := target.CapturePaneFresh(); captureErr == nil && !HasCurrentComposerPrompt(tmux.StripANSI(rawContent)) {
					continue
				}
			}
			if gates.CodexPrompt {
				// An unreadable pane is not a composer: the kickoff and its
				// Enter must never land on a dialog nobody saw.
				switch captureCodexPane(target) {
				case codexPaneMenu:
					if gates.RefuseOpenMenu {
						return errMenuOpenNoKeys
					}
					continue
				case codexPaneNotReady:
					continue
				}
			}
			if tool == "cursor" {
				if rawContent, captureErr := target.CapturePaneFresh(); captureErr == nil {
					content := tmux.StripANSI(rawContent)
					detector := tmux.NewPromptDetector("cursor")
					if !detector.HasPrompt(content) {
						continue
					}
				}
			}
			time.Sleep(300 * time.Millisecond)
			if gates.CodexPrompt {
				// A second sighting, 300ms after the first and just before
				// the caller types. One frame without a dialog's footer row
				// (a capture taken mid-redraw) reads as a composer; the
				// dialog is back on the next frame.
				switch captureCodexPane(target) {
				case codexPaneComposer:
					return nil
				case codexPaneMenu:
					if gates.RefuseOpenMenu {
						return errMenuOpenNoKeys
					}
				}
				continue
			}
			return nil
		}
	}

	if antigravity {
		return fmt.Errorf("%w after %s; check the session for sign-in, workspace trust, or setup prompts", ErrAntigravityNotReady, timeout)
	}
	return fmt.Errorf("agent not ready after %s", timeout)
}

func paneShowsReadyPrompt(target AgentReadyChecker, tool string, gates PromptGates) bool {
	raw, err := target.CapturePaneFresh()
	if err != nil {
		return false
	}
	content := tmux.StripANSI(raw)
	if gates.CodexPrompt || strings.EqualFold(tool, "codex") {
		return codexComposerReady(content)
	}
	if gates.AntigravityComposer || tool == "antigravity" {
		return tmux.NewPromptDetector("antigravity").HasPrompt(content)
	}
	if paneLooksBusy(content) {
		return false
	}
	if gates.ClaudeComposer {
		return HasCurrentComposerPrompt(content)
	}
	return tmux.NewPromptDetector(tool).HasPrompt(content)
}

// codexComposerReady reports whether a codex pane (ANSI stripped) shows its
// composer and no open dialog. Codex's startup dialogs (hooks review, folder
// trust, update) draw their selected option as "› 1. ...", which the prompt
// check alone reads as the "› " composer; typing a message there and pressing
// Enter would pick that option (issue #3463).
//
// It asks tmux.CodexMenuOpen rather than the substate, where a usage-limit or
// auth banner outranks the menu: the model-switch picker is drawn under such
// a banner.
func codexComposerReady(content string) bool {
	return classifyCodexPane(content) == codexPaneComposer
}

func paneLooksBusy(content string) bool {
	lower := strings.ToLower(content)
	return strings.Contains(lower, "ctrl+c to interrupt") ||
		strings.Contains(lower, "esc to interrupt")
}

// ErrAntigravityNotReady is returned (wrapped) by WaitForAgentReady when an
// Antigravity composer did not appear within the timeout. The wait types
// nothing, so nothing has been typed when it is returned (issue #3625).
var ErrAntigravityNotReady = errors.New("Antigravity composer not ready")

// ErrPaneExited is returned (wrapped) by WaitForAgentReady when the agent's
// pane process has exited, so no composer can ever appear (issue #3625).
var ErrPaneExited = errors.New("agent process exited")

// Antigravity setup menus WaitForAgentReady can report (AntigravityMenuError).
const (
	AntigravityMenuWorkspaceTrust = tmux.AntigravitySetupMenuWorkspaceTrust
	AntigravityMenuSignIn         = tmux.AntigravitySetupMenuSignIn
	AntigravityMenuSetup          = tmux.AntigravitySetupMenuFirstRun
)

// AntigravityMenuError is the ErrMenuOpen WaitForAgentReady returns for an
// Antigravity setup menu. Menu is one of the AntigravityMenu* constants,
// never pane text.
type AntigravityMenuError struct{ Menu string }

func (e *AntigravityMenuError) Error() string {
	return fmt.Sprintf("%v (Antigravity %s prompt)", errMenuOpenNoKeys, e.Menu)
}

func (e *AntigravityMenuError) Unwrap() error { return ErrMenuOpen }

// paneGoneConfirmations is how many polls in a row must find the pane's
// process gone before an Antigravity wait ends with ErrPaneExited.
const paneGoneConfirmations = 2

// paneLiveness is the liveness surface *tmux.Session offers. A checker
// without it (test fakes) is never reported gone.
type paneLiveness interface {
	Exists() bool
	IsPaneDead() bool
}

// paneProcessGone reports whether target's tmux session is gone or its pane
// process has exited.
func paneProcessGone(target AgentReadyChecker) bool {
	live, ok := target.(paneLiveness)
	if !ok {
		return false
	}
	return !live.Exists() || live.IsPaneDead()
}

// captureAntigravityMenu is the Antigravity setup menu a fresh capture shows
// (tmux.AntigravitySetupMenu), or "" (also for an unreadable pane).
func captureAntigravityMenu(target AgentReadyChecker) string {
	raw, err := target.CapturePaneFresh()
	if err != nil {
		return ""
	}
	return tmux.AntigravitySetupMenu(tmux.StripANSI(raw))
}
