package session

// Helpers and thin wrappers that only tests call. They lived in non-test
// files; production never reached them (see the dead-code sweeps of
// 2026-12-01 and 2026-12-08), so they are kept here for the tests that use them.

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sandboxguard"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Moved from background_work.go: reachable only from tests.

// awaitingAgent returns the newest pending agent that is waiting on
// background work of its own.
func (sc transcriptBackgroundScan) awaitingAgent() (transcriptBackgroundTask, bool) {
	for idx := len(sc.Pending) - 1; idx >= 0; idx-- {
		if task := sc.Pending[idx]; task.Kind == tmux.BackgroundKindAgent && task.Awaiting {
			return task, true
		}
	}
	return transcriptBackgroundTask{}, false
}

// Moved from claude.go: reachable only from tests.

// IsClaudeConfigDirExplicit returns true when any priority level (env,
// profile, global) sets the dir.
func IsClaudeConfigDirExplicit() bool {
	_, source := resolveClaudeConfigDir(resolveOpts{})
	return source != "default"
}

// IsClaudeConfigDirExplicitForGroup returns true when any priority level sets the dir.
func IsClaudeConfigDirExplicitForGroup(groupPath string) bool {
	_, source := resolveClaudeConfigDir(resolveOpts{groupPath: groupPath})
	return source != "default"
}

// discoverLatestClaudeJSONL resolves the newest UUID-named JSONL transcript
// (by mtime) under Claude Code's canonical projects directory for the given
// projectPath. Returns (uuid, true) on a hit — where uuid is the JSONL
// basename stripped of the ".jsonl" suffix — and ("", false) when the
// project dir is absent, empty, or contains zero UUID-named JSONLs.
//
// This helper is PURE: no side effects, no Instance mutation, no logging.
// Phase 5 (REQ-7 / PERSIST-11..13) call site in Instance.Start() /
// Instance.StartWithMessage() is responsible for write-through persistence
// of the discovered UUID into i.ClaudeSessionID BEFORE spawn, and for
// emitting the D-07 `resume: id=<uuid> reason=jsonl_discovery` log line.
//
// Semantic differences vs findActiveSessionID (claude.go:332):
//   - NO 5-minute recency cap. findActiveSessionID detects a CURRENTLY
//     running session for session-id reconciliation at instance.go:2602-2660;
//     the cap is intentional there. Phase 5 picks a resume target at
//     cold-boot/start time, where any JSONL however old is a legitimate
//     candidate — a cap would silently break every cold resume.
//   - No exclude-ID plumbing. Discovery at start time has no notion of
//     "another agent-deck instance's session id to avoid".
//
// Path encoding mirrors sessionHasConversationData at instance.go:4845-4926
// and findActiveSessionID at claude.go:340-344: EvalSymlinks on projectPath
// first (resolves macOS /tmp → /private/tmp), then ConvertToClaudeDirName,
// then join under GetClaudeConfigDir() + "/projects/" (falling back to
// $HOME/.claude when GetClaudeConfigDir returns "").
//
// Errors are swallowed (returns "", false) — PERSIST-13 guarantees that an
// absent / unreadable / empty project dir is NOT an error; the caller falls
// through to the existing fresh-session branch.
func discoverLatestClaudeJSONL(projectPath string) (string, bool) {
	return discoverLatestClaudeJSONLIn("", projectPath)
}

// Moved from claude_hooks.go: reachable only from tests.

// hookHandlerCommand returns the command a fresh install writes: the stable
// executable path plus the hook-handler subcommand, or the legacy bare form
// when the executable is unpinnable (so a hook is always installed).
func hookHandlerCommand() string {
	return hookHandlerCommandFor("")
}

// Moved from claude_title_reconcile.go: reachable only from tests.

// ClaudeSessionName resolves the user's ~/.claude and returns the Claude
// session name for sessionID. Empty string on any error or no match.
func ClaudeSessionName(sessionID string) string {
	dir, err := sandboxguard.HomeJoin("Claude config dir (~/.claude)", ".claude")
	if err != nil {
		return ""
	}
	return ClaudeSessionNameIn(dir, sessionID)
}

// ClaudeSessionRecordIn scans claudeDir/sessions/*.json and returns the
// freshest record whose sessionId matches sessionID. ok is false when
// there's no match or the sessions dir is unreadable — the selector, not
// this reader, decides what to do about a record with an empty
// MessagingSocketPath or a PeerProtocol below the minimum.
func ClaudeSessionRecordIn(claudeDir, sessionID string) (ClaudeSessionRecord, bool) {
	meta, ok := freshestClaudeSessionMetaIn(claudeDir, sessionID)
	if !ok {
		return ClaudeSessionRecord{}, false
	}
	return ClaudeSessionRecord{
		Pid:                 meta.Pid,
		SessionID:           meta.SessionID,
		ProcStart:           meta.ProcStart,
		ProcStartFt:         meta.ProcStartFt,
		PeerProtocol:        meta.PeerProtocol,
		MessagingSocketPath: meta.MessagingSocketPath,
	}, true
}

// ClaudeSessionRecordFor resolves the user's ~/.claude and returns the
// Claude session record for sessionID. Mirrors ClaudeSessionName.
func ClaudeSessionRecordFor(sessionID string) (ClaudeSessionRecord, bool) {
	dir, err := sandboxguard.HomeJoin("Claude config dir (~/.claude)", ".claude")
	if err != nil {
		return ClaudeSessionRecord{}, false
	}
	return ClaudeSessionRecordIn(dir, sessionID)
}

// Moved from conductor.go: reachable only from tests.

// SetupConductor creates a Claude conductor for backward compatibility.
// New callers should prefer SetupConductorWithAgent.
func SetupConductor(name, profile string, heartbeatEnabled bool, clearOnCompact bool, description string, customClaudeMD string, customPolicyMD string, customHeartbeatRulesMD string, env map[string]string, envFile string) error {
	return SetupConductorWithAgent(name, profile, ConductorAgentClaude, heartbeatEnabled, clearOnCompact, description, customClaudeMD, customPolicyMD, customHeartbeatRulesMD, env, envFile)
}

// InstallSharedClaudeMD writes the shared CLAUDE.md to the conductor base directory.
// Deprecated: use InstallSharedConductorInstructions with the Claude agent.
func InstallSharedClaudeMD(customPath string) error {
	return InstallSharedConductorInstructions(ConductorAgentClaude, customPath)
}

// Moved from conductor_claude_settings.go: reachable only from tests.

// WriteConductorClaudeSettings writes (or merges into) the conductor's
// .claude/settings.json with the auto-allow/ask/deny permission policy from
// #1358, honoring [conductor] permission_ask. Claude-only; other agents don't
// use this file.
//
// Existing unmanaged keys in settings.json are preserved. Managed permission
// entries are merged in idempotently: re-running setup keeps the policy current
// without duplicating entries or discarding user-added permissions.
func WriteConductorClaudeSettings(name string) error {
	dir, err := ConductorNameDir(name)
	if err != nil {
		return fmt.Errorf("failed to get conductor dir: %w", err)
	}
	return writeConductorClaudeSettingsAt(dir, conductorPermissionAskEnabled())
}

// Moved from config_file_lock.go: reachable only from tests.

// ConfigLockAcquisitionsForTest reports the acquisition count. Test-only.
func ConfigLockAcquisitionsForTest() int64 { return configLockAcquisitions.Load() }

// Moved from context_export.go: reachable only from tests.

// ExportContext dispatches to an exact-ID, read-only adapter. It never scans
// for the newest file: an absent or colliding ID is an error.
func ExportContext(inst *Instance, opts ContextExportOptions) (*ContextExport, error) {
	return exportContext(inst, opts, false)
}

// ExportPiContext exports the persisted exact Pi document, or one uniquely
// validated document in inst.ID's private directory, and requires its header
// ID to equal sessionID. Pi's branch-aware JSONL format is retained as source
// bytes; the adapter does not select a newest file or infer identity from mtime.
func ExportPiContext(inst *Instance, sessionID string, maxBytes int) (*ContextExport, error) {
	return exportPiContext(inst, sessionID, maxBytes, false, "", false)
}

// canonicalClaudeExactTranscriptPath returns the one account-bound location
// which may prove a Claude session's source bytes. In particular, an exact
// native ID is not globally unique across accounts: a prior migration can
// legitimately leave the same ID in both homes. Looking in every configured
// home would therefore make retries ambiguous, or worse, let a missing source
// account borrow another account's transcript.
//
// Claude keys its project directory from the actual launch cwd. For multi-repo
// sessions that is EffectiveWorkingDir, not the display ProjectPath. Do not
// fall back to ProjectPath when they differ: that would turn a neighbouring
// project's exact-ID artifact into source evidence. All existing path
// components are also required to be real directories/files; a symlinked
// account/project/artifact path is refused rather than followed.
func canonicalClaudeExactTranscriptPath(inst *Instance) (string, error) {
	if inst == nil {
		return "", fmt.Errorf("Claude source instance is nil")
	}
	if err := validateExactSessionID(inst.ClaudeSessionID); err != nil {
		return "", fmt.Errorf("invalid Claude source identity: %w", err)
	}
	dir, err := switchSourceClaudeDir(nil, inst)
	if err != nil {
		return "", err
	}
	workingDir := strings.TrimSpace(inst.EffectiveWorkingDir())
	if workingDir == "" {
		return "", fmt.Errorf("source Claude effective working directory is empty")
	}
	encoded := ConvertToClaudeDirName(workingDir)
	if encoded == "" {
		encoded = "-"
	}
	path := filepath.Join(dir, "projects", encoded, inst.ClaudeSessionID+".jsonl")
	if err := ensureNoSymlinkPath(path); err != nil {
		return "", fmt.Errorf("unsafe exact Claude source path: %w", err)
	}
	return path, nil
}

// Moved from discovery.go: reachable only from tests.

// matchesLocalQuery compares a normalized query with any substring of text.
// A zero-cost start at each text position preserves substring search while
// allowing up to two insertions, deletions, or substitutions for longer queries.
// Short queries use a smaller tolerance to avoid matching nearly every session.
// Work on runes so non-ASCII characters count as single edits, not multiple
// UTF-8 bytes.
func matchesLocalQuery(text, query string) bool {
	_, ok := localQueryDistance(text, query)
	return ok
}

// Moved from focus.go: reachable only from tests.

// EncodeFocusRequest serializes a select-only focus request payload.
func EncodeFocusRequest(id string, nowNano int64) (string, error) {
	return EncodeFocusRequestAttach(id, nowNano, false)
}

// DecodeFocusRequest parses a stored payload. fresh is true only when the
// payload is well-formed, has a non-empty id, and ts is within ttl of nowNano.
// A stale-but-parseable payload returns its id with fresh=false so the caller
// can still log/clear it.
func DecodeFocusRequest(val string, nowNano int64, ttl time.Duration) (id string, fresh bool) {
	id, _, fresh = DecodeFocusRequestAttach(val, nowNano, ttl)
	return id, fresh
}

// ClearFocusRequest consumes the request (consume-once). statedb has no
// DeleteMeta, so an empty value is the documented "no request" sentinel.
func ClearFocusRequest(db *statedb.StateDB) error {
	return db.SetMeta(FocusRequestKey, "")
}

// Moved from gemini_mcp.go: reachable only from tests.

// contains checks if a slice contains a string
// Helper function for tests and internal use
func contains(slice []string, item string) bool {
	for _, s := range slice {
		if s == item {
			return true
		}
	}
	return false
}

// Moved from global_search.go: reachable only from tests.

// TierName returns a human-readable name for the tier
func TierName(tier SearchTier) string {
	switch tier {
	case TierInstant:
		return "instant"
	case TierBalanced:
		return "balanced"
	default:
		return "unknown"
	}
}

// GetTier returns the current search tier
func (idx *GlobalSearchIndex) GetTier() SearchTier {
	return idx.tier
}

// EntryCount returns the number of indexed entries
func (idx *GlobalSearchIndex) EntryCount() int {
	entries := idx.entries.Load()
	if entries == nil {
		return 0
	}
	return len(*entries)
}

// Moved from hermes.go: reachable only from tests.

func hermesHookArtifactPaths(instanceID string) []string {
	root := GetHooksDir()
	var out []string
	for _, dir := range []string{root, filepath.Join(root, "sandbox", instanceID)} {
		out = append(out, filepath.Join(dir, instanceID+".json"), filepath.Join(dir, instanceID+".generation.json"))
	}
	return out
}

// Moved from hermes_session_persist.go: reachable only from tests.

// hermesOwnedSessionID returns the recorded id, or "".
func (i *Instance) hermesOwnedSessionID() string {
	rec, _ := i.hermesOwnedSession()
	return rec.ID
}

// Moved from human_outbox.go: reachable only from tests.

// TierFilter applies the human tier rules to one conductor reply (a heartbeat
// or any other turn the bridge reads). Urgent lines are returned in sendNow,
// subject to the retire rule: forwarded on cycles 1..N-1, replaced once on
// cycle N ([conductor] need_retire_cycles, default 3) by "STILL BLOCKED (N
// cycles, no reply): <line>", then dropped; a line absent from a reply resets
// its count. Counts persist in <conductor>.need.json, so a bridge restart
// does not re-alert. Info lines are queued to the outbox (queued counts new
// records; a repeat within 24 h is deduplicated). A [STATUS]-only reply sends
// and queues nothing. An empty reply (the bridge asking only whether the
// digest is due) leaves the retire counts untouched.
func TierFilter(conductor, reply string, now time.Time) (sendNow []string, queued int, err error) {
	return TierFilterReply(conductor, "", reply, now)
}

// Moved from idle_timeout_persist.go: reachable only from tests.

// readFileOrEmpty returns file content; empty bytes + nil error when the file
// is missing. Used by tests to inspect the lifecycle log without flapping on
// the "no log written yet" path.
func readFileOrEmpty(path string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return data, nil
}

// Moved from inbox.go: reachable only from tests.

// SetFsyncHookForTest swaps the durable-write fsync seam and returns a restore
// func (defer it). The two perf gates added for the durable per-parent outbox
// use it: the Tier 2 test wraps it with a counter to assert N messages drain in
// a CONSTANT number of fsyncs, and the Tier 1 WARM walltime test no-ops it to
// isolate in-process Go cost from disk. Production never calls it. Package tests
// run serially (no t.Parallel on the perf tests), so the global swap is safe.
func SetFsyncHookForTest(fn func(*os.File) error) func() {
	prev := fsyncFile
	fsyncFile = fn
	return func() { fsyncFile = prev }
}

// SweepInboxByTuple drops every entry in the parent's inbox file whose
// (child_session_id, from_status, to_status) matches the given tuple.
// Returns the count of dropped entries.
//
// Issue #962 variant: when a transition for (child, from, to) is later
// delivered successfully, any earlier persisted entry for the same
// tuple represents an event the operator no longer needs to see — the
// state it described has already been signaled to the conductor by the
// live send. Without this sweep, the inbox JSONL grows by one entry
// every time the target is busy at first-attempt time.
//
// Idempotent and best-effort: missing files are not an error. The
// rewrite is atomic via temp file + rename, mirroring
// SweepInboxesForChildSession.
func SweepInboxByTuple(parentSessionID, childSessionID, fromStatus, toStatus string) (int, error) {
	if strings.TrimSpace(parentSessionID) == "" {
		return 0, errors.New("inbox tuple sweep: empty parent session id")
	}
	if strings.TrimSpace(childSessionID) == "" {
		return 0, errors.New("inbox tuple sweep: empty child session id")
	}

	path := InboxPathFor(parentSessionID)

	fileLock, err := acquireInboxLock(parentSessionID)
	if err != nil {
		return 0, err
	}
	defer fileLock.Release()
	inboxWriteMu.Lock()
	defer inboxWriteMu.Unlock()

	return rewriteInboxLocked(path, func(ev TransitionNotificationEvent) bool {
		return ev.ChildSessionID == childSessionID &&
			ev.FromStatus == fromStatus &&
			ev.ToStatus == toStatus
	})
}

// Moved from inbox_consumer.go: reachable only from tests.

// DrainStagePhaseForCrashTest runs ONLY phase 1 of the drain (stage + truncate)
// and returns the staged records, simulating a process that dies before the
// consumed ledger is finalized. Tests use it to prove the at-least-once
// re-delivery contract (audit B1). Production code never calls it.
func DrainStagePhaseForCrashTest(parentID string) ([]TransitionNotificationEvent, error) {
	fileLock, err := acquireInboxLock(parentID)
	if err != nil {
		return nil, err
	}
	defer fileLock.Release()
	return stageInboxDrainLocked(parentID)
}

// Moved from inbox_nudge_wiring.go: reachable only from tests.

// sendWakeNudgeNoWait shells out to `agent-deck [-p profile] session send <ref>
// <msg> --no-wait -q`. --no-wait keeps it fire-and-forget: it neither blocks for
// the agent's ready state nor waits for a reply, so it returns fast even if the
// pane is wedged. The context deadline is a belt-and-suspenders backstop for the
// case where even the subprocess itself hangs.
func sendWakeNudgeNoWait(profile, ref, message string) error {
	return sendWakeNudgeCmd(profile, ref, message, false)
}

// Moved from inbox_outbox.go: reachable only from tests.

// ReadDeadLetter returns the dead-lettered records for a child (empty if none).
//
// Audit B3: corrupt lines are SKIPPED (matching ReadAndTruncateInbox), not
// fatal. Dead-letter is the operator's last-resort forensic trail; one
// garbled/truncated line must not hide every valid record after it. The scanner
// uses the raised line cap so a fat (capped) summary still reads back.
func ReadDeadLetter(childSessionID string) ([]TransitionNotificationEvent, error) {
	f, err := os.Open(DeadLetterPathFor(childSessionID))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var out []TransitionNotificationEvent
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), maxInboxLineBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		ev, derr := decodeInboxLine([]byte(line))
		if derr != nil {
			continue // skip corrupt lines rather than blinding the operator to the rest
		}
		out = append(out, ev)
	}
	if err := scanner.Err(); err != nil {
		return out, err
	}
	return out, nil
}

// Moved from instance_codex_detect.go: reachable only from tests.

func extractCodexSessionIDFromLsofOutput(output []byte) string {
	scanner := bufio.NewScanner(bytes.NewReader(output))
	for scanner.Scan() {
		if sessionID := extractCodexSessionIDFromPath(scanner.Text()); sessionID != "" {
			return sessionID
		}
	}
	return ""
}

// Moved from instance_opencode.go: reachable only from tests.

// setOpenCodeSession sets the session ID and stores it in tmux environment.
func (i *Instance) setOpenCodeSession(sessionID string) {
	i.mu.Lock()
	i.setOpenCodeSessionLocked(sessionID)
	tmuxSession := i.tmuxSession
	i.mu.Unlock()
	i.syncOpenCodeSessionEnvironment(tmuxSession, sessionID)
}

// Moved from instance_spawn_guard.go: reachable only from tests.

// SpawnAttempt is a single-flight wrapper over the spawn lock and the
// sibling-spawn generation gate that Start() and Restart() inline. Tests use
// it to drive that gate; call Run().
//
// The storm-discriminator is *time*, not "is a session alive". A
// legitimate manual restart of a long-running session must proceed even
// though tmux holds a live AGENTDECK_INSTANCE_ID-matching session; only
// the *storm* shape — multiple spawns racing while one is in-flight —
// should be suppressed. Run() snapshots the per-instance spawn-stamp
// generation before acquiring the lock and re-reads it after acquisition.
// If a sibling completed during our wait (generation advanced past our
// snapshot), we skip; otherwise we run Spawn and stamp on success.
type SpawnAttempt struct {
	// InstanceID is the lock-key partition. Different instances do not
	// serialize against each other.
	InstanceID string

	// AlreadyAlive is an optional supplementary gate. When non-nil and
	// it returns true, Run() skips Spawn even if no stamp exists. Used
	// by callers that already know the spawn is unnecessary (e.g. CLI
	// `session start` pre-checks `Exists()`); leave nil to let the
	// stamp logic decide.
	AlreadyAlive func() bool

	// Spawn is the protected critical section. Run() invokes it exactly
	// once across concurrent callers in a storm window, and never if a
	// sibling already completed while we were waiting on the lock.
	Spawn func() error
}

// Run acquires the per-instance spawn lock, gates on a "spawned-while-
// we-waited" check, and invokes Spawn. Returns the first non-nil error
// from any step.
func (a SpawnAttempt) Run() error {
	if a.Spawn == nil {
		return fmt.Errorf("SpawnAttempt: nil Spawn func")
	}
	beforeLock := spawnGenerationSnapshot(a.InstanceID)
	release, err := acquireInstanceSpawnLock(a.InstanceID)
	if err != nil {
		return err
	}
	defer release()

	if a.AlreadyAlive != nil && a.AlreadyAlive() {
		return nil
	}
	if spawnedSince(a.InstanceID, beforeLock) {
		return nil
	}

	if err := a.Spawn(); err != nil {
		return err
	}
	recordInstanceSpawn(a.InstanceID)
	return nil
}

// Moved from instance_status.go: reachable only from tests.

// shouldDebounceTmuxFlipForTool is deliberately narrower than HookStatusTool:
// pi has hooks (#2222) but is excluded here on purpose, like shell.
// The call site in updateStatus explains why.
func shouldDebounceTmuxFlipForTool(tool string) bool {
	return shouldDebounceTmuxFlipForPass(nil, tool)
}

// terminatedPaneStatus classifies a session whose tmux pane/session has
// vanished (or gone dead under remain-on-exit) AFTER having been started.
//
// Exit code first: when tmux still holds the dead pane (remain-on-exit — set
// for sandbox sessions, and opt-in via [tmux] options for any session) the
// real process exit code is available. A one-shot worker that finishes and
// exits 0 is a clean shutdown (done, ■ StatusStopped), NOT a crash — reporting
// it as StatusError (✕) makes a successful completion indistinguishable from a
// real failure. A non-zero exit is a genuine crash → StatusError.
//
// No exit code available (pane torn down without remain-on-exit, so tmux
// discarded the exit status) falls back to a per-tool heuristic. For
// hook-emitting tools a vanished pane genuinely means a crash → StatusError.
// OpenCode emits no lifecycle hooks (issue #1617), so an in-session `/exit`
// closes its pane exactly like a crash would; a vanished OpenCode pane is
// overwhelmingly a user-initiated exit → StatusStopped. Error stays reserved
// for a LIVE pane that renders an actual error banner.
//
// NOTE: PaneDeadExitStatus shells out to tmux and can block up to its probe
// timeout. Callers on the UpdateStatus path (which run under i.mu) must NOT use
// this directly when a live tmux session may be queried — use
// applyTerminatedPaneStatus, which drops i.mu around the query. This method is
// safe to call under i.mu only when i.tmuxSession is nil (no subprocess runs).
func (i *Instance) terminatedPaneStatus() Status {
	return i.terminatedPaneStatusFor(nil)
}

// applyTerminatedPaneStatus writes the terminated-pane classification to
// i.Status without holding i.mu across the (potentially slow) tmux query.
//
// PaneDeadExitStatus can block for the full tmux probe timeout, and every
// UpdateStatus caller runs under i.mu — so querying tmux under the lock lets a
// wedged tmux server stall concurrent lifecycle operations. Instead: snapshot
// the tmux session and tool under the lock, release i.mu for the query, then
// reacquire and apply the result. The caller MUST hold i.mu on entry; i.mu is
// held again on return.
//
// Because the lock is dropped, i.Status may change under us (e.g. a concurrent
// Stop()), so the stopped-state guard is re-evaluated after reacquiring: a
// session the user stopped mid-query must not be clobbered with error/stopped.
func (i *Instance) applyTerminatedPaneStatus() {
	i.applyTerminatedPaneStatusOf(nil, i.tmuxSession)
}

// Moved from instance_transcript.go: reachable only from tests.

func latestCodexTurnIDFromRollout(path string) (string, error) {
	return latestCodexTurnIDFromRolloutWithin(path, codexTurnGenerationScanMaxBytes)
}

// codexTurnTookInputSinceFromRollout reports whether turnID is the newest turn
// in the rollout and took up user input recorded at or after since, beyond
// the input that opened it (issue #2836). Codex starts no turn for input sent
// while a turn runs; the running turn records it as one more user input. The
// earliest input of each encoding in the turn is its opening input. Only
// record types, turn ids and timestamps are read. A turn start beyond the
// scan window, or a newer turn, reports false.
func codexTurnTookInputSinceFromRollout(path, turnID string, since time.Time) (bool, error) {
	return codexTurnTookInputSinceFromRolloutWithin(path, turnID, since, codexTurnGenerationScanMaxBytes)
}

// Moved from migrate.go: reachable only from tests.

// MigrateConversation copies the session's Claude conversation file from its
// currently resolved config dir into targetConfigDir, so `claude --resume`
// finds the history after an account switch (#924 follow-up). Copy-only: the
// source is never modified or deleted. Returns the destination path, or ""
// when source and target resolve to the same directory (no-op).
//
// Validated against two real accounts (2026-06-10): `--resume <id>` is a pure
// file lookup under <config-dir>/projects/<encoded-path>/<id>.jsonl; the id is
// not bound to the logged-in account.
func MigrateConversation(inst *Instance, targetConfigDir string) (string, error) {
	if inst == nil {
		return "", fmt.Errorf("nil instance")
	}
	return MigrateConversationFrom(inst, GetClaudeConfigDirForInstance(inst), targetConfigDir)
}

// Moved from migrate_locate.go: reachable only from tests.

// VerifyConversationInDir confirms cfgDir holds the instance's conversation
// file (#1571 post-switch verification: never report a successful switch when
// the target dir cannot actually resume the conversation). wantSize > 0
// additionally requires the file size to be within 1% of wantSize, so a
// poisoned stub at the resume path fails loudly instead of masquerading as
// the migrated conversation.
func VerifyConversationInDir(inst *Instance, cfgDir string, wantSize int64) error {
	if inst == nil || inst.ClaudeSessionID == "" {
		return fmt.Errorf("no claude session id to verify")
	}
	dir := ExpandPath(strings.TrimSpace(cfgDir))
	if dir == "" {
		return fmt.Errorf("empty config dir")
	}
	path := resolveClaudeTranscriptPath(dir, inst.ProjectPath, inst.ClaudeSessionID, inst.EffectiveWorkingDir())
	if path == "" {
		return fmt.Errorf("conversation missing from target: %s", filepath.Join(dir, "projects", "*", inst.ClaudeSessionID+".jsonl"))
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("conversation missing from target: %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("conversation path is not a regular file: %s", path)
	}
	if wantSize > 0 {
		diff := info.Size() - wantSize
		if diff < 0 {
			diff = -diff
		}
		tolerance := wantSize / 100
		if diff > tolerance {
			return fmt.Errorf("conversation size mismatch in target: %s has %d bytes, expected ~%d", path, info.Size(), wantSize)
		}
	}
	return nil
}

// Moved from multi_repo_worktree.go: reachable only from tests.

func CreateMultiRepoWorktrees(allPaths []string, parentDir string, branch string, setupTimeout time.Duration) MultiRepoWorktreeResult {
	result, _ := createMultiRepoWorktrees(allPaths, parentDir, branch, setupTimeout, WorktreeSettings{}, false)
	return result
}

// Moved from ownership.go: reachable only from tests.

// IsOwnedProcessRecoveryRequired reports whether err is the fail-closed
// ownership refusal.
func IsOwnedProcessRecoveryRequired(err error) bool {
	var target *OwnedProcessRecoveryRequiredError
	return errors.As(err, &target)
}

// Moved from pi_hooks.go: reachable only from tests.

// piSocketEnvForLaunch is the launch-side caller of PiSocketPath: the
// AGENTDECK_PI_SOCKET assignment for the pi launch env, or "" when the socket
// is off, in which case it logs one warning with the version seen and why.
func piSocketEnvForLaunch(profile, instanceID string, env []string) (string, PiSocketInfo) {
	bin, found := lookPathIn("pi", pathOf(env))
	return piSocketLaunch(profile, instanceID, env, bin, found)
}

// Moved from reasoning_effort.go: reachable only from tests.

// ValidateLaunchReasoningEffort checks a user-supplied override without
// mutating a session. Empty is always valid and means tool default.
func ValidateLaunchReasoningEffort(tool, effort string) error {
	return ValidateLaunchReasoningEffortForModel(tool, "", effort)
}

// Moved from remote_channel.go: reachable only from tests.

// markDown closes the current transport and fails every request in flight
// (never written: errChannelDown, the caller execs; written: the caller
// gets errChannelInterrupted); the next ensureConnected redials.
func (c *RemoteChannel) markDown() {
	c.mu.Lock()
	gen := c.gen
	c.mu.Unlock()
	c.markDownGen(gen)
}

// Moved from remote_image_paste.go: reachable only from tests.

// typeablePath reports whether a host path can be typed into the remote
// program as it is: valid UTF-8 (a stray 0x9b is CSI to an 8-bit reader), no
// control character (an escape sequence, a bracketed-paste end or a newline
// would act there), no white space (it would end the @mention) and no
// invisible format character (a bidi override or zero-width character would
// show the owner a different path than the one typed).
func typeablePath(path string) bool { return untypeableReason(path) == "" }

// Moved from remote_scope.go: reachable only from tests.

// SplitRemoteScopedChildID reverses RemoteScopedChildID. ok is false for a
// plain local child id, whose owner is this machine.
func SplitRemoteScopedChildID(id string) (remote, child string, ok bool) {
	r, c, found := strings.Cut(strings.TrimSpace(id), remoteScopeSeparator)
	if !found || strings.TrimSpace(r) == "" || strings.TrimSpace(c) == "" {
		return "", strings.TrimSpace(id), false
	}
	return r, c, true
}

// Moved from remote_sync_client.go: reachable only from tests.

// resetRemoteSyncMemory forgets every in-memory state (tests: a second
// process starting from the saved files).
func resetRemoteSyncMemory() {
	remoteSyncSlots.Lock()
	remoteSyncSlots.m = map[string]*remoteSyncSlot{}
	remoteSyncSlots.Unlock()
}

// Moved from reviver.go: reachable only from tests.

// ReviveOne runs a single-instance revive cycle.
func (r *Reviver) ReviveOne(inst *Instance) ReviveOutcome {
	classes := []RevivalClass{r.Classify(inst)}
	r.confirmPipeDead([]*Instance{inst}, classes)
	first := true
	return r.reviveOneInternal(inst, classes[0], &first)
}

// Moved from reviver_breaker.go: reachable only from tests.

// openCircuits reports how many circuits are currently open. Test helper.
func (b *ReviveBreaker) openCircuits() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	open := 0
	for _, e := range b.entries {
		if e.circuitOpen {
			open++
		}
	}
	return open
}

// Moved from skills_catalog.go: reachable only from tests.

// GetProjectSkillsPath returns the runtime-specific project skills path.
func GetProjectSkillsPath(projectPath, tool string) string {
	dir, ok := GetProjectSkillsDir(tool)
	if !ok {
		return ""
	}
	return filepath.Join(projectPath, filepath.FromSlash(dir))
}

// SaveProjectSkillsManifest writes project attachment state atomically.
func SaveProjectSkillsManifest(projectPath string, manifest *ProjectSkillsManifest) error {
	p, err := openProjectRoot(projectPath)
	if err != nil {
		return err
	}
	defer p.Close()
	return p.saveManifest(manifest)
}

func copyFile(src, dst string) (err error) {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	info, err := srcFile.Stat()
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}

	dstFile, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
	if err != nil {
		return err
	}
	defer closeFile(dstFile, &err)

	if _, err := io.Copy(dstFile, srcFile); err != nil {
		return err
	}
	return nil
}

func copyDir(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}

	for _, entry := range entries {
		srcPath := filepath.Join(src, entry.Name())
		dstPath := filepath.Join(dst, entry.Name())

		info, err := os.Lstat(srcPath)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			realPath, err := filepath.EvalSymlinks(srcPath)
			if err != nil {
				return err
			}
			info, err = os.Stat(realPath)
			if err != nil {
				return err
			}
			srcPath = realPath
		}

		if info.IsDir() {
			if err := copyDir(srcPath, dstPath); err != nil {
				return err
			}
		} else {
			if err := copyFile(srcPath, dstPath); err != nil {
				return err
			}
		}
	}
	return nil
}

// materializeSkill / materializeSkillCopyOnly / safeRemoveManagedTarget are the
// path-based entry points kept for callers (and tests) that only have a project
// path. They open the project root once and delegate; nothing else in this file
// reopens a root per operation.
func materializeSkill(projectPath, sourcePath, targetRel string) (string, error) {
	p, err := openProjectRoot(projectPath)
	if err != nil {
		return "", err
	}
	defer p.Close()
	return p.materialize(sourcePath, targetRel, false)
}

func materializeSkillCopyOnly(projectPath, sourcePath, targetRel string) (string, error) {
	p, err := openProjectRoot(projectPath)
	if err != nil {
		return "", err
	}
	defer p.Close()
	return p.materialize(sourcePath, targetRel, true)
}

func safeRemoveManagedTarget(projectPath, targetRel string) error {
	p, err := openProjectRoot(projectPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer p.Close()
	return p.removeManagedTarget(targetRel)
}

// resolveContainedTargetPath is the read-only façade over
// projectRoot.validateManagedTarget for callers that only need to know whether
// a manifest- or candidate-derived target is acceptable. It returns the
// absolute path for comparison and messages ONLY — every mutation goes through
// the pinned descriptor via projectRoot, never through this path.
func resolveContainedTargetPath(projectPath, targetRel string) (string, error) {
	p, err := openProjectRoot(projectPath)
	if err != nil {
		return "", fmt.Errorf("refusing to use unresolvable project path %s: %w", projectPath, err)
	}
	defer p.Close()
	rel, err := p.validateManagedTarget(targetRel)
	if err != nil {
		return "", err
	}
	return p.abs(rel), nil
}

// Moved from ssh.go: reachable only from tests.

// buildAttachArgs builds the ssh argv for an interactive attach. It shares
// sshConnOpts() with every other path so the host-key/BatchMode stance is
// identical (#1206 regression: Attach() previously omitted BatchMode and
// ConnectTimeout, so an unknown host key could hang on a prompt instead of
// failing fast). "-tt" forces a remote PTY.
func (r *SSHRunner) buildAttachArgs(sessionID string) []string {
	return r.sshAttachArgs("session", "attach", sessionID)
}

// Moved from transition_daemon.go: reachable only from tests.

// ReplayUnackedCompletions re-delivers durable task-worker completion records
// (issue #1214) that have not yet been acknowledged — the wrapper wrote the
// record but no live parent was reachable to wake (conductor down/busy at exit).
// On a successful wake the record is acked so it never fires again. This is the
// restart-durability half of the kernel-exit mechanism: a completion that
// happened while the conductor was offline is delivered exactly once when it
// returns, with no double-wake.
func (d *TransitionDaemon) ReplayUnackedCompletions(profile string) {
	recs, err := LoadCompletionRecords(profile)
	if err != nil {
		return
	}
	d.replayUnackedCompletions(recs)
}

// waitDesktopNotifications blocks until every in-flight desktop notification
// has finished. Exists so tests can assert on delivery without racing the
// fire-and-forget dispatch; production never needs to wait.
func (d *TransitionDaemon) waitDesktopNotifications() {
	if d == nil {
		return
	}
	d.desktopWG.Wait()
}

// Moved from turn_journal.go: reachable only from tests.

// ReadTurnJournal returns the child's journaled turns with Seq > sinceSeq,
// oldest first. sinceSeq 0 returns everything retained.
func ReadTurnJournal(childID string, sinceSeq int64) ([]TurnJournalEntry, error) {
	turnJournalMu.Lock()
	defer turnJournalMu.Unlock()
	entries, err := readTurnJournalLocked(TurnJournalPath(childID))
	if err != nil {
		return nil, err
	}
	out := entries[:0]
	for _, e := range entries {
		if e.Seq > sinceSeq {
			out = append(out, e)
		}
	}
	return out, nil
}

// ResolveInboxConfig returns the [inbox] settings for a parent, with the
// conductor's [conductors.<name>.inbox] override applied when the parent title
// is (a possibly decorated) conductor-<name>. A missing config yields the
// defaults. Prefer ResolveInboxConfigForInstance when the parent instance is
// at hand: it also follows a renamed conductor's stored name.
func ResolveInboxConfig(parentTitle string) InboxConfig {
	return resolveInboxConfigForConductor(inboxConductorNameFromTitle(parentTitle))
}

// Moved from usagelimit.go: reachable only from tests.

// latestAssistantTurnIsRateLimited reports whether the MOST RECENT
// main-conversation assistant turn at path is a believed limit or block
// rejection of any kind, plus whether a verdict could be formed at all. It is
// latestAssistantTurnLimit with the kind collapsed to a bool.
func latestAssistantTurnIsRateLimited(path string, now time.Time) (limited bool, ok bool) {
	v, ok := latestAssistantTurnLimit(path, now)
	return v.Kind != SubstateNone, ok
}

// latestAssistantTurnLimit reports what the MOST RECENT main-conversation
// assistant turn at path says about a limit — usage-limit, model-limit or
// account-blocked with its detail, each only while recent enough to still be
// believed — plus whether a verdict could be formed at all.
//
// ok is false when no assistant turn was found within the escalation bound.
// Callers must treat that as "unknown", never as "fine" — silence being mistaken
// for health is the failure this whole detector exists to stop.
func latestAssistantTurnLimit(path string, now time.Time) (verdict limitVerdict, ok bool) {
	return latestAssistantTurnLimitSince(path, now, time.Time{})
}

// Moved from userconfig.go: reachable only from tests.

// resetSystemdDetectionCacheForTest discards the cached detection result
// so the next call to isSystemdUserScopeAvailable re-probes the host. Used
// only by tests in package session. Not safe for concurrent use with
// callers of isSystemdUserScopeAvailable.
func resetSystemdDetectionCacheForTest() {
	systemdUserScopeOnce = sync.Once{}
	systemdUserScopeAvailable = false
}

// resetCgroupIsolationLogOnceForTest clears the once-guard so the next
// LogCgroupIsolationDecision call re-emits. Test-only — never call from
// production code.
func resetCgroupIsolationLogOnceForTest() {
	cgroupIsolationOnce = sync.Once{}
}

// Moved from wake_send.go: reachable only from tests.

// wakeSend rings one doorbell for parent from the inbox path: a pi parent goes
// over its socket, anything else is typed. nonce is the frame id (a ULID) and
// ids the record ids the frame carries.
func wakeSend(parent *Instance, profile, line, nonce string, ids []string) (wakeOutcome, error) {
	return wakeSendOpt(wakeOpts{}, parent, profile, line, nonce, ids)
}

// Moved from worktree_removal.go: reachable only from tests.

// RemoveSessionWorktreeUnlessShared is the shared-worktree-safe entry point
// (issue #1449). It removes the session's worktree directory only when no OTHER
// live session still references that worktree; otherwise it skips the
// destructive git steps and reports removed=false so the caller merely detaches
// this session from the registry. When this is the last sharer, behaviour is
// identical to RemoveSessionWorktree (including the #1200 reuse guard).
func RemoveSessionWorktreeUnlessShared(inst *Instance, others []*Instance) (removed bool, err error) {
	if OtherSessionsShareWorktree(inst, others) {
		return false, nil
	}
	return RemoveSessionWorktree(inst)
}

// Moved from comms_deliver.go: reachable only from tests.

// commsTransitionGrace covers the lag between a turn reaching the inbox
// and reaching the ledger (the next poll or two) at both ends of a
// parent's time in the canary.
const commsTransitionGrace = 2 * time.Minute

// Moved from env.go: reachable only from tests.

// getToolInlineEnv returns the plain [tools.X].env exports (no secrets), as
// toolInlineEnvExports builds them.
func (i *Instance) getToolInlineEnv() string {
	return i.toolInlineEnvExports(nil).plain
}

// buildEnvExports returns deterministic, shell-quoted export statements,
// without "secret:NAME" entries. Invalid keys are omitted defensively; public
// callers validate and report them before a restart begins.
func buildEnvExports(env map[string]string) string {
	return buildEnvMapExports("restart env", env, nil).plain
}

// getConductorEnv returns the plain conductor meta.json env exports (no
// secrets), as conductorEnvExports builds them.
func (i *Instance) getConductorEnv(ignoreMissing bool) string {
	return i.conductorEnvExports(ignoreMissing, nil).plain
}

// Moved from instance_transcript.go: reachable only from tests.

// parseClaudeLatestUserPrompt parses Claude JSONL data and returns the last
// operator prompt in it. Lines are split in memory, so a record of any size
// (a large tool result) never hides the records after it.
func parseClaudeLatestUserPrompt(data []byte) (string, error) {
	var latestPrompt string
	for len(data) > 0 {
		line := data
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
			line, data = data[:idx], data[idx+1:]
		} else {
			data = nil
		}
		if prompt := claudePromptFromLine(line); prompt != "" {
			latestPrompt = prompt
		}
	}
	return latestPrompt, nil
}
