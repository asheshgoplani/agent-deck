package session

import (
	"log/slog"
	"strings"
	"sync"
	"time"

	"al.essio.dev/pkg/shellescape"
)

// Devin CLI adapter.
//
// Devin is Cognition's interactive terminal agent (the `devin` binary):
//
//	devin                          # interactive TUI
//	devin -c | --continue          # continue the most recent conversation
//	devin -r | --resume [<id>]     # resume a conversation (id optional)
//	devin list                     # list sessions in the current directory
//
// agent-deck integrates devin at the same level as muse: launch the TUI in
// a tmux pane with env_file sourcing. Per-tool flags and config sections do
// not exist for devin; the launch is the bare binary.
//
// Status detection: content patterns in internal/tmux/patterns.go, anchored
// on the live status line captured from a running pane — busy
// "… (esc twice to interrupt)", idle composer hints ("Type @ to mention
// files" …). Session discovery lives in devin_discovery.go: Devin records
// every local session in ~/.local/share/devin/cli/sessions.db, read
// read-only. The id this instance's run created is captured asynchronously
// after spawn (startDevinDetection) and persisted as devin_session_id; a
// restart resumes it with `devin --resume <id>`, re-discovering the newest
// matching session first when no id is recorded yet.

// defaultDevinCommand is the default invocation for Devin sessions. Bare
// `devin` may block on a workspace-trust prompt in a fresh directory
// (`devin doctor`/`--respect-workspace-trust false` is the escape hatch);
// the default stays flag-free so the operator can answer it in the pane.
const defaultDevinCommand = "devin"

// GetDevinCommand returns the devin command to launch. There is no [devin]
// config section; the default is the bare binary.
func GetDevinCommand() string {
	return defaultDevinCommand
}

// buildDevinCommand builds the launch command for a Devin session.
// Applies env sourcing. If baseCommand differs from the bare tool name
// "devin", it is treated as a user-supplied passthrough command and returned
// without flag injection — matching the buildMuseCommand pattern.
func (i *Instance) buildDevinCommand(baseCommand string) string {
	if i.Tool != "devin" {
		return baseCommand
	}

	envPrefix := i.buildEnvSourceCommand()

	// Passthrough: custom command from CLI (not the bare name)
	trimmed := strings.TrimSpace(baseCommand)
	if trimmed != "" && trimmed != "devin" {
		return envPrefix + trimmed
	}

	return envPrefix + GetDevinCommand()
}

// buildDevinResumeCommand builds the launch command that resumes a known
// devin session: the base command plus `--resume <id>` (devin's resume flag
// accepts an optional session id). An empty session ID falls back to a fresh
// launch rather than emitting a bare `--resume`, which would open devin's
// interactive session picker and wedge the pane.
//
// The base mirrors buildDevinCommand exactly: the instance's persisted
// command when it is a non-bare custom invocation, otherwise the default.
func (i *Instance) buildDevinResumeCommand(sessionID string) string {
	if i.Tool != "devin" {
		return ""
	}
	if strings.TrimSpace(sessionID) == "" {
		return i.buildDevinCommand(i.Command)
	}
	envPrefix := i.buildEnvSourceCommand()
	base := GetDevinCommand()
	if trimmed := strings.TrimSpace(i.Command); trimmed != "" && trimmed != "devin" {
		base = trimmed
	}
	return envPrefix + base + " --resume " + shellescape.Quote(strings.TrimSpace(sessionID))
}

// devinResumeTarget returns the devin session id a restart should resume:
// the recorded binding first, else the newest devin session bound to the
// instance's working directory (bounded by the instance's last start, so a
// restart cannot rebind to an older unrelated conversation). A discovery hit
// is recorded so the next restart does not have to scan again.
func (i *Instance) devinResumeTarget() string {
	if sid := strings.TrimSpace(i.DevinSessionID); sid != "" {
		return sid
	}
	bound := i.LastStartedAt
	if i.DevinStartedAt > 0 {
		if t := time.UnixMilli(i.DevinStartedAt); t.After(bound) {
			bound = t
		}
	}
	sid := FindLatestDevinSession(i.EffectiveWorkingDir(), bound)
	if sid == "" {
		return ""
	}
	i.DevinSessionID = sid
	i.DevinDetectedAt = time.Now()
	i.persistDevinSessionBinding(sid)
	if i.tmuxSession != nil {
		_ = i.tmuxSession.SetEnvironment("DEVIN_SESSION_ID", sid)
	}
	return sid
}

// devinDetections tracks the detectDevinSessionAsync goroutines a Start or
// Restart launches. Nothing in the product waits on them (each ends on its
// own a few seconds after the spawn); tests that spawn devin wait on it so
// no detection outlives them — mirrors codexDetections.
var devinDetections sync.WaitGroup

// startDevinDetection runs detectDevinSessionAsync in the background,
// tracked by devinDetections.
func (i *Instance) startDevinDetection() {
	devinDetections.Add(1)
	go func() {
		defer devinDetections.Done()
		i.detectDevinSessionAsync()
	}()
}

// detectDevinSessionAsync captures the devin session id after startup.
// Devin writes its session row into sessions.db at launch; the row may land
// a moment after the spawn, so this polls briefly, bounded by the recorded
// start time (DevinStartedAt) so it can only ever bind the session this run
// created, never an older same-directory conversation.
func (i *Instance) detectDevinSessionAsync() {
	// Brief wait for devin to initialize
	time.Sleep(1 * time.Second)

	delays := []time.Duration{0, 1 * time.Second, 2 * time.Second, 3 * time.Second}

	var bound time.Time
	if i.DevinStartedAt > 0 {
		bound = time.UnixMilli(i.DevinStartedAt)
	}
	dir := i.EffectiveWorkingDir()

	for attempt, delay := range delays {
		if delay > 0 {
			time.Sleep(delay)
		}
		if strings.TrimSpace(i.DevinSessionID) != "" {
			return // bound already (restart discovery or an earlier attempt)
		}
		if sessionID := FindLatestDevinSession(dir, bound); sessionID != "" {
			i.DevinSessionID = sessionID
			i.DevinDetectedAt = time.Now()
			i.persistDevinSessionBinding(sessionID)

			// Store in tmux environment for restart, same as the codex arm.
			if i.tmuxSession != nil {
				if err := i.tmuxSession.SetEnvironment("DEVIN_SESSION_ID", sessionID); err != nil {
					sessionLog.Warn("devin_set_env_failed", slog.String("error", err.Error()))
				}
			}

			sessionLog.Debug(
				"devin_session_detected",
				slog.String("session_id", sessionID),
				slog.Int("attempt", attempt+1),
			)
			return
		}
		sessionLog.Debug("devin_session_not_found", slog.Int("attempt", attempt+1), slog.Int("total", len(delays)))
	}

	sessionLog.Debug("devin_detection_no_session", slog.Int("attempts", len(delays)))
}
