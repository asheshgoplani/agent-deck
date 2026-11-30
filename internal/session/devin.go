package session

import (
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"al.essio.dev/pkg/shellescape"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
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

// GetDevinCommand returns the devin command to launch: the command of a
// [tools.devin] entry, which users set while devin was a custom tool and
// which stays honored now that it is built in, else the bare binary.
func GetDevinCommand() string {
	return GetToolCommand("devin")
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
	if sid := i.devinRecordedResumeID(); sid != "" {
		return sid
	}
	epoch, bound := i.devinScanStart()
	if _, ok := i.claimDevinSession(bound, nil, epoch); !ok {
		return ""
	}
	return i.devinBindingID()
}

// devinRecordedResumeID is the conversation this instance already owns: its
// Devin binding, else the generic session id a legacy [tools.devin] entry
// with resume_flag recorded before devin was built in (scope-checked by
// GetGenericSessionID). "" when neither exists.
func (i *Instance) devinRecordedResumeID() string {
	if sid := i.devinBindingID(); sid != "" {
		return sid
	}
	return strings.TrimSpace(i.GetGenericSessionID())
}

// devinStartCommand is the launch command of Start and StartWithMessage:
// resume the conversation this instance owns when it has one, so a stopped
// session that is started again continues it instead of opening a new one
// detection would then never capture. Otherwise a fresh launch, stamped as a
// new spawn for the discovery bound.
func (i *Instance) devinStartCommand() string {
	if sid := i.devinRecordedResumeID(); sid != "" {
		return i.buildDevinResumeCommand(sid)
	}
	i.beginDevinSpawn()
	return i.buildDevinCommand(i.Command)
}

// beginDevinSpawn stamps a fresh devin launch: DevinStartedAt lower-bounds
// the sessions.db scan, and the new epoch makes any discovery still in
// flight for the previous spawn unable to bind (recordDevinSession).
func (i *Instance) beginDevinSpawn() {
	i.devinLifeMu.Lock()
	defer i.devinLifeMu.Unlock()
	i.devinMu.Lock()
	i.DevinStartedAt = time.Now().UnixMilli()
	i.devinEpoch++
	i.devinAwaitingSpawn = false
	i.devinMu.Unlock()
}

// clearDevinBinding drops the binding for a fresh restart: in memory, in
// the store, and DEVIN_SESSION_ID in the pane's environment (which
// SyncSessionIDsFromTmux would otherwise adopt back). It first stops and
// joins the post-spawn detector, then clears under devinLifeMu, the guard
// recordDevinSession holds from its epoch check through publishing. So a
// bind either finishes before the clear, which then removes it, or sees the
// advanced epoch and publishes nothing. The detector is stopped outside the
// guard: it may be waiting for that guard to publish.
func (i *Instance) clearDevinBinding() error {
	i.stopDevinDetection()
	devinClearLocking(i)
	i.devinLifeMu.Lock()
	defer i.devinLifeMu.Unlock()
	i.devinMu.Lock()
	i.DevinSessionID = ""
	i.DevinDetectedAt = time.Time{}
	i.DevinStartedAt = 0
	i.lastDevinScanAt = time.Time{}
	i.devinEpoch++
	// Until the next spawn stamps its start, LastStartedAt still holds the
	// previous run's start, and a scan under it would find and bind the
	// conversation this clear just dropped. claimDevinSession refuses while
	// this is set; beginDevinSpawn clears it.
	i.devinAwaitingSpawn = true
	i.devinMu.Unlock()
	if ts := i.tmuxSession; ts != nil {
		_ = ts.UnsetEnvironment("DEVIN_SESSION_ID")
	}
	return i.persistDevinSessionCleared()
}

// devinClearLocking runs in clearDevinBinding just before it takes
// devinLifeMu. Tests use it to know the clear has reached the guard.
var devinClearLocking = func(*Instance) {}

// devinScanStart is the epoch and discovery bound a scan runs under, read
// together under devinMu. Read separately, a fresh restart between the two
// reads paired the previous spawn's bound with the new epoch, and an old
// conversation passed recordDevinSession's epoch check.
func (i *Instance) devinScanStart() (epoch uint64, bound time.Time) {
	i.devinMu.Lock()
	epoch, started := i.devinEpoch, i.DevinStartedAt
	i.devinMu.Unlock()
	return epoch, devinBoundFrom(i.LastStartedAt, started)
}

// devinBinding snapshots the recorded binding: both fields from one
// observation, read under devinMu like every write to them.
func (i *Instance) devinBinding() (sessionID string, detectedAt time.Time) {
	i.devinMu.Lock()
	defer i.devinMu.Unlock()
	return strings.TrimSpace(i.DevinSessionID), i.DevinDetectedAt
}

func (i *Instance) devinBindingID() string {
	sid, _ := i.devinBinding()
	return sid
}

func (i *Instance) devinCurrentEpoch() uint64 {
	i.devinMu.Lock()
	defer i.devinMu.Unlock()
	return i.devinEpoch
}

// devinDiscoveryBound is the earliest a session row this instance's current
// run created can be stamped: the later of the persisted LastStartedAt and
// the in-process DevinStartedAt. Zero when neither is known (an instance
// that never started here or in a saved row).
func (i *Instance) devinDiscoveryBound() time.Time {
	_, bound := i.devinScanStart()
	return bound
}

func devinBoundFrom(lastStarted time.Time, started int64) time.Time {
	bound := lastStarted
	if started > 0 {
		if t := time.UnixMilli(started); t.After(bound) {
			bound = t
		}
	}
	return bound
}

// Devin writes its sessions row lazily: only when the first prompt is
// submitted, not at spawn. A launch with --message submits it seconds after
// the TUI becomes interactive; a plain launch waits for the user, possibly
// for minutes. So id capture runs on three paths, each cheap and bounded:
//
//   - PostStartSync (postStartSyncDevin): a CLI that started the session
//     polls up to its wait budget before saving and exiting, which catches
//     the row a --message launch has just made devin write.
//   - the post-spawn detector (startDevinDetection): polls with backoff for
//     devinDetectWindow in the process that spawned the pane.
//   - the status pass (UpdateDevinSession): any long-lived process polling
//     status (TUI, web, daemon) retries while no id is recorded, every
//     devinStatusScanFast for a fresh spawn and devinStatusScanSlow after.
//
// All three bind through recordDevinSession, so the first hit wins.
var (
	devinDetectFirstPoll = time.Second
	devinDetectMaxPoll   = 15 * time.Second
	devinDetectWindow    = 3 * time.Minute
	devinStatusScanFast  = 2 * time.Second
	devinStatusScanSlow  = 30 * time.Second
	devinPostStartPoll   = 250 * time.Millisecond
)

// devinDetector is a running post-spawn detector: closing stop ends it, and
// done is closed once it has returned. epoch is the spawn it belongs to.
type devinDetector struct {
	stop, done chan struct{}
	epoch      uint64
}

// devinDetections tracks every detector goroutine, so tests that spawn devin
// can wait for all of them — mirrors codexDetections. Production code joins
// a detector through stopDevinDetection instead.
var devinDetections sync.WaitGroup

// startDevinDetection runs the post-spawn detector for the spawn that just
// started. It first stops and joins the previous spawn's detector, so a
// restart never leaves one behind and an old detector can never bind the
// new run's session. Kill joins the last one (stopDevinDetection).
func (i *Instance) startDevinDetection() {
	i.stopDevinDetection()
	d := &devinDetector{stop: make(chan struct{}), done: make(chan struct{})}
	i.devinMu.Lock()
	d.epoch = i.devinEpoch
	i.devinDetect = d
	i.devinMu.Unlock()
	devinDetections.Add(1)
	go func() {
		defer devinDetections.Done()
		defer close(d.done)
		i.detectDevinSessionAsync(d)
	}()
}

// stopDevinDetection ends the running post-spawn detector, if any, and waits
// for it to return. It returns after at most the store query in flight.
// Called by killInternal (Stop/Kill) and by startDevinDetection.
func (i *Instance) stopDevinDetection() {
	i.devinMu.Lock()
	d := i.devinDetect
	i.devinDetect = nil
	i.devinMu.Unlock()
	if d == nil {
		return
	}
	close(d.stop)
	<-d.done
}

// detectDevinSessionAsync polls for the sessions row this spawn creates,
// backing off from devinDetectFirstPoll to devinDetectMaxPoll, until it
// binds one, the spawn is stopped or superseded, or devinDetectWindow ends.
// The scan is bounded by the spawn's start time, so it can only bind the
// session this run created, never an older same-directory conversation.
func (i *Instance) detectDevinSessionAsync(d *devinDetector) {
	bound := i.devinDiscoveryBound()
	deadline := time.Now().Add(devinDetectWindow)
	delay := devinDetectFirstPoll
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for attempt := 1; ; attempt++ {
		select {
		case <-d.stop:
			return
		case <-timer.C:
		}
		if i.devinSessionRecorded() {
			return // bound already (restart discovery, PostStartSync, the status pass)
		}
		if sessionID, ok := i.claimDevinSession(bound, d, d.epoch); sessionID != "" {
			if ok {
				sessionLog.Debug("devin_session_detected", slog.String("session_id", sessionID), slog.Int("attempt", attempt))
				return
			}
			if i.devinSessionRecorded() {
				return
			}
		}
		if !time.Now().Before(deadline) {
			sessionLog.Debug("devin_detection_no_session", slog.Int("attempts", attempt))
			return
		}
		delay = min(delay*2, devinDetectMaxPoll)
		timer.Reset(delay)
	}
}

// postStartSyncDevin is PostStartSync for devin: it waits up to maxWait for
// this spawn's sessions row. A CLI calls it right after StartWithMessage has
// submitted the prompt, which is what makes devin write the row, and exits
// soon after, taking its post-spawn detector with it.
func (i *Instance) postStartSyncDevin(maxWait time.Duration) {
	epoch, bound := i.devinScanStart()
	if bound.IsZero() {
		return
	}
	deadline := time.Now().Add(maxWait)
	for !i.devinSessionRecorded() {
		if _, ok := i.claimDevinSession(bound, nil, epoch); ok {
			return
		}
		if !time.Now().Before(deadline) {
			return
		}
		time.Sleep(devinPostStartPoll)
	}
}

// UpdateDevinSession is the status pass's id capture for a devin session
// that has not recorded one yet (see the three paths above). It is
// rate-limited by lastDevinScanAt and does SQLite I/O, so callers run it
// without i.mu. An instance with no known start time is skipped: an
// unbounded scan could bind another conversation in the same directory.
func (i *Instance) UpdateDevinSession() {
	if i.Tool != "devin" {
		return
	}
	// The scan runs unlocked and is not joined by teardown; the epoch it
	// started under, read with its bound in one observation, is what keeps a
	// result that lands after a fresh restart from binding the previous
	// conversation.
	i.devinMu.Lock()
	epoch, started := i.devinEpoch, i.DevinStartedAt
	bound := devinBoundFrom(i.LastStartedAt, started)
	interval := devinStatusScanSlow
	if time.Since(bound) < devinDetectWindow {
		interval = devinStatusScanFast
	}
	if bound.IsZero() || strings.TrimSpace(i.DevinSessionID) != "" || (!i.lastDevinScanAt.IsZero() && time.Since(i.lastDevinScanAt) < interval) {
		i.devinMu.Unlock()
		return
	}
	i.lastDevinScanAt = time.Now()
	i.devinMu.Unlock()
	if sessionID, ok := i.claimDevinSession(bound, nil, epoch); ok {
		sessionLog.Debug("devin_session_detected_by_status_pass", slog.String("session_id", sessionID))
	}
}

// discoverDevinSession is the scan every capture path runs: the newest
// devin session row for the instance's working directory created since
// bound, skipping ids that other instances in this profile have recorded.
// Without the skip, two devin sessions in one directory take the newest row
// for both. The skip set is one state-db read per scan, not per row.
func (i *Instance) discoverDevinSession(bound time.Time) string {
	taken, known := i.devinSessionIDsBoundElsewhere()
	if !known {
		return "" // peer ownership unknown this attempt: the next one retries
	}
	return findLatestDevinSession(i.EffectiveWorkingDir(), bound, taken)
}

// devinSessionIDsBoundElsewhere reads the devin ids other instances of this
// instance's profile have recorded. known is false when the read failed:
// binding without the exclusions could take another instance's
// conversation, so discovery skips that attempt. Only a missing state
// database (an instance with no profile store, where there are no peers to
// read) is known with no exclusions.
func (i *Instance) devinSessionIDsBoundElsewhere() (bound map[string]bool, known bool) {
	err := i.withOwningStateDB(func(db *statedb.StateDB) error {
		var err error
		bound, err = db.DevinSessionIDsBoundElsewhere(i.ID)
		return err
	})
	switch {
	case errors.Is(err, errNoStateDB):
		return nil, true
	case err != nil:
		sessionLog.Debug("devin_bound_ids_read_failed", slog.String("instance_id", i.ID), slog.String("error", err.Error()))
		return nil, false
	}
	return bound, true
}

func (i *Instance) devinSessionRecorded() bool {
	return i.devinBindingID() != ""
}

// devinClaimMu serializes "read peers, pick row, bind" across the devin
// instances of this process, so two same-directory sessions cannot both
// read the same peer set and claim one conversation. Across processes the
// store's conditional claim (statedb.ClaimDevinSessionBinding) is the guard.
var devinClaimMu sync.Mutex

// claimDevinSession discovers and binds in one step under devinClaimMu.
// sessionID is the row discovery picked ("" for none); ok reports whether
// it is now this instance's binding.
func (i *Instance) claimDevinSession(bound time.Time, owner *devinDetector, epoch uint64) (sessionID string, ok bool) {
	devinClaimMu.Lock()
	defer devinClaimMu.Unlock()
	i.devinMu.Lock()
	awaiting := i.devinAwaitingSpawn
	i.devinMu.Unlock()
	if awaiting {
		return "", false // between a fresh-restart clear and the new spawn
	}
	sessionID = i.discoverDevinSession(bound)
	if sessionID == "" {
		return "", false
	}
	return sessionID, i.recordDevinSession(sessionID, owner, epoch)
}

// devinRecordPublishing runs inside recordDevinSession's guard, after the
// epoch check and before anything is published. Tests pause it there.
var devinRecordPublishing = func(*Instance) {}

// recordDevinSession binds sessionID as this instance's devin session
// unless one is already recorded, owner (the post-spawn detector that found
// it, nil for the other paths) has been stopped or superseded, a new spawn
// or a fresh restart moved the epoch past the one the scan began in, or the
// store says another instance claimed it first. It holds devinLifeMu from
// the epoch check through the store claim, the in-memory binding and
// DEVIN_SESSION_ID, so a fresh restart (clearDevinBinding) cannot land
// between the check and the publish.
func (i *Instance) recordDevinSession(sessionID string, owner *devinDetector, epoch uint64) bool {
	i.devinLifeMu.Lock()
	defer i.devinLifeMu.Unlock()
	i.devinMu.Lock()
	stale := strings.TrimSpace(i.DevinSessionID) != "" || (owner != nil && i.devinDetect != owner) || i.devinEpoch != epoch
	i.devinMu.Unlock()
	if stale {
		return false
	}
	devinRecordPublishing(i)
	if !i.claimDevinSessionInStore(sessionID) {
		return false
	}
	i.devinMu.Lock()
	i.DevinSessionID = sessionID
	i.DevinDetectedAt = time.Now()
	i.devinMu.Unlock()
	if ts := i.tmuxSession; ts != nil {
		if err := ts.SetEnvironment("DEVIN_SESSION_ID", sessionID); err != nil {
			sessionLog.Warn("devin_set_env_failed", slog.String("error", err.Error()))
		}
	}
	return true
}

// claimDevinSessionInStore records the binding in the owning state db unless
// another instance there already holds the id. An instance whose row is not
// saved yet does not claim (no durable claim to publish behind) and the next
// scan retries; nor does a failed write. With no state db at all there is no
// store to coordinate through and it claims.
func (i *Instance) claimDevinSessionInStore(sessionID string) bool {
	claimed := false
	err := i.withOwningStateDB(func(db *statedb.StateDB) error {
		var err error
		claimed, err = db.ClaimDevinSessionBinding(i.ID, sessionID, time.Now())
		return err
	})
	switch {
	case errors.Is(err, errNoStateDB):
		return true
	case err != nil:
		sessionLog.Warn("devin_session_claim_failed", slog.String("instance_id", i.ID), slog.String("error", err.Error()))
		return false
	case !claimed:
		sessionLog.Debug("devin_session_claimed_elsewhere", slog.String("instance_id", i.ID), slog.String("session_id", sessionID))
	}
	return claimed
}
