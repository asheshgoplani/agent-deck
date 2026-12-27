package session

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/asheshgoplani/agent-deck/internal/fswatch"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

var hookLog = logging.ForComponent(logging.CompSession)

const maxHookStatusFileSize = 64 << 10 // status files are a few hundred bytes

const (
	codexConsumeLockAttempts = 4
	codexConsumeLockDelay    = 5 * time.Millisecond
)

// OpenHookFileNoFollow opens a hook artifact for reading without following a
// final-component symlink and without blocking, and only when it is a regular
// file. The hook dirs (the sandbox scope in particular) are writable from a
// container, so a FIFO or device planted there must not stall the reader.
// O_NONBLOCK does not change reads of a regular file.
func OpenHookFileNoFollow(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("hook file %s: not a regular file", path)
	}
	return f, info, nil
}

// readStatusFileNoFollow reads a hook status file without following a
// final-component symlink (O_NOFOLLOW), regular files only and without
// blocking (OpenHookFileNoFollow), and bounded in size, so a compromised
// sandbox cannot symlink <id>.json at a sibling/host/device file to exfiltrate
// or DoS the shared notify-daemon, block it with a FIFO, nor OOM it with a
// huge real <id>.json.
func readStatusFileNoFollow(path string) ([]byte, error) {
	f, _, err := OpenHookFileNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxHookStatusFileSize))
}

// consumeCodexCompletionEvidence durably records a completed generation as
// consumed. Both this record and its lock live under the host-owned hooks root,
// outside the per-instance directory mounted writable into a sandbox. Readers
// mask a matching generation, leaving a concurrently-written newer generation
// intact. Lock acquisition is bounded so status refresh can never be held
// hostage by another process.
func consumeCodexCompletionEvidence(instanceID, generation string) (consumed bool, retErr error) {
	if strings.TrimSpace(instanceID) == "" || strings.TrimSpace(generation) == "" {
		return false, nil
	}
	root := filepath.Join(GetHooksDir(), ".codex-consumed")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return false, err
	}
	base := filepath.Base(instanceID)
	lockPath := filepath.Join(root, base+".lock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return false, err
	}
	defer func() {
		if err := lock.Close(); retErr == nil && err != nil {
			retErr = err
		}
	}()
	locked := false
	for attempt := 0; attempt < codexConsumeLockAttempts; attempt++ {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			locked = true
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return false, err
		}
		if attempt+1 < codexConsumeLockAttempts {
			time.Sleep(codexConsumeLockDelay)
		}
	}
	if !locked {
		return false, nil
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()
	updated, err := json.Marshal(struct {
		Generation string `json:"generation"`
	}{Generation: generation})
	if err != nil {
		return false, err
	}
	generationDir := filepath.Join(root, base)
	if err := os.MkdirAll(generationDir, 0o700); err != nil {
		return false, err
	}
	if err := atomicWriteFile(codexConsumedGenerationPath(instanceID, generation), updated, 0o600); err != nil {
		return false, err
	}
	return true, nil
}

func codexConsumedGenerationPath(instanceID, generation string) string {
	digest := sha256.Sum256([]byte(generation))
	return filepath.Join(GetHooksDir(), ".codex-consumed", filepath.Base(instanceID), fmt.Sprintf("%x.json", digest))
}

func codexCompletionEvidenceConsumed(instanceID, generation string) bool {
	if strings.TrimSpace(instanceID) == "" || strings.TrimSpace(generation) == "" {
		return false
	}
	path := codexConsumedGenerationPath(instanceID, generation)
	data, err := readStatusFileNoFollow(path)
	if err != nil {
		return false
	}
	var record struct {
		Generation string `json:"generation"`
	}
	return json.Unmarshal(data, &record) == nil && record.Generation == generation
}

func maskConsumedCodexCompletion(instanceID string, status *HookStatus) {
	if status == nil || status.CodexStartedGeneration == "" ||
		status.CodexStartedGeneration != status.CodexCompletedGeneration ||
		!codexCompletionEvidenceConsumed(instanceID, status.CodexStartedGeneration) {
		return
	}
	status.CodexStartedGeneration, status.CodexCompletedGeneration = "", ""
	status.CodexStartedSessionID, status.CodexCompletedSessionID = "", ""
	status.codexCompletionConsumed = true
}

// receivedAtFromNS is the time a received_at_ns names, zero for 0.
func receivedAtFromNS(ns int64) time.Time {
	if ns <= 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

// PiOrphanRun is one carried unsettled pi run; TurnEndNS is its turn_end's received
// time (unix ns) when it had one.
type PiOrphanRun struct {
	RunID     string `json:"run_id"`
	TurnEndNS int64  `json:"turn_end_ns,omitempty"`
	Settled   bool   `json:"settled,omitempty"`
	AtNS      int64  `json:"at_ns,omitempty"`
}

// PiOrphanRunsMax is the most orphan entries the status file lists.
const PiOrphanRunsMax = 4

// orphanArray copies the newest PiOrphanRunsMax entries into HookStatus's array.
func orphanArray(list []PiOrphanRun) (a [PiOrphanRunsMax]PiOrphanRun) {
	if len(list) > PiOrphanRunsMax {
		list = list[len(list)-PiOrphanRunsMax:]
	}
	copy(a[:], list)
	return a
}

// ageNS is the time the entry's age is measured from: its turn_end when it had
// one, else the time it was first carried (0 when neither is known).
func (o PiOrphanRun) ageNS() int64 {
	if o.TurnEndNS > 0 {
		return o.TurnEndNS
	}
	return o.AtNS
}

// expired reports whether the entry is older than the consumed-key retention.
func (o PiOrphanRun) expired(now time.Time) bool {
	ref := o.ageNS()
	return ref > 0 && now.Sub(time.Unix(0, ref)) > consumedTurnsTTL
}

// HookStatusExited is the hook status of an agent the user quit on purpose
// (Claude's SessionEnd for /exit or logout, issue #3603). Unlike "dead" its
// pane's end reads as stopped, not error. It never decides the status of a
// live pane: the pane is still shutting down, or a new process owns it.
const HookStatusExited = "exited"

// Values of a hook file's optional "exit_disposition" field (issue #3603).
// The hook handler writes a legacy status next to it, so a binary that
// predates the field reads the record as before:
//   - "exited" goes with status "waiting": the user quit the agent. An older
//     reader classifies a dead pane after "waiting" as stopped, which is
//     right; a reader that knows the field reads HookStatusExited.
//   - "conversation_switch" goes with status "dead": a Claude /clear or
//     /resume ended the conversation, not the process. An older reader keeps
//     reading "dead", as it always did for every SessionEnd; a reader that
//     knows the field reads "waiting" with event SessionEnd, which only a
//     live pane takes as waiting (HookConversationSwitch).
const (
	HookExitDispositionExited = "exited"
	HookExitDispositionSwitch = "conversation_switch"
)

// HookRecordStatus is the status a hook file's record stands for: its
// "status" field read together with its optional "exit_disposition".
func HookRecordStatus(status, disposition string) string {
	switch disposition {
	case HookExitDispositionExited:
		return HookStatusExited
	case HookExitDispositionSwitch:
		return "waiting"
	}
	return status
}

// HookConversationSwitch reports whether a hook record is a SessionEnd that
// ended the conversation but not the process (Claude /clear or /resume,
// issue #3603): status "waiting" from a SessionEnd event. A live pane takes it
// as waiting. It is no evidence that a pane which has since gone ended
// cleanly: the agent was meant to start its next conversation, so a pane
// gone after it is judged like one gone after "dead".
func HookConversationSwitch(status, event string) bool {
	return status == "waiting" && normalizeHookEvent(event) == "sessionend"
}

// normalizeHookEvent lower-cases an event name and drops '_', '-' and
// spaces, as the hook handler's normalizeHookEventKey does, so SessionEnd,
// session_end and session-end compare equal.
func normalizeHookEvent(event string) string {
	return strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(strings.TrimSpace(event)))
}

// HookStatus holds the decoded status from a hook status file.
type HookStatus struct {
	Status                   string    // running, idle, waiting, dead, exited
	SessionID                string    // Native session ID reported by the hook
	Event                    string    // Hook event name
	UpdatedAt                time.Time // When this status was received
	CodexStartedGeneration   string
	CodexCompletedGeneration string
	CodexReplyFrom           string
	CodexReplyText           string
	CodexStartedSessionID    string
	CodexCompletedSessionID  string
	CodexStartedSequence     uint64
	CodexCompletedSequence   uint64
	HookGeneration           string
	Sequence                 uint64
	codexCompletionConsumed  bool
	// LaunchToken is the launch token of the process that wrote the record
	// (launch_token, issue #3603; see launch_token.go). Empty when the
	// writer had none.
	LaunchToken string
	// PiSettleTurnID, PiSettleSessionID and PiSettledAt are a pi run's identity,
	// merged into the status file by the run's agent_settled without a status
	// edge. The next turn_start rebuilds the file and erases them.
	PiSettleTurnID    string
	PiSettleSessionID string
	PiSettledAt       int64 // Unix ms
	// Settles is the writer's capability bit, sent with the run token by a v4+
	// extension (agent_settled itself is v3+). PiRunID is the run token the
	// extension minted at agent_start.
	Settles bool
	PiRunID string
	// PiOrphanRuns are runs that never settled and were overwritten by a newer
	// run's status (see hook-handler); the daemon emits each once under its own key.
	PiOrphanRuns  [PiOrphanRunsMax]PiOrphanRun // the first PiOrphanCount are set; an array keeps HookStatus comparable
	PiOrphanCount int
	// ReceivedAt is when the hook handler received the event that wrote the file
	// (received_at_ns), zero when the file predates it.
	ReceivedAt time.Time
	// PriorWaitingAt is set on a restart (IsRestartHook) or "dead" record
	// written over a "waiting" turn: when that turn was received
	// (prior_waiting_ns, see RestartPriorWaitingNS). Only restart and "dead"
	// records are read for it (HookTurnUnseen). Zero otherwise.
	PriorWaitingAt time.Time
	// DoneStatus/DoneSummary carry a worker-printed completion sentinel
	// detected on the Stop edge (issue #1186). Empty for ordinary turns.
	DoneStatus  string // "ok" or "fail" when a completion sentinel was seen
	DoneSummary string // free-text completion summary
	// TranscriptPath is set when the Stop-edge sentinel scan was inconclusive
	// because the turn's assistant record had not flushed yet (issue #1186
	// flush race). The transition daemon re-scans this path on its poll loop.
	TranscriptPath string
	// Cwd is the working directory the hook payload reported. Issue #1729:
	// used as same-session evidence when deciding whether a candidate session
	// id may bind — empty (legacy files, agents that send no cwd) means "no
	// evidence either way" and never blocks.
	Cwd string
	// Platform is the agent surface the hook payload reported (Hermes
	// extra.platform: "cli", "subagent", ...). Issue #2582: a delegate_task
	// child runs in the parent's process with platform "subagent" and its
	// own session id, so its events must never bind the entry's session.
	// Empty for agents that send no platform.
	Platform string
	// TurnSeq is the hook file's turn_seq: the instance's turn edges
	// (UserPromptSubmit and Stop) so far, carried through every other event
	// (#3012). 0 for a file written before it existed. From the hook file
	// only, so 0 again after ClearHookStatus removes it: a judge reads the
	// count with readHookTurnSeq, which also reads <id>.turnseq.
	TurnSeq uint64
	// ClientType identifies the native hook source (Kimi uses "kimi_code_cli").
	ClientType string
}

// hookGenerationForInstance resolves generation authority by instance, not by
// whichever layout happened to contain a status file. A mode change leaves at
// most one control (seed clears the opposite scope); conflicting controls fail
// closed rather than selecting a stale layout.
type hookGenerationAuthority uint8

const (
	hookGenerationAbsent hookGenerationAuthority = iota
	hookGenerationValid
	hookGenerationAmbiguous
)

func hookGenerationForInstance(instanceID string) (string, hookGenerationAuthority) {
	root := GetHooksDir()
	paths := []string{filepath.Join(root, "sandbox", instanceID, instanceID+".generation.json"), filepath.Join(root, instanceID+".generation.json")}
	found := ""
	for _, path := range paths {
		data, err := readStatusFileNoFollow(path)
		if err != nil {
			if _, statErr := os.Lstat(path); statErr == nil {
				return "", hookGenerationAmbiguous
			}
			continue
		}
		var control struct {
			Generation string `json:"generation"`
		}
		if json.Unmarshal(data, &control) != nil || control.Generation == "" {
			return "", hookGenerationAmbiguous
		}
		if found != "" && found != control.Generation {
			return "", hookGenerationAmbiguous
		}
		found = control.Generation
	}
	if found == "" {
		return "", hookGenerationAbsent
	}
	return found, hookGenerationValid
}

func hookGenerationRecordAccepted(recordGeneration string, generation string, authority hookGenerationAuthority) bool {
	switch authority {
	case hookGenerationAbsent:
		return recordGeneration == ""
	case hookGenerationValid:
		return recordGeneration == generation
	default:
		return false
	}
}

// StatusFileWatcher watches ~/.agent-deck/hooks/ for status file changes
// and updates instance hook status in real time.
type StatusFileWatcher struct {
	hooksDir string
	// sandboxDir is hooksDir/sandbox — the parent of the per-instance scoped
	// subdirs that sandboxed sessions bridge from their containers. Each
	// sandbox session writes …/hooks/sandbox/<id>/<id>.json; the watcher
	// observes these by watching this dir for subdir-create events and adding
	// a watch on each per-instance subdir.
	sandboxDir string
	watcher    *fswatch.Watcher

	mu       sync.RWMutex
	statuses map[string]*HookStatus // instance_id -> latest hook status

	ctx     context.Context
	cancel  context.CancelFunc
	started chan struct{} // closed when Start() begins running
	done    chan struct{} // closed when Start() returns

	// onChange is called when a hook status changes (for TUI refresh)
	onChange func()
}

// NewStatusFileWatcher creates a new watcher for the hooks directory.
// Call Start() to begin watching.
func NewStatusFileWatcher(onChange func()) (*StatusFileWatcher, error) {
	hooksDir := GetHooksDir()

	// The hooks root is shared by all profiles. An unreadable registry must
	// preserve artifacts; polling still bounds descriptors on kqueue.
	if err := pruneHookArtifactsOnStartup(); err != nil {
		hookLog.Warn("hook_prune_failed", slog.String("error", err.Error()))
	}

	// Ensure directory exists
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		return nil, err
	}

	watcher, err := fswatch.NewWatcher()
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())

	return &StatusFileWatcher{
		hooksDir:   hooksDir,
		sandboxDir: filepath.Join(hooksDir, "sandbox"),
		watcher:    watcher,
		statuses:   make(map[string]*HookStatus),
		ctx:        ctx,
		cancel:     cancel,
		started:    make(chan struct{}),
		done:       make(chan struct{}),
		onChange:   onChange,
	}, nil
}

// Start begins watching the hooks directory. Must be called in a goroutine.
func (w *StatusFileWatcher) Start() {
	if w.started != nil {
		close(w.started)
	}
	if w.done != nil {
		defer close(w.done)
	}
	if err := w.watcher.Add(w.hooksDir); err != nil {
		hookLog.Warn("hook_watcher_add_failed", slog.String("dir", w.hooksDir), slog.String("error", err.Error()))
		return
	}

	// Also watch the per-instance sandbox subtree so sandboxed sessions' scoped
	// status writes are observed live. We watch the parent (sandboxDir) for
	// subdir-create events and add a watch on each per-instance subdir (fsnotify
	// is non-recursive, so each dir must be registered explicitly). A failure
	// here is non-fatal: flat-dir (non-sandbox) sessions keep working.
	if err := os.MkdirAll(w.sandboxDir, 0o700); err != nil {
		hookLog.Warn("hook_watcher_sandbox_mkdir_failed", slog.String("dir", w.sandboxDir), slog.String("error", err.Error()))
	} else if err := w.watcher.Add(w.sandboxDir); err != nil {
		hookLog.Warn("hook_watcher_add_failed", slog.String("dir", w.sandboxDir), slog.String("error", err.Error()))
	} else {
		w.addExistingScopedWatches()
	}

	// Load any existing status files on startup (flat + scoped)
	w.loadExisting()

	// Debounce timer: coalesce rapid file events
	var debounceTimer *time.Timer
	pendingFiles := make(map[string]bool)
	var debounce <-chan time.Time
	defer func() {
		if debounceTimer != nil {
			debounceTimer.Stop()
		}
	}()

	for {
		select {
		case <-w.ctx.Done():
			return

		case event, ok := <-w.watcher.Events:
			if !ok {
				return
			}

			// A new per-instance sandbox subdir appeared — register a watch on
			// it so its status-file writes are observed (fsnotify only reports
			// events for explicitly-added dirs). Then scan it once in case the
			// status file was written before the watch was added.
			if event.Op&fsnotify.Create != 0 && filepath.Dir(event.Name) == w.sandboxDir {
				if info, statErr := os.Stat(event.Name); statErr == nil && info.IsDir() {
					if addErr := w.watcher.Add(event.Name); addErr != nil {
						hookLog.Warn("hook_watcher_add_scoped_failed", slog.String("dir", event.Name), slog.String("error", addErr.Error()))
					} else {
						w.loadDir(event.Name)
					}
					continue
				}
			}

			// Only process .json file writes/creates
			if filepath.Ext(event.Name) != ".json" {
				continue
			}
			if event.Op&(fsnotify.Create|fsnotify.Write) == 0 {
				continue
			}

			pendingFiles[event.Name] = true
			if debounceTimer != nil {
				debounceTimer.Stop()
			}
			debounceTimer = time.NewTimer(100 * time.Millisecond)
			debounce = debounceTimer.C

		case <-debounce:
			// Run callbacks in the loop joined by Stop, never after it returns.
			debounce = nil
			for f := range pendingFiles {
				if w.ctx.Err() != nil {
					return
				}
				w.processFile(f)
			}
			clear(pendingFiles)

		case err, ok := <-w.watcher.Errors:
			if !ok {
				return
			}
			if isOverflowError(err) {
				w.handleOverflow(err)
				continue
			}
			hookLog.Warn("hook_watcher_error", slog.String("error", err.Error()))
		}
	}
}

// isOverflowError reports whether err is (or wraps) fsnotify.ErrEventOverflow.
func isOverflowError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, fsnotify.ErrEventOverflow)
}

// handleOverflow recovers from an inotify queue overflow by re-walking the
// hooks directory from disk and atomically replacing the in-memory status
// map. After overflow, individual file events were dropped, so the in-memory
// map can be arbitrarily out of sync with disk; a full re-scan is the only
// reliable recovery.
func (w *StatusFileWatcher) handleOverflow(err error) {
	hookLog.Warn("hook_watcher_overflow_resync",
		slog.String("dir", w.hooksDir),
		slog.String("error", errString(err)),
	)

	rebuilt := w.scanDisk()

	w.mu.Lock()
	w.statuses = rebuilt
	w.mu.Unlock()

	if w.onChange != nil {
		w.onChange()
	}
}

// scanDisk reads every .json hook status file in hooksDir and returns a
// fresh map. Errors on individual files are skipped (they're either
// mid-write or corrupt; the next event will retry).
func (w *StatusFileWatcher) scanDisk() map[string]*HookStatus {
	out := make(map[string]*HookStatus)
	// Flat top-level files (non-sandbox sessions). A read error here is logged
	// because the flat dir is expected to exist.
	if entries, err := os.ReadDir(w.hooksDir); err != nil {
		hookLog.Warn("hook_watcher_scan_read_dir_failed",
			slog.String("dir", w.hooksDir),
			slog.String("error", err.Error()),
		)
	} else {
		w.scanDirEntriesInto(out, w.hooksDir, entries)
	}
	// Per-instance scoped subdirs (sandbox sessions). Missing/absent is benign.
	if subdirs, err := os.ReadDir(w.sandboxDir); err == nil {
		for _, sub := range subdirs {
			if !sub.IsDir() {
				continue
			}
			dir := filepath.Join(w.sandboxDir, sub.Name())
			if entries, rerr := os.ReadDir(dir); rerr == nil {
				w.scanDirEntriesInto(out, dir, entries)
			}
		}
	}
	return out
}

// instanceIDForStatusFile derives the instance ID that OWNS the status file at
// filePath, binding identity to the file's LOCATION — not just its name:
//
//   - Flat top-level file …/hooks/<id>.json (non-sandbox sessions): keyed by
//     filename, as before.
//   - Per-instance scoped file …/hooks/sandbox/<id>/<id>.json (sandbox
//     sessions): keyed by the OWNING SUBDIR name, and accepted ONLY when the
//     basename equals "<subdir>.json".
//
// A sandboxed container can write anywhere inside its OWN …/hooks/sandbox/<id>/
// subdir, but it controls the filename — including naming a file after a victim
// session. Keying purely by filename (the pre-fix behaviour) let such a file
// land at statuses["<victim>"], forging the victim's terminal transition and
// injecting an attacker-chosen done_summary into the conductor's turn. Binding
// the ID to the owning subdir and rejecting any non-matching basename closes
// the forge-sibling and inject-into-conductor vectors. ok=false means the file
// is foreign (or sits in an unrecognized location) and must NOT be stored.
func (w *StatusFileWatcher) instanceIDForStatusFile(filePath string) (string, bool) {
	if filepath.Ext(filePath) != ".json" {
		return "", false
	}
	dir := filepath.Dir(filePath)
	base := filepath.Base(filePath)
	if strings.HasSuffix(base, ".generation.json") {
		return "", false
	}
	// Per-instance scoped subdir: …/hooks/sandbox/<id>/…  (parent-of-dir is the
	// sandbox root, so dir itself is the per-instance subdir named <id>).
	if w.sandboxDir != "" && filepath.Dir(dir) == w.sandboxDir {
		owner := filepath.Base(dir)
		if base != owner+".json" {
			return "", false // foreign-named file inside someone else's subdir
		}
		return owner, true
	}
	// Flat top-level file: …/hooks/<id>.json (non-sandbox sessions).
	if dir == w.hooksDir {
		return strings.TrimSuffix(base, ".json"), true
	}
	// A file directly under …/hooks/sandbox/ (not in a per-instance subdir), or
	// any deeper/unexpected location, is not an authoritative status file.
	return "", false
}

// scanDirEntriesInto parses every .json status file in dir and writes the
// decoded HookStatus into out keyed by its scope-bound instance ID. Files whose
// name does not match their owning sandbox subdir are foreign and skipped.
func (w *StatusFileWatcher) scanDirEntriesInto(out map[string]*HookStatus, dir string, entries []os.DirEntry) {
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		if strings.HasSuffix(entry.Name(), ".generation.json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		instanceID, ok := w.instanceIDForStatusFile(path)
		if !ok {
			continue // foreign-named file in a scoped subdir, or unexpected path
		}
		// No-follow + size-bounded: a compromised sandbox could symlink its
		// <id>.json at a sibling/host/device file, or write a huge real file, to
		// exfiltrate or DoS the daemon. O_NOFOLLOW errors out on a symlink; the
		// bound caps the read.
		data, rerr := readStatusFileNoFollow(path)
		if rerr != nil {
			continue
		}
		var raw struct {
			Status                   string        `json:"status"`
			SessionID                string        `json:"session_id"`
			Event                    string        `json:"event"`
			Timestamp                int64         `json:"ts"`
			DoneStatus               string        `json:"done_status"`
			DoneSummary              string        `json:"done_summary"`
			TranscriptPath           string        `json:"transcript_path"`
			Cwd                      string        `json:"cwd"`
			Platform                 string        `json:"platform"`
			ClientType               string        `json:"client_type"`
			CodexStartedGeneration   string        `json:"codex_started_generation"`
			CodexCompletedGeneration string        `json:"codex_completed_generation"`
			CodexStartedSessionID    string        `json:"codex_started_session_id"`
			CodexCompletedSessionID  string        `json:"codex_completed_session_id"`
			CodexStartedSequence     uint64        `json:"codex_started_sequence"`
			CodexCompletedSequence   uint64        `json:"codex_completed_sequence"`
			HookGeneration           string        `json:"hook_generation"`
			Sequence                 uint64        `json:"sequence"`
			PiSettleTurnID           string        `json:"pi_settle_turn_id"`
			PiSettleSessionID        string        `json:"pi_settle_session_id"`
			PiSettledAt              int64         `json:"pi_settled_at"`
			Settles                  bool          `json:"settles"`
			PiRunID                  string        `json:"pi_run_id"`
			PiOrphanRuns             []PiOrphanRun `json:"pi_orphan_runs"`
			ReceivedAtNS             int64         `json:"received_at_ns"`
			PriorWaitingNS           int64         `json:"prior_waiting_ns"`
			ExitDisposition          string        `json:"exit_disposition"`
			LaunchToken              string        `json:"launch_token"`
		}
		if uerr := json.Unmarshal(data, &raw); uerr != nil {
			continue
		}
		if generation, authority := hookGenerationForInstance(instanceID); !hookGenerationRecordAccepted(raw.HookGeneration, generation, authority) {
			continue
		}
		hookStatus := &HookStatus{
			Status:                   HookRecordStatus(raw.Status, raw.ExitDisposition),
			SessionID:                raw.SessionID,
			Event:                    raw.Event,
			UpdatedAt:                time.Unix(raw.Timestamp, 0),
			DoneStatus:               raw.DoneStatus,
			DoneSummary:              raw.DoneSummary,
			TranscriptPath:           raw.TranscriptPath,
			Cwd:                      raw.Cwd,
			Platform:                 raw.Platform,
			ClientType:               raw.ClientType,
			CodexStartedGeneration:   raw.CodexStartedGeneration,
			CodexCompletedGeneration: raw.CodexCompletedGeneration,
			CodexStartedSessionID:    raw.CodexStartedSessionID,
			CodexCompletedSessionID:  raw.CodexCompletedSessionID,
			CodexStartedSequence:     raw.CodexStartedSequence,
			CodexCompletedSequence:   raw.CodexCompletedSequence,
			HookGeneration:           raw.HookGeneration,
			LaunchToken:              raw.LaunchToken,
			Sequence:                 raw.Sequence,
			PiSettleTurnID:           raw.PiSettleTurnID,
			PiSettleSessionID:        raw.PiSettleSessionID,
			PiSettledAt:              raw.PiSettledAt,
			Settles:                  raw.Settles,
			PiRunID:                  raw.PiRunID,
			PiOrphanRuns:             orphanArray(raw.PiOrphanRuns), PiOrphanCount: min(len(raw.PiOrphanRuns), PiOrphanRunsMax),
			ReceivedAt:     receivedAtFromNS(raw.ReceivedAtNS),
			PriorWaitingAt: receivedAtFromNS(raw.PriorWaitingNS),
		}
		maskConsumedCodexCompletion(instanceID, hookStatus)
		out[instanceID] = hookStatus
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// Stop shuts down the watcher.
func (w *StatusFileWatcher) Stop() {
	w.cancel()
	_ = w.watcher.Close()
	if w.started != nil {
		select {
		case <-w.started:
			if w.done != nil {
				<-w.done
			}
		default:
			// Start() was never launched, so there is nothing to join.
		}
	}
}

// GetHookStatus returns the hook status for an instance, or nil if not available.
func (w *StatusFileWatcher) GetHookStatus(instanceID string) *HookStatus {
	w.mu.RLock()
	status := w.statuses[instanceID]
	if status == nil {
		w.mu.RUnlock()
		return nil
	}
	copy := *status
	w.mu.RUnlock()
	// Consumption writes do not touch the sandbox-owned hook JSON and therefore
	// do not produce an fsnotify event. Re-mask a copy on every retrieval so a
	// cached completed generation cannot be fed back into an Instance.
	maskConsumedCodexCompletion(instanceID, &copy)
	return &copy
}

// ClearHookStatus removes the cached hook status for an instance.
func (w *StatusFileWatcher) ClearHookStatus(instanceID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.statuses, instanceID)
}

// loadExisting reads all current status files on startup — both the flat
// top-level files (non-sandbox sessions) and the per-instance scoped subdir
// files (sandbox sessions under …/hooks/sandbox/<id>/).
func (w *StatusFileWatcher) loadExisting() {
	w.loadDir(w.hooksDir)
	w.loadScopedDirs()
}

// loadDir processes every .json status file directly inside dir (non-recursive).
func (w *StatusFileWatcher) loadDir(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		w.processFile(filepath.Join(dir, entry.Name()))
	}
}

// loadScopedDirs processes the status file inside each per-instance sandbox
// subdir under sandboxDir.
func (w *StatusFileWatcher) loadScopedDirs() {
	entries, err := os.ReadDir(w.sandboxDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		w.loadDir(filepath.Join(w.sandboxDir, entry.Name()))
	}
}

// addExistingScopedWatches registers an fsnotify watch on each per-instance
// sandbox subdir that already exists when the watcher starts.
func (w *StatusFileWatcher) addExistingScopedWatches() {
	entries, err := os.ReadDir(w.sandboxDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(w.sandboxDir, entry.Name())
		if err := w.watcher.Add(dir); err != nil {
			hookLog.Warn("hook_watcher_add_scoped_failed", slog.String("dir", dir), slog.String("error", err.Error()))
		}
	}
}

// processFile reads a status file and updates the internal map.
// Closes logging-review G9/G10/G11: corrupt files now WARN instead of
// fail-open silently; success-path logs at INFO with file path so a hook
// audit can be done without opening SQLite.
func (w *StatusFileWatcher) processFile(filePath string) {
	// Bind identity to the file's LOCATION before reading it. A scoped sandbox
	// file is authoritative ONLY for the instance that owns its subdir; a
	// foreign-named file planted inside another instance's writable subdir is
	// rejected here so a compromised container cannot forge a sibling's status
	// (or inject a done_summary into the conductor via a victim-named file).
	instanceID, ok := w.instanceIDForStatusFile(filePath)
	if !ok {
		hookLog.Warn("hook_file_foreign_scope_rejected", slog.String("path", filePath))
		return
	}

	// No-follow + size-bounded read (see readStatusFileNoFollow): O_NOFOLLOW
	// makes a symlinked <id>.json error out here rather than disclose the
	// symlink target, and the bound caps a huge real file so a compromised
	// sandbox cannot OOM the shared notify-daemon.
	data, err := readStatusFileNoFollow(filePath)
	if err != nil {
		// Not-exist is benign (file was deleted between event and read).
		// Anything else (incl. ELOOP on a symlinked path) is real corruption.
		if !os.IsNotExist(err) {
			hookLog.Warn("hook_file_corrupt",
				slog.String("path", filePath),
				slog.String("reason", "read"),
				slog.String("error", err.Error()),
			)
		}
		return
	}

	var status struct {
		Status                   string        `json:"status"`
		SessionID                string        `json:"session_id"`
		Event                    string        `json:"event"`
		Timestamp                int64         `json:"ts"`
		DoneStatus               string        `json:"done_status"`
		DoneSummary              string        `json:"done_summary"`
		TranscriptPath           string        `json:"transcript_path"`
		Cwd                      string        `json:"cwd"`
		Platform                 string        `json:"platform"`
		ClientType               string        `json:"client_type"`
		CodexStartedGeneration   string        `json:"codex_started_generation"`
		CodexCompletedGeneration string        `json:"codex_completed_generation"`
		CodexStartedSessionID    string        `json:"codex_started_session_id"`
		CodexCompletedSessionID  string        `json:"codex_completed_session_id"`
		CodexStartedSequence     uint64        `json:"codex_started_sequence"`
		CodexCompletedSequence   uint64        `json:"codex_completed_sequence"`
		HookGeneration           string        `json:"hook_generation"`
		Sequence                 uint64        `json:"sequence"`
		PiSettleTurnID           string        `json:"pi_settle_turn_id"`
		PiSettleSessionID        string        `json:"pi_settle_session_id"`
		PiSettledAt              int64         `json:"pi_settled_at"`
		Settles                  bool          `json:"settles"`
		PiRunID                  string        `json:"pi_run_id"`
		PiOrphanRuns             []PiOrphanRun `json:"pi_orphan_runs"`
		ReceivedAtNS             int64         `json:"received_at_ns"`
		PriorWaitingNS           int64         `json:"prior_waiting_ns"`
		ExitDisposition          string        `json:"exit_disposition"`
		LaunchToken              string        `json:"launch_token"`
	}
	if err := json.Unmarshal(data, &status); err != nil {
		hookLog.Warn("hook_file_corrupt",
			slog.String("path", filePath),
			slog.String("reason", "unmarshal"),
			slog.String("error", err.Error()),
			slog.Int("bytes_read", len(data)),
		)
		return
	}
	if generation, authority := hookGenerationForInstance(instanceID); !hookGenerationRecordAccepted(status.HookGeneration, generation, authority) {
		return
	}

	hookStatus := &HookStatus{
		Status:                   HookRecordStatus(status.Status, status.ExitDisposition),
		SessionID:                status.SessionID,
		Event:                    status.Event,
		UpdatedAt:                time.Unix(status.Timestamp, 0),
		DoneStatus:               status.DoneStatus,
		DoneSummary:              status.DoneSummary,
		TranscriptPath:           status.TranscriptPath,
		Cwd:                      status.Cwd,
		Platform:                 status.Platform,
		ClientType:               status.ClientType,
		CodexStartedGeneration:   status.CodexStartedGeneration,
		CodexCompletedGeneration: status.CodexCompletedGeneration,
		CodexStartedSessionID:    status.CodexStartedSessionID,
		CodexCompletedSessionID:  status.CodexCompletedSessionID,
		CodexStartedSequence:     status.CodexStartedSequence,
		CodexCompletedSequence:   status.CodexCompletedSequence,
		HookGeneration:           status.HookGeneration,
		LaunchToken:              status.LaunchToken,
		Sequence:                 status.Sequence,
		PiSettleTurnID:           status.PiSettleTurnID,
		PiSettleSessionID:        status.PiSettleSessionID,
		PiSettledAt:              status.PiSettledAt,
		Settles:                  status.Settles,
		PiRunID:                  status.PiRunID,
		PiOrphanRuns:             orphanArray(status.PiOrphanRuns), PiOrphanCount: min(len(status.PiOrphanRuns), PiOrphanRunsMax),
		ReceivedAt:     receivedAtFromNS(status.ReceivedAtNS),
		PriorWaitingAt: receivedAtFromNS(status.PriorWaitingNS),
	}
	maskConsumedCodexCompletion(instanceID, hookStatus)

	w.mu.Lock()
	if prior := w.statuses[instanceID]; prior != nil && status.HookGeneration != "" && prior.HookGeneration == status.HookGeneration && status.Sequence <= prior.Sequence {
		w.mu.Unlock()
		return
	}
	w.statuses[instanceID] = hookStatus
	w.mu.Unlock()

	hookLog.Info("hook_status_updated",
		slog.String("instance", instanceID),
		slog.String("status", status.Status),
		slog.String("event", status.Event),
		slog.String("path", filePath),
	)

	if w.onChange != nil {
		w.onChange()
	}
}

// GetHooksDir returns the path to the hooks status directory.
func GetHooksDir() string {
	path, err := dataPath("hooks", "hooks")
	if err != nil {
		return tempAgentDeckPath("hooks")
	}
	return path
}
