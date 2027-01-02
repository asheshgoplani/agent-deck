package session

import (
	"log/slog"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// errorRecheckInterval - how often to recheck sessions that don't exist
// Ghost sessions (in JSON but not in tmux) are rechecked at this interval
// instead of every 500ms tick, dramatically reducing subprocess spawns
const errorRecheckInterval = 30 * time.Second

// resumeCheckRetryDelay is the wait between the two sessionHasConversationData
// checks in buildClaudeResumeCommand (Issue #662). SessionEnd writes are
// observed to finish within ~100-150ms in practice; 200ms gives headroom
// without noticeably slowing the restart path when there truly is no jsonl.
var resumeCheckRetryDelay = 200 * time.Millisecond

// clearRebindMtimeGrace is the mtime gap (candidate.mtime - current.mtime)
// above which UpdateHookStatus treats a smaller candidate as a legitimate
// user-initiated new session (e.g. /clear) instead of a stale flap (issue
// #856). 5s is well above the ~2s hook poll cadence — a #661 flap touches
// both files within that window — but well below the time it takes a user
// to type /clear and a follow-up prompt.
var clearRebindMtimeGrace = 5 * time.Second

// hookPinPaneActivity reads the pane's last-activity time (unix seconds, 0
// when unknown) for the terminal-hook hold below. A var so tests can replay a
// pane that has been quiet for hours without waiting for it.
var hookPinPaneActivity = func(s *tmux.Session) int64 {
	if s == nil {
		return 0
	}
	return s.GetCachedWindowActivity()
}

// hookHeldByTerminalEventLocked reports whether a pi "waiting" hook event
// (turn_end, session_start) still decides status after its freshness window
// (issue #2896). pi writes no hook between turns, so a quiet idle session's
// last event is that turn end: expiring it after hookFastPathWindow handed a
// session that sat at its prompt for days back to the pane alone, which could
// keep reading a stale frame as running. The hold lasts until the next hook
// event or new pane activity after the window (activity inside the window is
// the turn's own final redraw). An unknown activity time (cold cache) keeps
// the hold: a new turn writes turn_start. Only "waiting" holds: a stale
// session_shutdown ("dead") may have dropped to a fallback shell, and a stale
// running event is what the window exists to expire. Caller holds i.mu.
func (i *Instance) hookHeldByTerminalEventLocked() bool {
	if !strings.EqualFold(strings.TrimSpace(i.Tool), "pi") ||
		i.hookStatus != "waiting" || i.hookLastUpdate.IsZero() {
		return false
	}
	activity := hookPinPaneActivity(i.tmuxSession)
	return activity <= 0 || activity <= i.hookLastUpdate.Add(hookFastPathWindow).Unix()
}

func hookFastPathFreshnessForTool(tool, hookStatus string) time.Duration {
	return hookFastPathFreshness(IsCodexCompatible(tool), hookStatus)
}

// hookFastPathFreshness is hookFastPathFreshnessForTool for a caller that
// already knows whether the tool is Codex-compatible (a status pass).
func hookFastPathFreshness(codexCompatible bool, hookStatus string) time.Duration {
	if !codexCompatible {
		return hookFastPathWindow
	}

	// Codex hook events are turn-based and can be sparse depending on command mode.
	// Keep running freshness short, but preserve completion/waiting signals longer so
	// the user can reliably see attention-needed state.
	switch hookStatus {
	case "waiting":
		return codexHookWaitingFastPathWindow
	default:
		return codexHookRunningFastPathWindow
	}
}

// shellForegroundRunning reports whether a "shell" tool session currently has a
// genuine non-interactive foreground process running (e.g. "node" from
// `yarn dev`, "java" from `mvn spring-boot:run`). It returns false for the
// interactive shell itself and for interactive foreground programs (editors,
// pagers, system monitors, remote shells, multiplexers) that are really waiting
// for the user rather than doing background work — otherwise opening vim or
// sitting at an ssh prompt would show a perpetual running indicator.
//
// It relies on the pane-info cache warmed once per tick by RefreshPaneInfoCache
// (TUI backgroundStatusUpdate / Web refreshStatuses / CLI status refresh). When
// the cache is cold the lookup misses and this returns false, preserving the
// historical "shell maps to idle" behavior. Caller must hold i.mu.
//
// The feature is opt-in via [status] shell_running_indicator (default false):
// the interactive-program denylist cannot be complete, so without the flag a
// shell sitting at a psql/REPL/fzf prompt would flip everyone's historical
// "shell → idle" default to running.
//
// Staleness guards — only fresh pane info may promote idle→running:
//   - GetCachedPaneInfoSnapshot enforces the cache-wide 4s TTL (2 ticks).
//   - A dead pane (#{pane_dead}) means the command already exited.
//   - A snapshot taken before this instance's last start describes a previous
//     same-name session (kill+recreate within the TTL), not this one.
func (i *Instance) shellForegroundRunning(pass *StatusUpdatePass) bool {
	if i.tmuxSession == nil {
		return false
	}
	cfg := pass.UserConfig()
	if cfg == nil || !cfg.Status.ShellRunningIndicator {
		return false
	}
	paneInfo, snapshotAt, ok := tmux.GetCachedPaneInfoSnapshot(i.tmuxSession.TmuxName())
	if !ok || paneInfo.Dead || paneInfo.CurrentCommand == "" {
		return false
	}
	if !i.lastStartTime.IsZero() && snapshotAt.Before(i.lastStartTime) {
		return false
	}
	cmd := paneInfo.CurrentCommand
	if isShellBinary(cmd) || isInteractiveForegroundProgram(cmd) {
		return false
	}
	return true
}

// neverStarted reports whether this session was added but never started, so an
// absent tmux session is expected rather than a fault. Two conditions must both
// hold (caller holds i.mu):
//
//  1. The instance was added in THIS process (addedThisProcess), not reloaded
//     from storage. A reloaded session whose tmux later dies is a genuine error
//     (instance_cli_parity_test.go TestUpdateStatus_CLIvsTUIParity_Error builds
//     a reloaded struct literal, so addedThisProcess is false there).
//  2. Start() was never called (lastStartTime is zero). A started-then-killed
//     session has a non-zero lastStartTime and must surface as error
//     (lifecycle_regression_test.go phase5).
//  3. The status is still the pristine post-add state (idle or starting).
//
// A session reloaded from storage (every CLI call, the web server, the TUI
// after a restart) qualifies through storedNeverStarted instead of (1).
func (i *Instance) neverStarted() bool {
	if !i.lastStartTime.IsZero() {
		return false
	}
	if i.addedThisProcess {
		return i.Status == StatusIdle || i.Status == StatusStarting
	}
	return i.storedNeverStarted()
}

// storedNeverStarted reports whether a session reloaded from storage carries
// no durable trace of ever having run (caller holds i.mu). Without it, a
// session added by one process and read by another (`add` then `list`, the
// web menu, the phone) turned from idle into error/unknown-exit once the
// grace period passed, and that error was then written back to storage.
//
// Every one of these must be empty: the persisted start stamp
// (LastStartedAt, written by every Start/Restart since #1704), an attach
// (LastAccessedAt), durable agent activity, a hook record and every
// tool conversation id. A session that ran under a binary older than the
// start stamp still carries one of the others, so it keeps its error.
// The stored status must still be the pristine post-add one (idle or
// starting): a stored error with no start stamp is a start that failed
// before tmux existed (spawn failure, failed queued start), which must
// stay error.
func (i *Instance) storedNeverStarted() bool {
	if i.Status != StatusIdle && i.Status != StatusStarting {
		return false
	}
	if !i.LastStartedAt.IsZero() || !i.LastAccessedAt.IsZero() {
		return false
	}
	if !i.lastActivityAt.IsZero() && i.lastActivityAt.After(i.CreatedAt) {
		return false
	}
	if i.hookStatus != "" || !i.hookLastUpdate.IsZero() {
		return false
	}
	for _, id := range []string{
		i.ClaudeSessionID, i.GeminiSessionID, i.OpenCodeSessionID, i.CodexSessionID,
		i.PiSessionID, i.CopilotSessionID, i.GenericSessionID,
	} {
		if id != "" {
			return false
		}
	}
	return true
}

// UpdateStatus updates the session status by checking tmux.
// Thread-safe: acquires write lock to protect Status, Tool, and internal cache fields.
// debounceFlipFromRunning decides whether a tmux-derived status that flips AWAY
// from running should be held for one confirming sample. It returns the status
// to apply, the next value for the pending marker, and whether the flip was
// HELD (the caller applies `apply` and returns early when held is true).
//
// Held only on the FIRST tmux-inferred running→{waiting,error} sample (pending
// was false): a long single tool-call past the hook freshness window, or a
// transient CapturePane failure during subprocess churn, can present that flip
// for one tick and then recover. A genuinely dead pane (tmux raw "inactive")
// and a "dead" hook are real terminal signals and are never debounced. Pure for
// testability.
func debounceFlipFromRunning(prev, derived Status, tmuxRaw, hookStatus string, pending bool) (apply Status, nextPending bool, held bool) {
	flipAwayFromRunning := (derived == StatusWaiting || derived == StatusError) &&
		tmuxRaw != "inactive" && hookStatus != "dead"
	if prev == StatusRunning && flipAwayFromRunning && !pending {
		return StatusRunning, true, true
	}
	return derived, false, false
}

// SeedLiveStatusPrior hands a fresh Instance the verdict an earlier pass of
// the SAME long-lived process reached for it, so the running→waiting/error
// debounce (debounceFlipFromRunning) can hold across passes. The notify
// daemon reloads every Instance from storage on each pass; without this seam
// each pass looked like a one-shot process (statusSampledLive false), the
// hold never applied, and a single misread frame in a long turn became a
// real running→waiting transition event (status-detection audit 2026-09-23).
// A one-shot process must NOT call it: a persisted status is a guess, not an
// observation. No-op for an empty status.
func (i *Instance) SeedLiveStatusPrior(status Status, flipPending bool) {
	if status == "" {
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.Status = status
	i.statusSampledLive = true
	i.tmuxFlipFromRunningPending = flipPending
}

// LiveStatusPrior returns what SeedLiveStatusPrior needs on the next pass:
// the status this process settled and whether a flip away from running is
// pending confirmation. sampled is false when this process never settled a
// verdict itself (nothing worth carrying).
func (i *Instance) LiveStatusPrior() (status Status, flipPending bool, sampled bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.Status, i.tmuxFlipFromRunningPending, i.statusSampledLive
}

// shouldDebounceTmuxFlipForPass is shouldDebounceTmuxFlipForTool answered
// from the pass's config (a nil pass reads it per call, as before).
func shouldDebounceTmuxFlipForPass(pass *StatusUpdatePass, tool string) bool {
	return tool == "" || pass.IsClaudeCompatible(tool) || pass.IsCodexCompatible(tool) || pass.IsAntigravityCompatible(tool) ||
		tool == "gemini" || tool == "hermes" || tool == "kimi" || tool == "cursor"
}

// setCodexGenerationEvidence copies the durable notify edge pair into the
// instance. Unlike tmuxFlipFromRunningPending, these fields survive a fresh
// CLI process because they are retained in the hook status file.
func (i *Instance) setCodexGenerationEvidence(status *HookStatus) {
	if status == nil || !IsCodexCompatible(i.Tool) {
		return
	}
	if status.codexCompletionConsumed {
		i.codexStartedGeneration, i.codexCompletedGeneration = "", ""
		i.codexStartedSessionID, i.codexCompletedSessionID = "", ""
		return
	}
	if status.CodexStartedGeneration == "" && status.CodexCompletedGeneration == "" &&
		status.CodexStartedSessionID == "" && status.CodexCompletedSessionID == "" {
		return
	}
	i.codexStartedGeneration = strings.TrimSpace(status.CodexStartedGeneration)
	i.codexCompletedGeneration = strings.TrimSpace(status.CodexCompletedGeneration)
	i.codexStartedSessionID = strings.TrimSpace(status.CodexStartedSessionID)
	i.codexCompletedSessionID = strings.TrimSpace(status.CodexCompletedSessionID)
	if i.codexInvalidatingGeneration != i.codexStartedGeneration {
		i.codexInvalidatingGeneration = ""
	}
}

// codexCompletionConverged is deliberately fail-closed. Only the same retained
// generation, for the same non-empty session bound to this instance, proves a
// completed turn. Missing, mismatched, and superseded evidence stays subject
// to the conservative running debounce.
func (i *Instance) codexCompletionConverged() bool {
	if !IsCodexCompatible(i.Tool) || i.codexStartedGeneration == "" ||
		i.codexInvalidatingGeneration == i.codexStartedGeneration ||
		i.codexStartedGeneration != i.codexCompletedGeneration ||
		i.codexStartedSessionID == "" ||
		i.codexStartedSessionID != i.codexCompletedSessionID {
		return false
	}
	return i.CodexSessionID != "" && i.codexStartedSessionID == i.CodexSessionID
}

func (i *Instance) shouldBypassCodexWaitingDebounce(derived Status) bool {
	return derived == StatusWaiting && i.codexCompletionConverged()
}

// invalidateCodexCompletionOnRunning makes completion-only proof one-turn
// evidence. Once tmux authoritatively observes newer running activity, turn
// A's completion must not let a later transient waiting sample masquerade as
// completion of turn B. Persist a host-owned consumption marker first, then
// clear the warm instance only after that write succeeds.
// Caller must hold i.mu. The method drops it around all durable coordination.
func (i *Instance) invalidateCodexCompletionOnRunning() {
	if !IsCodexCompatible(i.Tool) || i.codexStartedGeneration == "" ||
		i.codexStartedGeneration != i.codexCompletedGeneration {
		return
	}
	generation := i.codexCompletedGeneration
	i.codexInvalidatingGeneration = generation
	// The durable operation can briefly retry a non-blocking host lock and can
	// perform filesystem I/O. Never expose Instance.mu across either operation.
	i.mu.Unlock()
	consumed, err := consumeCodexCompletionEvidence(i.ID, generation)
	i.mu.Lock()
	if err != nil {
		sessionLog.Debug("consume_codex_completion_evidence_failed",
			slog.String("instance", i.ID),
			slog.String("error", err.Error()),
		)
		return
	}
	if consumed {
		if i.codexStartedGeneration == generation && i.codexCompletedGeneration == generation {
			i.codexStartedGeneration, i.codexCompletedGeneration = "", ""
			i.codexStartedSessionID, i.codexCompletedSessionID = "", ""
		}
		if i.codexInvalidatingGeneration == generation {
			i.codexInvalidatingGeneration = ""
		}
	}
}

// terminatedPaneStatusFor is terminatedPaneStatus answering the tool checks
// from pass's config (nil: read per call).
func (i *Instance) terminatedPaneStatusFor(pass *StatusUpdatePass) Status {
	var sample func() (int, bool)
	if i.tmuxSession != nil {
		sample = i.tmuxSession.PaneDeadExitStatus
	}
	exitCode, haveExitCode := launchExitEvidence(pass, i.ID, i.Tool, sample)
	if !haveExitCode {
		exitCode, haveExitCode = i.trackedCommandExitReceipt()
	}
	status, substate := classifyTerminatedPaneFor(pass, exitCode, haveExitCode, i.Tool, i.terminatedPaneHookStatusLocked(pass))
	status, substate = i.classifyCustomCommandExit(status, substate, exitCode, haveExitCode)
	i.terminatedPaneSubstate = substate
	i.terminatedPaneHadExitCode = haveExitCode
	i.setTerminatedPaneExitCode(exitCode, haveExitCode)
	return status
}

// applyTerminatedPaneStatusOf is applyTerminatedPaneStatus with the tmux
// session to ask for the exit status; nil skips that probe, for a session a
// listing already proved gone (no pane left to hold an exit status). pass
// answers the tool checks from its config (nil: read per call).
func (i *Instance) applyTerminatedPaneStatusOf(pass *StatusUpdatePass, tmuxSession *tmux.Session) {
	tool, instanceID := i.Tool, i.ID
	receiptPath := i.trackedCommandExitReceiptPath()
	paneDeadExitStatus := i.paneDeadExitStatusForTest
	hookStatus := i.terminatedPaneHookStatusLocked(pass)

	i.mu.Unlock()
	spawnGen := spawnGenerationSnapshot(instanceID)
	var sample func() (int, bool)
	if tmuxSession != nil {
		sample = paneDeadExitStatus
		if sample == nil {
			sample = tmuxSession.PaneDeadExitStatus
		}
	}
	exitCode, haveExitCode := launchExitEvidence(pass, instanceID, tool, sample)
	if !haveExitCode && receiptPath != "" {
		exitCode, haveExitCode = readCommandExitReceipt(receiptPath)
	}
	status, substate := classifyTerminatedPaneFor(pass, exitCode, haveExitCode, tool, hookStatus)
	cleanExit := status == StatusStopped && TerminalExitVerdict(instanceID, readHookStatusFile(instanceID), exitCode, haveExitCode) == ExitClean
	i.mu.Lock()

	if i.Status != StatusStopped {
		prevStatus := i.Status
		status, substate = i.classifyCustomCommandExit(status, substate, exitCode, haveExitCode)
		i.Status = status
		i.terminatedPaneSubstate = substate
		i.terminatedPaneHadExitCode = haveExitCode
		i.setTerminatedPaneExitCode(exitCode, haveExitCode)
		if status == StatusStopped && !cleanExit {
			i.observedStopPending = true
			i.observedStopPrevStatus = prevStatus
			i.observedStopSpawnGen = spawnGen
		} else {
			i.observedStopPending = false
		}
	}
}

// classifyCustomCommandExit uses tmux's retained pane status for an explicit
// shell command. A successful command is idle; a failed command needs attention.
func (i *Instance) tracksCommandExit() bool {
	return i.Tool == "shell" && i.Command != "" && i.TrackCommandExit
}

func (i *Instance) classifyCustomCommandExit(status Status, substate Substate, code int, known bool) (Status, Substate) {
	if !i.tracksCommandExit() || !known {
		return status, substate
	}
	if code == 0 {
		return StatusIdle, SubstateProcessExited
	}
	return StatusError, SubstateProcessExited
}

func (i *Instance) setTerminatedPaneExitCode(code int, known bool) {
	i.terminatedPaneExitCode = nil
	if known && i.tracksCommandExit() {
		i.terminatedPaneExitCode = &code
	}
}

// ExitCode returns the observed custom-command exit code, including zero.
// The result is absent while the command is running or the pane has no exit evidence.
func (i *Instance) ExitCode() *int {
	if i == nil {
		return nil
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.exitCodeLocked()
}

// exitCodeLocked is ExitCode; the caller holds mu.
func (i *Instance) exitCodeLocked() *int {
	if i.terminatedPaneSubstate != SubstateProcessExited ||
		(i.Status != StatusIdle && i.Status != StatusError) || i.terminatedPaneExitCode == nil {
		return nil
	}
	code := *i.terminatedPaneExitCode
	return &code
}

// launchExitEvidence carries a Claude launch's dead-pane exit code across
// processes and past tmux dropping the pane (issue #3603): sample asks tmux
// (nil: no pane left to ask), a nonzero code it reports is kept for the
// launch whose token was current before the sample (sampleLaunchPaneExit),
// and with none reported the kept one is used. Other tools only sample.
func launchExitEvidence(pass *StatusUpdatePass, instanceID, tool string, sample func() (int, bool)) (int, bool) {
	if !pass.IsClaudeCompatible(tool) {
		if sample == nil {
			return 0, false
		}
		return sample()
	}
	if code, have := sampleLaunchPaneExit(instanceID, sample); have {
		return code, true
	}
	return launchExitCode(instanceID)
}

// ErrorFromExitCode reports whether the session reads error from its dead
// pane's known exit code, a verdict no hook record reopens (issue #3603).
// Published to the web overlay, which can no longer read the code once tmux
// has dropped the pane.
func (i *Instance) ErrorFromExitCode() bool {
	if i == nil {
		return false
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.Status == StatusError && i.terminatedPaneHadExitCode
}

// terminatedPaneHookStatusLocked is the hook status a dead pane is judged by
// (i.mu held). It reads the hook file at the decision itself, so an end
// record the watcher has not delivered (the TUI after an attach, the daemon,
// the CLI) still counts, and it sets aside evidence that is not about this
// process's end (issue #3603):
//   - the newer of the in-memory record and an end record on disk (dead,
//     exited or a conversation switch) decides: a crash written after an
//     older cached clean exit is a crash.
//   - "exited" (the user quit) counts only when it is the current launch's
//     (exitedRecordFromCurrentLaunch); otherwise it is no evidence either way.
//   - a SessionEnd of /clear or /resume (HookConversationSwitch) ended the
//     conversation, not the process: a pane gone after it is judged like one
//     gone after "dead".
func (i *Instance) terminatedPaneHookStatusLocked(pass *StatusUpdatePass) string {
	hs := &HookStatus{Status: i.hookStatus, Event: i.hookEvent, UpdatedAt: i.hookLastUpdate}
	if disk := i.endRecordOnDiskLocked(pass); disk != nil && !disk.UpdatedAt.Before(hs.UpdatedAt) {
		hs = disk
	}
	switch {
	case hs.Status == HookStatusExited:
		if !HookCleanExitOfCurrentLaunch(i.ID, hs) {
			return ""
		}
	case HookConversationSwitch(hs.Status, hs.Event):
		return "dead"
	}
	return hs.Status
}

// endRecordOnDiskLocked is the instance's hook file when it holds a record
// that ends a process or a conversation (dead, exited, or a conversation
// switch), else nil (i.mu held). A Codex record from a foreign thread is not
// this pane's.
func (i *Instance) endRecordOnDiskLocked(pass *StatusUpdatePass) *HookStatus {
	if i.ID == "" || !pass.HookStatusTool(i.Tool) {
		return nil
	}
	hs := readHookStatusForPass(i.ID)
	if hs == nil || (hs.Status != "dead" && hs.Status != HookStatusExited && !HookConversationSwitch(hs.Status, hs.Event)) {
		return nil
	}
	if pass.IsCodexCompatible(i.Tool) && i.codexHookFromForeignThread(hs) {
		return nil
	}
	return hs
}

// exitedRecordFromCurrentLaunch reports whether a clean-exit record belongs
// to the instance's current launch, so a previous process's /exit cannot
// turn a later crash into stopped (issue #3603). Claude runs SessionEnd in
// the background: the handler of a quit process can start after the next
// launch began, so no timestamp says which process quit. The record's
// launch says it:
//   - a hook generation on the record: the readers already refuse a record
//     from another generation, so it is this launch's.
//   - else its launch token (launch_token.go) must be the instance's current
//     one.
//   - no current token stored: the launch predates tokens. Without a spawn
//     stamp either there is no other launch to be confused with; with one,
//     ownership cannot be established, and ambiguous evidence is not a
//     confirmed clean exit.
//
// Whatever it carries, a record from before the newest spawn began
// (HookDeadFromEarlierSpawn) is never the current launch's: an older binary
// restarts without rotating the token, so a previous launch's token can
// still match.
func exitedRecordFromCurrentLaunch(instanceID string, hs *HookStatus) bool {
	if HookDeadFromEarlierSpawn(instanceID, HookStatusExited, hs.UpdatedAt) {
		return false
	}
	if hs.HookGeneration != "" {
		return true
	}
	if current, ok := currentLaunchToken(instanceID); ok {
		return hs.LaunchToken == current
	}
	if hs.LaunchToken != "" {
		return false
	}
	_, spawned := spawnBeganAt(instanceID)
	return !spawned
}

// HookCleanExitOfCurrentLaunch reports whether hs is the user's clean exit
// ("exited", issue #3603) of the instance's current launch
// (exitedRecordFromCurrentLaunch).
func HookCleanExitOfCurrentLaunch(instanceID string, hs *HookStatus) bool {
	return hs != nil && hs.Status == HookStatusExited && instanceID != "" &&
		exitedRecordFromCurrentLaunch(instanceID, hs)
}

// ExitVerdict is how an agent process that is no longer running ended, as
// far as the evidence goes (TerminalExitVerdict).
type ExitVerdict int

const (
	// ExitUnresolved: no exit code and no end record of this launch yet.
	// Claude's SessionEnd runs in the background, so its record may still
	// be on its way.
	ExitUnresolved ExitVerdict = iota
	// ExitClean: exit code 0, or the user quit this launch (issue #3603).
	ExitClean
	// ExitCrash: a nonzero exit code, or a dead / conversation-switch record
	// of this launch's process.
	ExitCrash
)

// TerminalExitVerdict is the one reading of an ended process's evidence that
// every surface shares (TUI, daemon and CLI through the dead-pane classifier,
// fleet recovery, web GET): a known exit code first, and it is final; then
// the hook record, taken only when it is the current launch's. hs is the
// record from the canonical reader (generation checks applied).
func TerminalExitVerdict(instanceID string, hs *HookStatus, exitCode int, haveExitCode bool) ExitVerdict {
	if !haveExitCode {
		exitCode, haveExitCode = launchExitCode(instanceID)
	}
	if haveExitCode {
		if exitCode == 0 {
			return ExitClean
		}
		return ExitCrash
	}
	if hs == nil {
		return ExitUnresolved
	}
	switch {
	case hs.Status == HookStatusExited:
		if HookCleanExitOfCurrentLaunch(instanceID, hs) {
			return ExitClean
		}
	case hs.Status == "dead" || HookConversationSwitch(hs.Status, hs.Event):
		if !HookDeadNotOwnProcess(instanceID, "dead", hs.UpdatedAt) {
			return ExitCrash
		}
	}
	return ExitUnresolved
}

// ExitVerdict is TerminalExitVerdict for a session whose tmux session is
// gone (no exit code left to read), from its hook file on disk.
func (i *Instance) ExitVerdict() ExitVerdict {
	if i == nil || i.ID == "" {
		return ExitUnresolved
	}
	return TerminalExitVerdict(i.ID, readHookStatusFile(i.ID), 0, false)
}

// lateCleanExitOnDiskLocked reports whether a dead pane judged error may be
// judged again because the hook file now holds the current launch's clean
// exit (i.mu held). Claude's SessionEnd hook runs in the background, so its
// record can land after the pane is gone and the verdict is out. A verdict
// from a known exit code is final.
func (i *Instance) lateCleanExitOnDiskLocked(pass *StatusUpdatePass) bool {
	if i.Status != StatusError || i.terminatedPaneHadExitCode {
		return false
	}
	return HookCleanExitOfCurrentLaunch(i.ID, i.endRecordOnDiskLocked(pass))
}

// ReopenErrorForLateCleanExit lets a clean-exit record that arrives after its
// dead pane was judged error reopen that verdict (issue #3603): the next
// status pass judges the pane again instead of keeping error for the
// confirmed-ghost interval. Used by readers that see the record outside
// UpdateHookStatus (the transition daemon skips that for a row that is not
// live). No-op unless the hook file holds the current launch's clean exit.
func (i *Instance) ReopenErrorForLateCleanExit() {
	if i == nil {
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.lateCleanExitOnDiskLocked(nil) {
		i.lastErrorCheck = time.Time{}
	}
}

// classifyTerminatedPane is the pure decision behind terminatedPaneStatus,
// split out so the clean-exit-vs-crash rule can be exercised without a live
// tmux server. See terminatedPaneStatus for the full rationale.
//
// hookStatus is the instance's last-known hook-reported status ("running",
// "waiting", "idle", "dead", or "" if no hook was ever observed). It is the
// fix for issue #2091: a hook-emitting tool (Claude, Codex, ...) that
// finishes its turn fires a Stop-edge hook BEFORE its pane necessarily goes
// away, so when the pane vanishes without a captured exit code (no
// remain-on-exit), that recorded hook status is the deciding evidence — not
// a blind per-tool guess:
//
//   - hookStatus "waiting"/"idle": the tool already reported a clean turn
//     completion. Losing the pane after that is not a crash signal — the
//     TOCTOU the issue describes is exactly the classifier ignoring this
//     already-recorded fact. → StatusStopped.
//   - hookStatus "running"/"starting"/"dead": a turn was still in flight (or
//     the hook itself reported a dead session) when the pane vanished — a
//     real crash. → StatusError.
//   - hookStatus "exited": the tool reported that the user quit it (Claude's
//     SessionEnd for /exit or logout, issue #3603). → StatusStopped.
//   - hookStatus "" (no hook record ever seen for this session): there is no
//     evidence either way. The historical default is preserved (StatusError)
//     for backward compatibility, but SubstateUnknownExit says this verdict
//     is a guess, not a fact (see pattern_unknown_as_first_class_state) —
//     callers must not treat it as a confirmed crash for e.g. auto-restart.
func classifyTerminatedPane(exitCode int, haveExitCode bool, tool string, hookStatus string) (Status, Substate) {
	return classifyTerminatedPaneFor(nil, exitCode, haveExitCode, tool, hookStatus)
}

// classifyTerminatedPaneFor is classifyTerminatedPane answering HookStatusTool
// from pass's config (nil: read per call).
func classifyTerminatedPaneFor(pass *StatusUpdatePass, exitCode int, haveExitCode bool, tool string, hookStatus string) (Status, Substate) {
	if haveExitCode {
		if exitCode == 0 {
			return StatusStopped, SubstateNone
		}
		return StatusError, SubstateNone
	}
	if tool == "opencode" {
		return StatusStopped, SubstateNone
	}
	// Only a hook-emitting tool records a hookStatus that means anything here:
	// it is the turn-end-edge evidence the doc comment above describes.
	if pass.HookStatusTool(tool) {
		switch hookStatus {
		case "waiting", "idle", HookStatusExited:
			return StatusStopped, SubstateNone
		case "":
			return StatusError, SubstateUnknownExit
		}
	}
	return StatusError, SubstateNone
}

func (i *Instance) UpdateStatus() error {
	return i.updateStatus(nil, true)
}

// probeTmuxExists is called with i.mu held and returns with it held. tmux can
// wait for a busy server, so status readers must not wait behind this probe.
// With a pass, the pass's listing of the session's socket can prove the
// session absent without a has-session per row (listedAbsent).
//
// Start() keeps the same tmux.Session and stopRevision, so its lastStartTime
// is part of 'current' too: a probe that answered from before Start's
// new-session (a listing, or a has-session) must not overwrite 'starting'.
//
// An indeterminate probe (the server's socket refused the connect while a
// server still holds it: on macOS, a busy live server, #3634) also
// returns current=false. It says nothing about the session, so every caller
// keeps the row's last status, exactly as for a superseded probe.
func (i *Instance) probeTmuxExists(pass *StatusUpdatePass) (exists, listedAbsent, current bool) {
	s := i.tmuxSession
	stopRevision := i.stopRevision
	started := i.lastStartTime
	i.mu.Unlock()
	state, listedAbsent := s.ExistsListedState(func() map[string]struct{} { return pass.listedSessions(s.SocketName) })
	i.mu.Lock()
	if state == tmux.LivenessIndeterminate {
		return false, false, false
	}
	return state == tmux.LivenessPresent, listedAbsent, i.tmuxSession == s && i.stopRevision == stopRevision && i.lastStartTime.Equal(started)
}

// listingAloneProvesDead reports whether a pass listing's absence may stand
// for this row without its own has-session (i.mu held). Only a row already
// recorded dead (error, stopped) or never started: a listing is up to
// passSessionListMaxAge old, and a row last seen in any other status (running,
// waiting, idle, starting, queued) written error from it would page its
// parent if another process had just (re)created the session.
func (i *Instance) listingAloneProvesDead() bool {
	return i.Status == StatusError || i.Status == StatusStopped || i.neverStarted()
}

// passSessionListMaxAge bounds how long a pass trusts one listing of a socket.
// A long pass re-lists rather than judging late rows against an old listing.
//
// A listing is a snapshot (aged from before list-sessions ran): a session
// created after it reads as absent until the listing ages out, where a
// per-row has-session would have seen it. So only a row already recorded dead
// takes the listing's word (listingAloneProvesDead); a row last seen live
// confirms with its own has-session, and a Start() during the probe makes it
// stale (probeTmuxExists). For a dead row the window is this age, under the
// 1.5 s start grace.
// A long pass pays one more list-sessions per socket per age, not per row.
const passSessionListMaxAge = 250 * time.Millisecond

// passListSessionNames lists one socket's sessions for a pass; a variable so
// tests can interleave a start or a slow listing with it.
var passListSessionNames = tmux.ListSessionNamesOnSocket

type passSessionListing struct {
	at    time.Time
	names map[string]struct{} // nil: the listing failed; rows probe on their own
}

// listedSessions returns the session names on socket, listed at most once per
// passSessionListMaxAge for the whole pass (one list-sessions per socket
// instead of a has-session and a list-panes per dead row). Concurrent workers
// share one listing. Nil for a nil pass or a failed listing.
func (p *StatusUpdatePass) listedSessions(socket string) map[string]struct{} {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	for {
		if l, ok := p.listed[socket]; ok && time.Since(l.at) < passSessionListMaxAge {
			p.mu.Unlock()
			return l.names
		}
		ready := p.listing[socket]
		if ready == nil {
			break
		}
		p.mu.Unlock()
		<-ready
		p.mu.Lock()
	}
	if p.listing == nil {
		p.listing = make(map[string]chan struct{})
	}
	ready := make(chan struct{})
	p.listing[socket] = ready
	p.mu.Unlock()
	at := time.Now() // before listing: a session created while it runs is missing
	names, err := passListSessionNames(socket)
	if err != nil {
		names = nil
	}
	p.mu.Lock()
	if p.listed == nil {
		p.listed = make(map[string]passSessionListing)
	}
	p.listed[socket] = passSessionListing{at: at, names: names}
	delete(p.listing, socket)
	close(ready)
	p.mu.Unlock()
	return names
}

// ForceNextStatusCheck clears the idle polling optimization so the next
// UpdateStatus() performs a full check instead of short-circuiting.
// Call this before UpdateStatus() when a status-affecting change was made
// externally (e.g. the u key toggling acknowledged state).
func (i *Instance) ForceNextStatusCheck() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.lastIdleCheck = time.Time{}
}

// Substate returns the additive Honest-Status-v2 refinement for this session
// (see Substate). It reads the live tmux pane and classifies it; SubstateNone
// when there is no tmux session, the pane is dead, or the tool has no substate
// heuristics. This is an enrichment of Status, not a replacement — it never
// changes the canonical status reported by GetStatus/UpdateStatus.
// An auth hold overrides both accessors: a session whose agent EXITED on a
// credential failure has no pane left to classify, so the tmux layer honestly
// reports SubstateNone — which is exactly the blindness that made a fleet-wide
// 401 look like anonymous mass death. The hold is the durable memory of the last
// live verdict, so surfacing it here gives every reporting layer (TUI glyph, CLI
// status --json, web, transition events) the auth-401 substate for a dead
// session without any of them changing.
func (i *Instance) Substate() Substate {
	if held, _ := i.IsAuthHeld(); held {
		i.setShownTranscriptLimit(limitVerdict{})
		return SubstateAuth401
	}
	// A RECENT quota rejection is checked before the pane verdict, including the
	// pane's auth banner: it is the latest assistant turn and a 429 proves the
	// request was authenticated, so a stale "Please run /login" line still in the
	// scrollback must not win on category order and mislabel a session whose
	// credentials demonstrably work.
	//
	// "Recent" is load-bearing rather than decorative. A 429 only proves
	// authentication AT ITS OWN TIMESTAMP, so an old one must not mask newer pane
	// evidence — a freshly rendered 401, or a dropped socket that never arms the
	// credential hold. usageLimited enforces that bound (usageLimitMaxAge), which
	// is what keeps this ordering honest (#1802).
	//
	// The same verdict also carries the other transcript-derived kinds,
	// model-limit and account-blocked (limit-guard bugs 2 and 4), at the same
	// precedence: each is the latest assistant turn and a structured rejection.
	limit := i.transcriptLimit()
	i.setShownTranscriptLimit(limit)
	if limit.Kind != SubstateNone {
		return limit.Kind
	}
	if s := i.getTerminatedPaneSubstate(); s != SubstateNone {
		return s
	}
	tmuxSess := i.GetTmuxSession()
	if tmuxSess == nil {
		return SubstateNone
	}
	ev := tmuxSess.GetSubstateEvidence()
	sub, liveSpinner := ev.Substate, ev.LiveSpinner
	// Codex: the pane cannot tell a finished turn from an idle composer, the
	// rollout can (#3483). Only a bare, empty composer is refined.
	sub = i.codexIdleSubstate(sub, ev.CodexAtComposer && codexComposerEmpty(ev.CodexRaw))
	// Antigravity under a wrapper command: read the frame with agy's rules
	// (#3624).
	sub = i.antigravityPaneSubstate(sub, tmuxSess)
	// The substate capture can be newer than the waiting-hook probe. Use its
	// narrow current-composer cue, never generic running text in scrollback.
	if sub == SubstateRunning && liveSpinner {
		i.mu.Lock()
		if IsClaudeCompatible(i.Tool) && (i.Status == StatusWaiting || i.Status == StatusIdle) &&
			!blockingHookInGrace(i.hookEvent, i.hookLastUpdate, time.Now()) {
			i.Status = StatusRunning
			tmuxSess.ResetAcknowledged()
		}
		i.mu.Unlock()
	}
	// The frame just read is hook-lag evidence too (see hook_lag.go); feed it
	// back so status and substate describe the same frame.
	i.absorbCompletedTurnSample()
	return i.reconcileSubstate(sub)
}

// SubstateDetail returns free-text detail for the substate the last
// classification produced (the codex usage-limit retry time; for
// background-work the in-flight task, e.g. "workflow comms-followon-round3
// 3/5 · 18m32s"; for a transcript-derived usage-limit / model-limit /
// account-blocked the reason the session waits, e.g. "weekly limit · resets
// 12pm (Europe/Berlin)", "Fable 5.1"), or "".
// Call after Substate/CachedSubstate; it reads the cached value and never
// captures the pane.
func (i *Instance) SubstateDetail() string {
	// The transcript verdict outranks every pane verdict in Substate, so its
	// detail outranks theirs here. Without it a session waiting out a quota
	// read as an anonymous stall (limit-guard bug 3).
	i.mu.RLock()
	shown := i.shownTranscriptLimit
	i.mu.RUnlock()
	if isTranscriptLimitSubstate(shown.Kind) {
		return shown.Detail
	}
	if work := i.BackgroundWork(); work.InFlight() {
		return work.Summary()
	}
	tmuxSess := i.GetTmuxSession()
	if tmuxSess == nil {
		return ""
	}
	if tmuxSess.CachedSubstate() == tmux.SubstateBackgroundWork && i.GetStatusThreadSafe() != StatusRunning {
		return "" // a vetoed stale workflow row (see reconcileBackgroundSubstate)
	}
	return tmuxSess.CachedSubstateDetail()
}

// setShownTranscriptLimit records the transcript verdict Substate is about to
// report (or the zero verdict when it reports something else) for
// SubstateDetail. Acquires its own lock; callers must not already hold i.mu.
func (i *Instance) setShownTranscriptLimit(v limitVerdict) {
	i.mu.Lock()
	i.shownTranscriptLimit = v
	i.mu.Unlock()
}

// getTerminatedPaneSubstate returns the terminated-pane substate recorded by
// classifyTerminatedPane, gated on the session still being in StatusError
// from that same terminated-pane path — any later real status change
// (restart, hook activity) must not keep surfacing a stale verdict. Acquires
// its own lock; callers must not already hold i.mu.
func (i *Instance) getTerminatedPaneSubstate() Substate {
	i.mu.RLock()
	defer i.mu.RUnlock()
	if i.Status != StatusError && i.Status != StatusIdle {
		return SubstateNone
	}
	return i.terminatedPaneSubstate
}

// CachedSubstate returns the last substate computed by a prior status check
// WITHOUT capturing the pane. Use it on the TUI render hot path; the background
// status loop keeps the value fresh.
// Like Substate, an auth hold wins — read from the in-memory mirror so the
// render path stays filesystem-free.
func (i *Instance) CachedSubstate() Substate {
	if i.AuthHeldCached() {
		return SubstateAuth401
	}
	// Deliberately NOT wired for usage-limit: this path must stay
	// filesystem-free, and nothing in the background status pass populates a
	// usage-limit mirror, so a branch here would be dead on the TUI/Web/transition
	// surfaces while looking supported. usage-limit is a live-Substate signal in
	// this change (CLI/JSON/fleet); wiring the cached path belongs with whatever
	// populates it. See usagelimit.go (#1802).
	if s := i.getTerminatedPaneSubstate(); s != SubstateNone {
		return s
	}
	tmuxSess := i.GetTmuxSession()
	if tmuxSess == nil {
		return SubstateNone
	}
	return i.reconcileSubstate(tmuxSess.CachedSubstate())
}

// TryCachedSubstate is CachedSubstate for TUI draw paths, which must never
// queue behind a writer of mu (#1753, #3639): ok is false when the lock is
// busy, and the caller draws the render snapshot's copy instead.
func (i *Instance) TryCachedSubstate() (Substate, bool) {
	if !i.mu.TryRLock() {
		return SubstateNone, false
	}
	auth := i.authHeld
	term := SubstateNone
	if i.Status == StatusError || i.Status == StatusIdle {
		term = i.terminatedPaneSubstate
	}
	i.mu.RUnlock()
	if auth {
		return SubstateAuth401, true
	}
	if term != SubstateNone {
		return term, true
	}
	tmuxSess := i.GetTmuxSession()
	if tmuxSess == nil {
		return SubstateNone, true
	}
	return i.tryReconcileSubstate(tmuxSess.CachedSubstate())
}

// TryExitCode is ExitCode for TUI draw paths: ok is false when mu is busy.
func (i *Instance) TryExitCode() (*int, bool) {
	if i == nil {
		return nil, true
	}
	if !i.mu.TryRLock() {
		return nil, false
	}
	defer i.mu.RUnlock()
	return i.exitCodeLocked(), true
}

// ParsePersistedStatus validates a persisted row.Status string against the
// known Status enum (issue #3420). Unknown or empty values return ("", false)
// so callers can reject them and fall back to a full reload rather than
// injecting unexpected values into in-memory state.
func ParsePersistedStatus(raw string) (Status, bool) {
	switch Status(raw) {
	case StatusRunning, StatusWaiting, StatusIdle, StatusError, StatusStarting, StatusStopped:
		return Status(raw), true
	default:
		return "", false
	}
}

// ApplyObservedStatus applies a validated persisted runtime status in place
// onto an existing Instance without reconstructing the registry (issue #3420),
// reconciling tmux acknowledgment and transient probe clocks to match the full
// load path (LoadWithGroupsSnapshot / convertToInstances / CarryOverReloadState).
// Even when the persisted status matches i.Status, tmux acknowledgment is
// reconciled so drifted acknowledgment state is restored.
//
// persistedAck is the row's acknowledged column (the user's "seen" mark, kept
// outside the registry snapshot). As in the full load, it decides a waiting
// row: acknowledged stays seen, unacknowledged becomes unseen. Ignoring it
// would turn a waiting session the user just looked at back to waiting on the
// next unrelated observation write. Reports whether status or tmux
// acknowledgment changed.
func (i *Instance) ApplyObservedStatus(next Status, persistedAck bool) bool {
	return i.ApplyObservedStatusAt(next, persistedAck, time.Time{})
}

// ApplyObservedStatusAt is ApplyObservedStatus with the row's visit time
// (acknowledged_at, zero when unknown). The row can be older than a turn
// this instance holds as unseen (a Stop the observation was read before):
// an idle or seen verdict that would hide that turn is not applied, unless
// the row's visit, or a later one here, comes after it.
func (i *Instance) ApplyObservedStatusAt(next Status, persistedAck bool, persistedAckAt time.Time) bool {
	if i == nil {
		return false
	}
	if _, ok := ParsePersistedStatus(string(next)); !ok {
		return false
	}
	// A stopped or error row leaves the seen mark alone: no tmux call, so
	// the caller never waits behind a pane respawn.
	i.mu.Lock()
	if next == StatusStopped || next == StatusError {
		defer i.mu.Unlock()
		return i.setObservedStatusLocked(next)
	}
	// The seen mark is written outside i.mu: the tmux session's lock can be
	// held by a pane respawn (a subprocess), and status readers must not
	// wait behind it. The revision (AckGeneration) is read first: the mark
	// is written only if no input landed since (a hook, a visit, a busy
	// sample, a new pane), and the status only if none landed after the
	// mark either. Otherwise this older row is dropped; the next status
	// pass reads the newer input.
	tmuxSess := i.tmuxSession
	var gen uint64
	if tmuxSess != nil {
		gen = tmuxSess.AckGeneration()
	}
	i.mu.Unlock()
	acked := tmuxSess != nil && tmuxSess.IsAcknowledged()

	i.mu.Lock()
	// On a tie the local visit wins: it is the same visit, stored at
	// milliseconds, and only the local copy knows its precision.
	visit, exact := persistedAckAt, false
	if last, lastExact := i.lastVisit(); !last.Before(visit) {
		visit, exact = last, lastExact
	}
	hidesTurn := i.hookSeenMarkHidesTurnLocked(visit, exact)
	// With no visit time on either side the mark cannot be ordered, but such
	// an idle row records no visit (normal paths stamp one): a live turn this
	// instance shows as unseen is newer than it, so the row cannot hide it.
	liveUnseen := visit.IsZero() && i.hookStatus == "waiting" &&
		tmuxSess != nil && !acked &&
		HookTurnUnseen(&HookStatus{Status: i.hookStatus, Event: i.hookEvent, UpdatedAt: i.hookLastUpdate,
			ReceivedAt: i.hookReceivedAt, PriorWaitingAt: i.hookPriorWaitingAt}, visit, exact)
	if (next == StatusIdle && (hidesTurn || liveUnseen)) || i.tmuxSession != tmuxSess {
		// The idle verdict and its seen mark go together: keep both out.
		i.mu.Unlock()
		return false
	}
	if tmuxSess == nil {
		defer i.mu.Unlock()
		return i.setObservedStatusLocked(next)
	}
	force := i.Status != next
	i.mu.Unlock()

	var ack, noteVisit bool
	switch next {
	case StatusWaiting:
		// A waiting row follows its persisted seen mark, matching the full
		// load (convertToInstances rebuilds waiting as unseen, then
		// ApplySharedAcknowledged(true) when the acknowledged column is set).
		// The stored mark covers only turns before its visit: a turn this
		// instance holds as unseen (for example one a restart record
		// replaced) stays unseen, as in SetAcknowledgedFromSharedAt.
		ack = persistedAck && !hidesTurn
		noteVisit = ack
		force = force && !ack
	case StatusIdle:
		// Idle reconciles to acknowledged even when status is unchanged so
		// an unacknowledged tmux session matches the full-load path.
		ack, noteVisit = true, true
	}
	// Running/starting is authoritative (never acknowledged), as in the
	// full load, which ignores the acknowledged column for them.
	ackChanged, ok, rev := tmuxSess.ReconcileAcknowledgedRev(gen, ack, force)
	if !ok {
		return false
	}
	// The final check and the status and visit writes are one in-memory
	// step (CommitAtRevision): every input that moves the revision, a busy
	// sample included, lands wholly before it (the row is dropped) or after
	// it (that input's own status pass decides next).
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.tmuxSession != tmuxSess {
		return ackChanged
	}
	published := false
	tmuxSess.CommitAtRevision(rev, func() {
		if testHookObservedRevChecked != nil {
			testHookObservedRevChecked()
		}
		if noteVisit {
			i.noteVisit(persistedAckAt, false)
		}
		published = i.setObservedStatusLocked(next)
	})
	return published || ackChanged
}

// testHookObservedRevChecked, when set by a test, runs in
// ApplyObservedStatusAt between the row's final revision check and its
// status and visit writes, inside their one step (CommitAtRevision).
var testHookObservedRevChecked func()

// setObservedStatusLocked applies an observed status and resets the probe
// clocks it makes stale. Reports whether the status changed. Caller holds
// i.mu.
func (i *Instance) setObservedStatusLocked(next Status) bool {
	if i.Status == next {
		return false
	}
	i.Status = next
	if next != StatusError && next != StatusStopped {
		i.lastErrorCheck = time.Time{}
	}
	if next != StatusIdle {
		i.lastIdleCheck = time.Time{}
	}
	return true
}

// ApplyObservedLastAccessed updates LastAccessedAt in place from a persisted
// runtime observation without reconstructing the Instance (issue #3420).
// Monotonic: an older timestamp never rewinds a newer local access. Reports
// whether LastAccessedAt moved forward.
func (i *Instance) ApplyObservedLastAccessed(at time.Time) bool {
	if i == nil || at.IsZero() {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if at.After(i.LastAccessedAt) {
		i.LastAccessedAt = at
		return true
	}
	return false
}

// CarryOverReloadState hands in-memory per-session state that a storage reload
// cannot rebuild from SQLite from the outgoing sessions to their replacements.
//
// Cached tmux substate is transferred by Instance ID so the sidebar's detail
// line survives reloads. Transient probe throttles (lastErrorCheck,
// lastIdleCheck, lastKnownActivity) are carried ONLY when the session/spawn
// identity is proven unchanged (issue #3420); a genuine spawn or identity
// change invalidates old probe clocks so the new session is probed freshly.
func CarryOverReloadState(prev, next []*Instance) {
	for _, p := range reloadCarryPairs(prev, next) {
		p.next.InheritCachedSubstate(p.prev)
	}
	carryOverSameIdentityState(prev, next)
}

// sameReloadIdentity reports whether prev and next represent the same session
// and spawn identity. Any change to tmux target, socket, spawn timestamp,
// creation time, tool, command, wrapper, or project path returns false so
// transient probe throttles are invalidated.
func sameReloadIdentity(prev, next *Instance) bool {
	if prev == nil || next == nil || prev == next || prev.ID != next.ID {
		return false
	}
	prevTS, nextTS := prev.GetTmuxSession(), next.GetTmuxSession()
	if (prevTS == nil) != (nextTS == nil) {
		return false
	}
	if prevTS != nil && prevTS.TmuxName() != nextTS.TmuxName() {
		return false
	}
	prev.mu.RLock()
	prevSocket := prev.TmuxSocketName
	prevStarted := prev.LastStartedAt
	prevCreated := prev.CreatedAt
	prevTool := prev.Tool
	prevCmd := prev.Command
	prevWrap := prev.Wrapper
	prevPath := prev.ProjectPath
	prev.mu.RUnlock()

	next.mu.RLock()
	nextSocket := next.TmuxSocketName
	nextStarted := next.LastStartedAt
	nextCreated := next.CreatedAt
	nextTool := next.Tool
	nextCmd := next.Command
	nextWrap := next.Wrapper
	nextPath := next.ProjectPath
	next.mu.RUnlock()

	return prevSocket == nextSocket &&
		prevStarted.Equal(nextStarted) &&
		prevCreated.Equal(nextCreated) &&
		prevTool == nextTool &&
		prevCmd == nextCmd &&
		prevWrap == nextWrap &&
		prevPath == nextPath
}

func carryOverSameIdentityState(prev, next []*Instance) {
	oldByID := make(map[string]*Instance, len(prev))
	for _, inst := range prev {
		if inst != nil {
			oldByID[inst.ID] = inst
		}
	}
	for _, nextInst := range next {
		if nextInst == nil {
			continue
		}
		prevInst := oldByID[nextInst.ID]
		if !sameReloadIdentity(prevInst, nextInst) {
			continue
		}
		// Defer live verification to first use. Reload itself must not
		// launch a tmux client for each row.
		if ts := nextInst.GetTmuxSession(); ts != nil {
			ts.InheritSetup(prevInst.GetTmuxSession())
		}
		prevInst.mu.RLock()
		prevStatus := prevInst.Status
		prevErrCheck := prevInst.lastErrorCheck
		prevIdleCheck := prevInst.lastIdleCheck
		prevKnownAct := prevInst.lastKnownActivity
		prevInst.mu.RUnlock()

		nextInst.mu.Lock()
		if (prevStatus == StatusError || prevStatus == StatusStopped) &&
			nextInst.Status == prevStatus &&
			!prevErrCheck.IsZero() && nextInst.lastErrorCheck.IsZero() {
			nextInst.lastErrorCheck = prevErrCheck
		}
		if prevStatus == StatusIdle && nextInst.Status == StatusIdle &&
			!prevIdleCheck.IsZero() && nextInst.lastIdleCheck.IsZero() {
			nextInst.lastIdleCheck = prevIdleCheck
			nextInst.lastKnownActivity = prevKnownAct
		}
		nextInst.mu.Unlock()
	}
}

// reloadCarryPair is one rebuilt tmux session and the one the same Instance
// ID had before the reload (nil when the ID is new).
type reloadCarryPair struct {
	prev, next *tmux.Session
}

// reloadCarryPairs matches each incoming session with its outgoing
// predecessor by Instance ID. Instances without a tmux session are skipped.
func reloadCarryPairs(prev, next []*Instance) []reloadCarryPair {
	old := make(map[string]*tmux.Session, len(prev))
	for _, inst := range prev {
		if ts := inst.GetTmuxSession(); ts != nil {
			old[inst.ID] = ts
		}
	}
	pairs := make([]reloadCarryPair, 0, len(next))
	for _, inst := range next {
		if ts := inst.GetTmuxSession(); ts != nil {
			pairs = append(pairs, reloadCarryPair{prev: old[inst.ID], next: ts})
		}
	}
	return pairs
}

// SetAcknowledgedFromShared applies an acknowledgment from another TUI instance
// (read from SQLite). This transitions a YELLOW (waiting) session to GRAY (idle)
// without requiring the user to interact with this specific TUI instance.
func (i *Instance) SetAcknowledgedFromShared(ack bool) {
	if !ack {
		return
	}
	i.SetAcknowledgedFromSharedAt(time.Time{})
}

// SetAcknowledgedFromSharedAt applies a shared acknowledgment together with
// the visit time the other TUI stored for it (zero when unknown), so a later
// cold hook read here orders the Stop against that visit, not the one loaded
// at startup.
func (i *Instance) SetAcknowledgedFromSharedAt(at time.Time) {
	// No retry: an input that lands before the mark is written (a busy
	// sample, say, whose running status this instance has not committed
	// yet) drops it. The next sweep decides again once that input is
	// committed.
	i.markSeen(at, false, 0, func(bool) bool {
		// Running/starting is authoritative: don't let stale shared ack
		// force an active session back to idle.
		if i.tmuxSession == nil || i.Status == StatusRunning || i.Status == StatusStarting {
			return false
		}
		// The shared mark covers only turns before its visit. A waiting
		// status write leaves it in storage, so a turn this instance holds
		// as unseen (the first-hook rule cleared the mark for it) must not
		// be hidden by an older visit; a later one still clears it.
		return !i.visitMissesTurnLocked(at, false)
	})
}

// AcknowledgeVisit marks the session seen because the user just looked at it
// (attach, embedded focus, notification switch) and records the visit time in
// memory, matching the time SetAcknowledged stores in SQLite. It reports
// whether the visit was accepted (AcknowledgeVisitAt).
func (i *Instance) AcknowledgeVisit() bool {
	return i.AcknowledgeVisitAt(time.Now())
}

// AcknowledgeVisitAt is AcknowledgeVisit for a visit observed at at, a
// little before this call (a web visit, #3472): a Stop received after at
// stays unseen (hookPredatesVisitAt, compared exactly: the time is this
// process's own). The visit marks seen what this instance shows when it is
// made. If only a hook lands before the mark is written, the mark is
// written if that hook shows no turn newer than the visit, at most
// localVisitRetries more times; any other input (a busy sample, a new pane,
// another mark write, a confirmed stop, a new tmux session object) drops the
// visit. It reports whether the visit was accepted: the caller persists the
// visit (state.db) and reports it acknowledged only then, so a dropped visit
// cannot come back through the shared-ack sweep.
func (i *Instance) AcknowledgeVisitAt(at time.Time) bool {
	return i.markSeen(at, true, localVisitRetries, func(retry bool) bool {
		return !retry || !i.visitMissesTurnLocked(at, true)
	})
}

// localVisitRetries bounds a local visit's retries on hook records that land
// before its mark is written: the TUI makes the visit synchronously.
const localVisitRetries = 3

// testHookMarkSeenUnlocked, when set by a test, runs in markSeen between
// the decision under i.mu and the mark write.
var testHookMarkSeenUnlocked func()

// markSeen sets the seen mark for a visit at at outside i.mu: a pane respawn
// can hold the tmux session's lock, and status readers must not wait behind
// it. allow runs under i.mu and decides whether the mark may be set; the
// revision (AckRevision) is read in the same section, and the mark is
// written only if no input landed since. When only hooks did, allow decides
// again (retry) against them, up to retries times; when a pane-side or
// lifecycle input did (a busy sample, a new pane, another mark write, a
// confirmed stop) or the tmux session object changed, the visit is dropped.
// A retry never waits on tmux I/O: it is dropped when Instance.mu is held
// (Kill runs its tmux command under it), the revision has already moved or
// the tmux session's lock is held (a pane respawn). The
// visit time is published only with an accepted mark, so a rejected one
// moves nothing a later comparison reads. Reports whether the mark was
// written.
func (i *Instance) markSeen(at time.Time, exact bool, retries int, allow func(retry bool) bool) bool {
	var ts0 *tmux.Session
	var pane0 uint64
	for n := 0; n <= retries; n++ {
		if n == 0 {
			i.mu.Lock()
		} else if !i.mu.TryLock() {
			// A retry never waits on Instance.mu either: Kill holds it
			// across its tmux command.
			sessionLog.Info("local_visit_retry_dropped",
				slog.String("instance_id", logging.SanitizeValue(i.ID)),
				slog.String("reason", "instance_lock_held"),
				slog.Int("attempt", n))
			return false
		}
		ts := i.tmuxSession
		if ts == nil || (n > 0 && ts != ts0) || !allow(n > 0) {
			i.mu.Unlock()
			return false
		}
		gen, pane := ts.AckRevision()
		i.mu.Unlock()
		if n == 0 {
			ts0, pane0 = ts, pane
		} else if pane != pane0 {
			return false
		}
		if testHookMarkSeenUnlocked != nil {
			testHookMarkSeenUnlocked()
		}
		// The visit time is published in the mark write's own step, so a
		// hook fed after it orders its turn against this visit. Only the
		// first attempt may wait for the tmux lock, as before retries
		// existed; a retry that would wait is dropped instead.
		reconcile := ts.ReconcileAcknowledgedRevThen
		if n > 0 {
			reconcile = ts.TryReconcileAcknowledgedRevThen
		}
		if _, ok, _ := reconcile(gen, true, true, func() { i.noteVisit(at, exact) }); ok {
			return true
		}
	}
	return false
}

// noteVisit moves the in-memory visit time forward to at. It never moves it
// back, so an older shared row cannot undo a newer local visit.
func (i *Instance) noteVisit(at time.Time, exact bool) {
	i.visitMu.Lock()
	defer i.visitMu.Unlock()
	if at.After(i.acknowledgedAt) {
		i.acknowledgedAt, i.acknowledgedAtExact = at, exact
	}
}
