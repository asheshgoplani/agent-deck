// Package sessionstatus is the single owner of the hook→status derivation
// logic shared by every surface that maps a session.HookStatus payload onto a
// session.Status (CLI cold-load, web read-path, TUI inotify watcher, and the
// transition daemon).
//
// Before this package, the same decision tree lived in three places:
//   - internal/session/instance.go (UpdateStatus's hook fast-path block)
//   - internal/web/snapshot_hook_refresh.go (applyHookStatusToMenuSession)
//   - the CLI cold-load path that funnels into UpdateStatus
//
// The duplicates drifted: codex's 20-second freshness for "running", the
// claude-acknowledged → idle transition, and the tool gate were all encoded
// inconsistently across surfaces, producing the parity bugs that V1.9
// PRIORITY plan calls out as theme T1.
//
// This package owns ONLY the hook→status mapping. The tmux pane-title
// fallback that lives downstream of the hook fast path in
// Instance.UpdateStatus is intentionally left where it is; extracting it
// requires the full event-bus rewrite which is v2.0 scope (master plan
// risk #1: "start by extracting *only* the hook→status mapping").
//
// Surfaces with a tmux fallback (CLI/TUI via Instance.UpdateStatus) call
// Derive with AllowStaleWaiting=false: stale "waiting" hooks fall through
// so the fallback can run. The web read-path has no per-request tmux
// budget, so it calls Derive with AllowStaleWaiting=true for tools that emit
// both start and stop edges. Legacy Codex notify emits only completion, so its
// web overlay lets waiting expire and trusts the refreshed snapshot (#2189).
package sessionstatus

import (
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Freshness windows. Mirror the constants in internal/session/instance.go
// (intentionally duplicated rather than re-exported to keep session/ free
// of an upward dependency on this package — see package doc).
const (
	HookFastPathWindow             = 2 * time.Minute
	CodexHookRunningFastPathWindow = 20 * time.Second
	CodexHookWaitingFastPathWindow = 5 * time.Second
)

// Input is the value-typed input to Derive. Surfaces construct it from
// whatever wire data they have (snapshot DTO, instance fields, hook file).
type Input struct {
	// Tool is the session's tool ID (e.g. "claude", "codex", "gemini",
	// "shell"). Tools outside the hook-emitting set leave PriorStatus
	// untouched.
	Tool string

	// PriorStatus is the surface's current best-guess status before the
	// hook overlay runs. For the web read-path this is the snapshot's
	// MenuSession.Status; for instance.go this is i.Status.
	PriorStatus session.Status

	// Hook is the latest hook payload for this instance, or nil if none
	// is available. A non-nil Hook with empty Status or zero UpdatedAt is
	// treated as malformed and ignored.
	Hook *session.HookStatus

	// Acknowledged signals that the user has attached to the session
	// since the last "waiting" event. When true and the tool is
	// claude-compatible/gemini, a fresh "waiting" hook resolves to
	// StatusIdle instead of StatusWaiting (matches Instance.UpdateStatus
	// at instance.go:2899). Codex ignores this bit by design.
	Acknowledged bool

	// Now is injected for deterministic freshness arithmetic. Tests pass
	// a fixed value; production passes time.Now().
	Now time.Time

	// AllowStaleWaiting toggles the surface asymmetry: when true, a
	// "waiting" hook overrides any non-stopped PriorStatus regardless of
	// freshness. When false, stale hooks fall through. See package doc.
	AllowStaleWaiting bool

	// InstanceID, when set, lets a fresh "dead" hook that is not the live
	// process's own exit be ignored, as Instance.UpdateStatus does
	// (session.HookDeadNotOwnProcess): one from a process older than the
	// newest spawn (issue #2853), or the one a restart killed after its spawn
	// began (issue #3264). Empty: the dead hook is taken at face value.
	InstanceID string

	// PaneEnd, when set, reports whether the session's process has ended
	// now: its tmux session is gone, or tmux keeps its dead pane
	// (remain-on-exit), whose exit code it then gives. Only a clean-exit hook
	// (issue #3603) asks it: the hook says the user quit, but only an ended
	// pane proves the process did. nil: unknown, and the clean exit leaves
	// the status as it is.
	PaneEnd func() (ended bool, exitCode int, haveExitCode bool)

	// PriorErrorFromExitCode says a published error was judged from a known
	// exit code (Instance.ErrorFromExitCode). Such an error is final: a
	// clean-exit hook does not turn a known crash into stopped once tmux no
	// longer holds the pane.
	PriorErrorFromExitCode bool
}

// Decision is the result of Derive. Status is the post-hook visible status;
// Applied indicates whether the hook overlay actually changed something
// (useful for diagnostic logging — V1.9 PRIORITY theme T3).
type Decision struct {
	Status  session.Status
	Applied bool
}

// IsHookEmittingTool returns true for tools that emit lifecycle hook files.
// Delegates to session.HookStatusTool, the single registry of hook-driven
// tools (#2222 was a hand-written copy of this predicate missing pi).
func IsHookEmittingTool(tool string) bool {
	return session.HookStatusTool(tool)
}

// freshnessFor returns the freshness window for a (tool, hookStatus) pair.
// Mirrors hookFastPathFreshnessForTool in instance.go:2767.
func freshnessFor(tool, hookStatus string) time.Duration {
	if !session.IsCodexCompatible(tool) {
		return HookFastPathWindow
	}
	switch hookStatus {
	case "waiting":
		return CodexHookWaitingFastPathWindow
	default:
		return CodexHookRunningFastPathWindow
	}
}

// Derive maps (tool, prior status, hook payload, acknowledged, clock) onto a
// final Decision. See package doc for the full contract.
func Derive(in Input) Decision {
	keep := Decision{Status: in.PriorStatus, Applied: false}

	// Stopped is user-intentional. Highest precedence; suppresses every
	// hook overlay.
	if in.PriorStatus == session.StatusStopped {
		return keep
	}

	if !IsHookEmittingTool(in.Tool) {
		return keep
	}
	if in.Hook == nil || in.Hook.Status == "" || in.Hook.UpdatedAt.IsZero() {
		return keep
	}

	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	fresh := now.Sub(in.Hook.UpdatedAt) <= freshnessFor(in.Tool, in.Hook.Status)

	switch in.Hook.Status {
	case "running":
		if !fresh {
			return keep
		}
		return Decision{Status: session.StatusRunning, Applied: true}

	case "waiting":
		// Acknowledged + claude/gemini → idle. Codex always surfaces
		// waiting because completion is attention-needed.
		if !fresh && !in.AllowStaleWaiting {
			return keep
		}
		// A /clear or /resume SessionEnd (issue #3603) says the process
		// meant to go on, not that it is alive: an error published from the
		// pane's death wins over it.
		if in.PriorStatus == session.StatusError && session.HookConversationSwitch(in.Hook.Status, in.Hook.Event) {
			return keep
		}
		if in.Acknowledged && !session.IsCodexCompatible(in.Tool) {
			return Decision{Status: session.StatusIdle, Applied: true}
		}
		return Decision{Status: session.StatusWaiting, Applied: true}

	case "dead":
		if !fresh {
			return keep
		}
		if session.HookDeadNotOwnProcess(in.InstanceID, in.Hook.Status, in.Hook.UpdatedAt) {
			// Not this process's exit, but the turn it carried
			// (PriorWaitingAt) is still evidence: unseen, a ready pane
			// reads waiting, not idle.
			if in.PriorStatus == session.StatusIdle && !in.Acknowledged &&
				!in.Hook.PriorWaitingAt.IsZero() && !session.IsCodexCompatible(in.Tool) {
				return Decision{Status: session.StatusWaiting, Applied: true}
			}
			return keep
		}
		return Decision{Status: session.StatusError, Applied: true}

	case session.HookStatusExited:
		// The user quit (issue #3603). Once the process has ended, the
		// shared terminal verdict decides (session.TerminalExitVerdict): a
		// retained pane's exit code first, then the record if it is this
		// launch's. A published status from before the exit (running,
		// waiting, or an error from a pass that ran before the background
		// SessionEnd landed) is stale then. A live pane, or no liveness
		// verdict, keeps it: the hook alone does not prove the process ended.
		if in.PaneEnd == nil {
			return keep
		}
		ended, code, haveCode := in.PaneEnd()
		if !ended {
			return keep
		}
		if !haveCode && in.PriorStatus == session.StatusError && in.PriorErrorFromExitCode {
			return keep
		}
		switch session.TerminalExitVerdict(in.InstanceID, in.Hook, code, haveCode) {
		case session.ExitClean:
			return Decision{Status: session.StatusStopped, Applied: true}
		case session.ExitCrash:
			return Decision{Status: session.StatusError, Applied: true}
		}
		return keep
	}
	return keep
}
