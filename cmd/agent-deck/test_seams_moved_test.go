package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/update"
	"github.com/asheshgoplani/agent-deck/internal/voicedesk"
	"github.com/asheshgoplani/agent-deck/internal/web"
)

// Moved from cmd/agent-deck/accounts_cmd.go.
func configuredAccountSlots(config *session.UserConfig) []accountListEntry {
	return configuredAccountSlotsForHarness(config, "claude")
}

// Moved from cmd/agent-deck/codex_hooks_cmd.go.
//
// writeCodexHookStatus retains both edges of the current turn under a file
// lock. Notify invocations are separate processes and can overlap; serializing
// the read/modify/write makes the generation proof deterministic.
func writeCodexHookStatus(instanceID, status, sessionID, event string, turnIDs ...string) {
	turnID := ""
	if len(turnIDs) > 0 {
		turnID = turnIDs[0]
	}
	writeCodexHookStatusDone(instanceID, status, sessionID, event, turnID, nil)
}

// Moved from cmd/agent-deck/cursor_hooks_cmd.go.
func handleCursorHooksStatus() { runCursorHooksStatus(false) }

// Moved from cmd/agent-deck/hook_handler.go.
func handleHooksStatus() { runHooksStatus(false) }

// Moved from cmd/agent-deck/hook_handler.go.
//
// writeHookStatus writes a hook status file atomically for one instance.
// The optional done argument carries a completion sentinel (issue #1186);
// when supplied its status/summary are persisted alongside the hook status.
func writeHookStatus(instanceID, status, sessionID, event, cwd string, done ...session.DoneSignal) {
	scan := doneScanResult{}
	if len(done) > 0 {
		scan.signal = &done[0]
	}
	writeHookStatusWithScan(instanceID, status, sessionID, event, cwd, scan)
}

// Moved from cmd/agent-deck/hook_handler.go.
//
// writeHookStatusWithScan is writeHookStatus plus the full Stop-edge scan
// outcome: a parsed sentinel persists as done_status/done_summary; an
// unflushed tail persists as transcript_path so the daemon can finish the
// scan (issue #1186 flush race).
func writeHookStatusWithScan(instanceID, status, sessionID, event, cwd string, scan doneScanResult) {
	writeHookStatusReceivedAt(instanceID, status, sessionID, event, cwd, scan, time.Time{})
}

// Moved from cmd/agent-deck/hook_handler.go.
func writeHookStatusReceivedAt(instanceID, status, sessionID, event, cwd string, scan doneScanResult, receivedAt time.Time) {
	writeHookStatusReceivedAtPlatform(instanceID, status, sessionID, event, cwd, "", scan, receivedAt)
}

// Moved from cmd/agent-deck/hook_handler.go.
//
// writeHookStatusReceivedAtPlatform also records the payload's platform
// (Hermes extra.platform), used to keep delegate events from binding.
func writeHookStatusReceivedAtPlatform(instanceID, status, sessionID, event, cwd, platform string, scan doneScanResult, receivedAt time.Time) {
	writeHookStatusFull(instanceID, status, sessionID, event, cwd, platform, "", scan, receivedAt, piRunInfo{}, "")
}

// Moved from cmd/agent-deck/inbox_cmd.go.
//
// runInbox is the testable seam — handleInbox wires it to os.Stdout/Stderr;
// tests pass a buffer.
//
// Forms:
//
//	agent-deck inbox <session-id>          legacy raw drain (read + truncate)
//	agent-deck inbox drain [--json] <id>   issue #1225 consumer drain — collapses
//	                                       preserves distinct turns and dedups retries
//	                                       re-delivery via turn_fingerprint. This
//	                                       is the conductor's heartbeat step.
func runInbox(stdout io.Writer, args []string) error {
	return runInboxWithProfile(stdout, args, "")
}

// Moved from cmd/agent-deck/launch_verify_prompt.go.
//
// verifyPromptConsumedAfterLaunch observes whether claude actually consumed
// the -m prompt after `agent-deck launch -m "..." --no-wait`.
//
// Bug (v1.7.64): the initial tmux send-keys + Enter occasionally races
// claude's welcome-screen Enter handler, leaving the prompt typed in the
// composer but never submitted. Session then sits in "waiting" forever. The
// pre-existing launch path only granted 1.2s of verification (8×150ms),
// which is far too short to observe and recover from that race on cold
// starts with MCPs.
//
// Semantics:
//  1. Poll the pane for up to maxWait. "Consumed" = composer rendered AND
//     the message text is no longer visible in the input line.
//  2. If still unconsumed, retry send-keys exactly once.
//  3. Poll again for up to maxWait.
//  4. If still unconsumed, emit a warning to `warn` and return.
//
// Never returns an error — this is best-effort verification layered on top
// of the existing --no-wait contract.
func verifyPromptConsumedAfterLaunch(
	target sendRetryTarget,
	message string,
	maxWait, pollInterval time.Duration,
	warn io.Writer,
) {
	verifyPromptConsumedAfterLaunchAttributed(target, "claude", message, false, maxWait, pollInterval, warn)
}

// Moved from cmd/agent-deck/main.go.
//
// buildListJSON is the body of `list --json`: every session with its status
// refreshed, as the indented array the CLI prints, trailing newline included.
// handleList prints it and the remote agent's change probe (#2177) pushes it,
// so a listing that arrives by push is byte-identical to one that was
// fetched. Callers warm the status caches first
// (session.RefreshInstancesForCLIStatus); an empty profile yields "[]".
func buildListJSON(profileName string, instances []*session.Instance, cachedStatus ...map[*session.Instance]bool) ([]byte, error) {
	var cached map[*session.Instance]bool
	if len(cachedStatus) != 0 {
		cached = cachedStatus[0]
	}
	return buildListJSONRows(profileName, instances, instances, cached, nil)
}

// Moved from cmd/agent-deck/remote_exec.go.
func preflightRemoteCreation(ctx context.Context, runner remoteCreationCatalogRunner, args []string) error {
	_, err := preflightRemoteCreationMode(ctx, runner, args)
	return err
}

// Moved from cmd/agent-deck/session_focus_cmd.go.
//
// resolveAndWriteFocus validates id against the loaded instances and, on a
// match, writes the focus_request row. Retained as the switcher-less path
// (select-only / no live switch); delegates to routeFocus.
func resolveAndWriteFocus(db *statedb.StateDB, instances []*session.Instance, id string, nowNano int64, attach bool) error {
	return routeFocus(db, instances, id, nowNano, attach, nil, nil)
}

// Moved from cmd/agent-deck/session_location.go.
//
// generateUniqueTitle is the local-session form of generateUniqueTitleAt.
func generateUniqueTitle(instances []*session.Instance, baseTitle, path string) string {
	return generateUniqueTitleAt(instances, baseTitle, localLocation(path))
}

// Moved from cmd/agent-deck/session_location.go.
//
// titleConflictAt returns the OTHER session holding newTitle at inst's location,
// or nil when the rename is free. It is the guard `session set <id> title` was
// missing (#1853): `add` and `launch` both refuse that state, so without it the
// state `add` will not let you create was reachable in one command — and two
// sessions sharing a title at one location are then both unaddressable by title,
// because ResolveSession reports them as ErrCodeAmbiguous.
//
// The predicate lives in internal/session (session.TitleConflictAt) so the TUI
// dialogs and the web PATCH refuse the same renames the CLI does.
func titleConflictAt(instances []*session.Instance, inst *session.Instance, newTitle string) *session.Instance {
	return session.TitleConflictAt(instances, inst, newTitle)
}

// Moved from cmd/agent-deck/session_location.go.
//
// isDuplicateSession is the local-session form of isDuplicateSessionAt, kept for
// the callers that can only ever register on this machine. Note that a local
// path no longer matches a remote session's placeholder.
func isDuplicateSession(instances []*session.Instance, title, path string) (bool, *session.Instance) {
	return isDuplicateSessionAt(instances, title, localLocation(path))
}

// Moved from cmd/agent-deck/session_send_queue_cmd.go.
//
// deliverQueued drives one record to landed, failed (only when nothing was
// typed), or settled typed/submitted.
func deliverQueued(profile, dir string, rec *sendqueue.Record) {
	deliverQueuedMode(profile, dir, rec, true)
}

// Moved from cmd/agent-deck/session_show_set_cmd.go.
//
// isValidSessionColor is a thin delegator to session.IsValidSessionColor
// (issue #391). The validator now lives in the session package so the TUI
// EditSessionDialog and CLI session_set share one source of truth; this
// wrapper stays so cmd-package callers and the existing
// TestIsValidSessionColor table in session_color_test.go keep working.
func isValidSessionColor(v string) bool {
	return session.IsValidSessionColor(v)
}

// Moved from cmd/agent-deck/update_cli.go.
func runTimerCommandWith(cfg update.TimerConfig, r update.Runner, action string, dryRun bool, out io.Writer) int {
	return runTimerCommandOpts(cfg, r, action, timerCommandOptions{DryRun: dryRun, ManageTimer: true}, out)
}

// Moved from cmd/agent-deck/voice_home_cmd.go.
//
// resolveVoiceHome is resolveVoiceHomeFor with no owner rules (a
// one-person install: every session is his).
func resolveVoiceHome(configured, profile string, rows []voiceHomeRow) VoiceHome {
	return resolveVoiceHomeFor(voicedesk.Config{}, configured, profile, rows)
}

// Moved from cmd/agent-deck/web_cmd.go.
//
// buildWebServer parses web-specific flags and returns a ready-to-start server.
// The caller is responsible for calling server.Start() and server.Shutdown().
//
// mutator is wired via Server.SetMutator. Pass nil only in tests that don't
// exercise mutation handlers — production callers MUST pass a real mutator
// or every POST/PATCH/DELETE will 503 with NOT_IMPLEMENTED. See
// TestBuildWebServer_WiresMutator for the regression guard on this contract.
func buildWebServer(profile string, args []string, menuData web.MenuDataLoader, mutator web.SessionMutator) (*web.Server, error) {
	options, err := parseWebCommandOptions(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			exitCLI(0)
		}
		return nil, err
	}
	server, _, err := buildWebServerFromOptions(profile, options, menuData, mutator)
	return server, err
}

// Moved from cmd/agent-deck/update_cli.go.
//
// Moved from cmd/agent-deck/update_cli.go.
//
// appendInstallLogLine appends one line per install attempt, e.g.
// "2026-10-19T00:27:35+02:00 install 1.16.29 -> 1.16.30 ok source=web pid=1 ppid=2".
// Best effort: a log that cannot be written never fails the install.
func appendInstallLogLine(now time.Time, from, to, source string, installErr error) {
	appendInstallLogLineWithPath(now, from, to, source, "", installErr)
}

// Moved from cmd/agent-deck/stats_fleet.go.
//
// Moved from cmd/agent-deck/stats_fleet.go.
//
// scanLiveSessionLinks scans the live sessions among instances. The
// supported sessions with a transcript are picked first, and trace.db is
// opened (and so created) only when there is at least one.
func scanLiveSessionLinks(ctx context.Context, instances []*session.Instance, profileDir string) (int, int, error) {
	return scanLinkTargets(ctx, liveLinkTargets(instances), profileDir)
}
