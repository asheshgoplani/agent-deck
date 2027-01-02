package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/comms"
	"github.com/asheshgoplani/agent-deck/internal/desknotify"
	"github.com/asheshgoplani/agent-deck/internal/health"
	"github.com/asheshgoplani/agent-deck/internal/optiming"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

const (
	notifyPollFast   = 1 * time.Second
	notifyPollMedium = 2 * time.Second
	notifyPollSlow   = 3 * time.Second
	hookFreshWindow  = 45 * time.Second

	// inboxTTLSweepInterval rate-limits the per-process TTL sweep over
	// every inbox file. Issue #962 variant: without a periodic sweep,
	// the cleanup-on-success path alone can't reach entries whose
	// children never transition again. One pass per hour keeps the
	// disk churn negligible while bounding inbox size to TTL+1h.
	inboxTTLSweepInterval = time.Hour

	// notifyHeartbeatWriteInterval throttles notify-daemon.heartbeat rewrites
	// inside the 1-3s poll loop (#3414). NotifyHeartbeatStaleAfter is 90s, so
	// stamping every 15s keeps 6x headroom while cutting file create+rename
	// churn by an order of magnitude. The first pass always stamps immediately.
	notifyHeartbeatWriteInterval = 15 * time.Second

	// daemonTmuxCacheRefreshWindow bounds how long a single SyncOnce pass
	// reuses its warmed global tmux session/pane cache across profiles. Kept
	// at half of tmux's 2s sessionCacheTTL so a slow multi-profile pass
	// re-warms before the cache can expire.
	daemonTmuxCacheRefreshWindow = 1 * time.Second

	// window_activity has one-second resolution. As in the web quiet cache,
	// let the activity second pass before trusting a sample, and bound reuse.
	daemonQuietPaneAge = 2 * time.Second
	daemonQuietMaxAge  = 60 * time.Second
)

type hookTransitionCandidate struct {
	// ReceivedAt is the hook record's exact time (zero when it has none).
	ReceivedAt time.Time
	ToStatus   string
	Timestamp  time.Time
	// Event is the hook event behind the candidate (Stop, PermissionRequest,
	// Notification, ...). Empty for candidates built without one.
	Event string
}

type TransitionDaemon struct {
	notifier *TransitionNotifier

	// deskNotifier alerts the OPERATOR (not a parent session) when a session
	// needs input. Distinct from notifier above, which is parent-keyed and so
	// cannot reach a top-level session. Opt-in via [notifications] desktop.
	deskNotifier *desknotify.Notifier
	// Only the long-running daemon can wait for a Read action.
	readContext context.Context
	// deskClientAttached, deskPlaySound and deskRunCommand are the
	// [notifications] skip_attached query, sound player and command hook
	// (#3628). nil means the real implementation; tests inject fakes.
	deskClientAttached func(*Instance) (bool, error)
	deskPlaySound      func(argv []string, sound string) error
	deskRunCommand     func(argv []string, payload []byte) (desknotify.CommandResult, error)

	hookWatcher *StatusFileWatcher

	storages map[string]*Storage

	lastStatus  map[string]map[string]string
	initialized map[string]bool

	// livePrior carries, per (profile, instance), the verdict the no-live-TUI
	// probe loop settled on the previous pass plus its pending-flip flag, so
	// the running→waiting/error debounce survives the per-pass Instance
	// reload (LoadWithGroups builds fresh objects). See Instance.SeedLiveStatusPrior.
	livePrior map[string]map[string]liveStatusPrior

	// lastDone tracks the most recently emitted completion sentinel per
	// (profile, instance) so a finished event (issue #1186) is emitted once
	// per distinct completion. Re-reading the same done-bearing hook file
	// across polls — or a later identical Stop — does not re-fire.
	lastDone map[string]map[string]DoneSignal

	// lastSuppressedDone is lastDone for completions recorded while delivery
	// is off, keyed on the Stop edge as well as the signal: a later identical
	// sentinel on a new Stop is a new completion. Kept apart from lastDone so
	// that once delivery is back on, an identical new completion is delivered.
	lastSuppressedDone map[string]map[string]suppressedDone

	// lastTurn tracks, per (profile, instance), the last COMPLETED TURN recorded
	// into the drainable ledgers. Keyed by status + the transcript signal, so a
	// session parked at `waiting` records once and a genuinely new turn records
	// again. This is what makes recording independent of whether the daemon
	// happened to observe the session mid-`running`: see recordTerminalTurns.
	lastTurn map[string]map[string]string

	// passStatus is the pass's one read of each instance's hook status file
	// (see statusSnapshot); nil outside SyncOnce.
	passStatus map[string]*HookStatus
	// orphansEmitted: per instance, the carried pi runs already emitted (see
	// recordOrphanedPiRuns).
	orphansEmitted map[string]map[string]bool

	// journaledRun maps (profile, child) to the turn uuid emitTurn journaled
	// for it since this daemon last saw the child running (issue #2481). The
	// snapshot edge that follows a hook-path record of the same run is that
	// same turn, not a stale-signal turn, so it must not be forced urgent and
	// journaled again. nil-safe; see forgetJournaledTurnsOfRunning.
	journaledRun map[string]map[string]string
	// bootPanes is the last pane substate bootAttention captured per child
	// (fresh_start.go), so a quiet boot costs one capture per bootPaneRecheck.
	bootPanes map[string]bootPaneSample

	// lastSelfTurn is the last turn emitTurn skipped per top-level conductor
	// (issue #2481). Those turns are not journaled, so this is what tells a
	// re-observation of the same turn from a new one.
	lastSelfTurn map[string]TurnJournalEntry

	// codexTurns is the per-(profile, child) memory of observed Codex runs
	// that makes every real Codex turn end yield exactly one record
	// (issue #2900, codex_turn_tracker.go). codexComposerIdle replaces the
	// fallback's pane probe and codexFallbackAfter its delay in tests (nil
	// and 0: codexPaneAtComposer and codexTurnFallbackAfter).
	codexTurns         map[string]map[string]*codexTurnTrack
	codexComposerIdle  func(*Instance) bool
	codexFallbackAfter time.Duration // 0: codexTurnFallbackAfter

	// turnLiveCheck decides whether an instance is a live session or a stale
	// registry row. A seam because the real check probes tmux, which a unit test
	// cannot and should not do — and testing this logic is the whole point after a
	// field failure that a passing suite failed to catch.
	turnLiveCheck func(inst *Instance) bool

	// idleExitPending holds, per (profile, child), the idle status a child
	// flipped to error from and since when its pane is gone, until a later
	// pass confirms the death (#2806). idleExitAlive is the pane liveness
	// seam; nil means idleChildProcessAlive. idleExitTold holds children
	// the restart sweep already reported failed, so that is not reported
	// twice (#2813).
	idleExitPending map[string]map[string]idleExitEntry
	idleExitAlive   func(inst *Instance) bool
	idleExitTold    map[string]map[string]bool

	// idleTimeouts enforces per-session idle timeouts (#1143) while no TUI
	// runs (#3271), one watcher per profile, ticked at most every
	// idleTimeoutEvery (transition_daemon_idle_timeout.go). Accessed only
	// from the single-threaded Run loop.
	idleTimeouts     map[string]*daemonIdleTimeouts
	idleTimeoutEvery time.Duration
	idleStopPass     idleStopPass

	// lastDoneScan tracks, per (profile, instance), the hook-status timestamp
	// whose pending transcript rescan (issue #1186 flush race) reached a
	// conclusive answer — assistant record flushed, sentinel present or not.
	// It stops the daemon from re-reading the transcript tail every poll for
	// the rest of the freshness window once the scan has resolved; an
	// UNRESOLVED (still-unflushed) scan is deliberately not recorded so the
	// next poll retries.
	lastDoneScan map[string]map[string]time.Time

	// lastInboxTTLSweep tracks the most recent SweepInboxByTTL call so
	// the daemon runs it at most once per inboxTTLSweepInterval. Zero
	// means "never run" — the first SyncOnce pass will perform it.
	lastInboxTTLSweep time.Time

	// selfheal holds the per-profile observe-only self-heal engines (lazily
	// created). Driven by this poll loop — NOT a new daemon (F3: no watchdog
	// stacking). nil until the first enabled pass.
	selfheal *selfHealRegistry

	// idleRefresh moves idle sessions onto newer tool builds (ASK-14); see
	// idle_build_refresh.go. Lazily created.
	idleRefresh *idleRefreshState

	// restart is the memory of restart tokens (#2792, restart_resume.go).
	restart     *restartState
	restartOnce sync.Once

	// lastProbeStall rate-limits the probe-stall breadcrumb per (profile|key)
	// so a permanently wedged instance — which times out again on every poll —
	// logs at most once per probeStallLogInterval instead of flooding the log
	// every few seconds. Accessed only from the single-threaded Run loop.
	lastProbeStall map[string]time.Time

	// lastDesktopNotify records the status a desktop notification was last
	// raised for, per (profile, instance), so the notification is EDGE
	// triggered rather than level triggered.
	//
	// The snapshot path is naturally edge-triggered: ShouldNotifyTransition
	// requires from==running and prev is refreshed each pass, so a session that
	// stays waiting is skipped. The hook-candidate path is NOT.
	// terminalHookTransitionCandidate accepts any hook file updated within
	// hookFreshWindow (45s), so a session that stops and stays waiting yields a
	// candidate on every poll for that whole window. The transition notifier's
	// own 90s dedup sits DOWNSTREAM in NotifyTransition and cannot cover a
	// desktop call placed before it. Without this map one answered prompt would
	// raise roughly 15-22 banners at a 2-3s poll interval.
	//
	// Accessed only from the single-threaded Run loop, like lastProbeStall.
	lastDesktopNotify map[string]string

	// Comms Ledger (docs/comms.md): one open ledger per profile with its
	// daemon.lock handle, the time of the last failed open or commit per
	// profile (retry backoff), the last prompt-start edge seen per child
	// (the trigger of its next turn), and the last spool prune. Single-
	// threaded, like the maps above.
	ledgers          map[string]*comms.Ledger
	ledgerLocks      map[string]*os.File
	ledgerOpenFailed map[string]time.Time
	commsPrompts     map[string]CommsSpoolEntry
	lastCommsPrune   time.Time
	lastImportPrune  map[string]time.Time // per profile

	// journalWriters holds the per-profile writer for the session event
	// journal, resolved once per profile for the daemon's lifetime and nil
	// when the [health] session_events kill switch is off. It is async so a
	// slow or wedged health volume can never stall status detection for every
	// profile. lastJournaled is the status|substate the journal last saw per
	// (profile, instance), seeded silently on the first pass so a daemon
	// recycle never replays the fleet. Both accessed only from the
	// single-threaded Run loop.
	journalWriters map[string]*health.AsyncWriter
	lastJournaled  map[string]map[string]string
	// substateRecorders persist, per profile, the substates the no-TUI
	// branch of syncProfile probed (#3220, session_substates). Run loop only.
	substateRecorders map[string]*SubstateRecorder

	// desktopWG tracks in-flight desktop notifications, which are dispatched
	// off the poll loop so a wedged notifier binary cannot stall session
	// monitoring. Flush (and so shutdown) joins it, bounded; tests wait on it.
	desktopWG sync.WaitGroup

	// recallBackfillMu guards recallBackfillStarted: the daemon/timer path's
	// one-time trigger for the background initial recall backfill
	// (docs/recall.md, issue #2329). Per-instance rather than a package
	// global so tests get a fresh trigger per daemon.
	recallBackfillMu      sync.Mutex
	recallBackfillStarted bool
	// Join the worker before tests replace its shared configuration.
	recallBackfillWG sync.WaitGroup

	// remoteTalkback schedules the incremental remote drains for remotes
	// with talkback_interval_secs (transition_daemon_remote.go). Lazily
	// created by the Run loop.
	remoteTalkback *remoteTalkbackScheduler

	// ASK-229: empty profiles the daemon has loaded once and whose store has
	// not changed since (transition_daemon_dormant.go). lastSyncEmpty is set
	// by syncProfile when the profile it just loaded has no sessions;
	// lastPassSynced counts the profiles the last SyncOnce fully synced.
	// Accessed only from the single-threaded Run loop.
	dormant        map[string]dormantProfile
	lastSyncEmpty  bool
	lastPassSynced int

	// confirmedClaudeLinks carries Instance.linkedClaudeSessionID across
	// per-pass LoadWithGroups reloads (issue #3414). Without it, every 1-2s
	// pass allocated fresh Instances with linkedClaudeSessionID == "" and
	// called confirmClaudeSessionLink -> UpsertSessionLink on every live
	// Claude session, driving ~4.5 SQLite commits/sec with fsync.
	// Accessed only from the single-threaded Run loop.
	confirmedClaudeLinks map[string]map[string]string

	// lastHeartbeatAt and lastHeartbeatPath rate-limit notify-daemon.heartbeat
	// rewrites to notifyHeartbeatWriteInterval while still stamping immediately
	// on first pass or if the target path changes/disappears (#3414).
	lastHeartbeatAt   time.Time
	lastHeartbeatPath string

	// prevProbes carries the last no-TUI pass's quiet (waiting/idle) probed
	// instances per (profile, id) along with their hook and pane snapshots
	// so carryOverDaemonProbeState can preserve quiet tmux
	// activity/background-work trackers across LoadWithGroups reloads without
	// carrying stale pane substates into new turns or hiding error/idle pane
	// changes. Timed-out and CAS-rejected probes are excluded; cleared on TUI
	// takeover or dormant profile release. Run loop only.
	prevProbes map[string]map[string]daemonPrevProbe

	// passTmuxRefreshedAt deduplicates the global tmux session/pane cache
	// refreshes across multiple active profiles within a single SyncOnce pass,
	// re-warming if elapsed time reaches daemonTmuxCacheRefreshWindow. Reset at
	// SyncOnce entry/exit; always zero on direct syncProfile calls.
	passTmuxRefreshedAt time.Time

	// passStatusUpdate shares one StatusUpdatePass (socket session listings,
	// UserConfig, process table) across profiles within a single SyncOnce pass.
	// Nil outside SyncOnce (direct syncProfile calls allocate a local pass).
	passStatusUpdate *StatusUpdatePass
}

func NewTransitionDaemon() *TransitionDaemon {
	return &TransitionDaemon{
		notifier:       NewTransitionNotifier(),
		deskNotifier:   desknotify.New(),
		storages:       map[string]*Storage{},
		lastStatus:     map[string]map[string]string{},
		initialized:    map[string]bool{},
		livePrior:      map[string]map[string]liveStatusPrior{},
		lastDone:       map[string]map[string]DoneSignal{},
		lastTurn:       map[string]map[string]string{},
		turnLiveCheck:  func(inst *Instance) bool { return inst.Exists() },
		lastDoneScan:   map[string]map[string]time.Time{},
		lastProbeStall: map[string]time.Time{},
		journalWriters: map[string]*health.AsyncWriter{},
		lastJournaled:  map[string]map[string]string{},

		substateRecorders: map[string]*SubstateRecorder{},

		lastDesktopNotify: map[string]string{},

		idleTimeouts:     map[string]*daemonIdleTimeouts{},
		idleTimeoutEvery: daemonIdleTimeoutTickEvery,
	}
}

func (d *TransitionDaemon) Run(ctx context.Context) error {
	d.readContext = ctx
	d.ensureHookWatcher()
	defer d.shutdown()

	// The daemon/timer path recall's initial backfill trigger asks for
	// (docs/recall.md, issue #2329), never the TUI's render loop and never
	// the Stop/SessionEnd hook. Checked once per iteration (cheap: a mutex
	// and a bool once started) so a config edit that turns recall or
	// backfill_on_enable on while this daemon is already running is picked
	// up without a restart. `notify-daemon --once` calls SyncOnce directly
	// and never reaches this loop, so a single diagnostic pass never starts
	// a background goroutine it has no way to let finish.
	d.maybeStartInitialRecallBackfill(ctx)

	// Prime baseline once, then run adaptive loop.
	interval := d.SyncOnce(ctx)
	d.tickRemoteTalkback(ctx)
	if interval <= 0 {
		interval = notifyPollSlow
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
			d.maybeStartInitialRecallBackfill(ctx)
			interval = d.SyncOnce(ctx)
			d.tickRemoteTalkback(ctx)
			if interval <= 0 {
				interval = notifyPollSlow
			}
		}
	}
}

// SyncOnce performs one full monitoring pass and returns the recommended delay
// until the next pass.
func (d *TransitionDaemon) SyncOnce(_ context.Context) time.Duration {
	profiles := profilesForTransitionDaemon()
	if len(profiles) == 0 {
		return notifyPollSlow
	}
	defer optiming.Start("daemon.pass")()

	// Stamp liveness BEFORE the work: the question a drain asks is "is a writer
	// alive", and a daemon wedged inside a probe should still look alive for one
	// staleness window rather than flipping to "absent" the moment it stalls.
	now := time.Now()
	d.maybeWriteNotifyHeartbeat(now)

	d.passStatus = map[string]*HookStatus{}
	d.passTmuxRefreshedAt = time.Time{}
	d.passStatusUpdate = &StatusUpdatePass{}
	defer func() {
		d.passStatus = nil
		d.passTmuxRefreshedAt = time.Time{}
		d.passStatusUpdate = nil
	}()
	// Issue #1214 replay reads the completions directory once per pass, not
	// once per profile (ASK-229: thousands of profiles).
	completions, _ := loadCompletionRecordsByProfile()
	rechecks := dormantRechecksPerPass
	synced := 0
	nextInterval := notifyPollSlow
	for _, profile := range profiles {
		// ASK-229: an empty profile whose store is unchanged since the
		// daemon last loaded it costs two stats, not a store open and a
		// registry load.
		if !d.skipDormantProfile(profile, now, &rechecks) {
			interval := d.syncProfile(profile)
			if interval < nextInterval {
				nextInterval = interval
			}
			synced++
			d.releaseEmptyProfileStore(profile, now)
		}
		// Issue #1214: replay any durable task-worker completion record whose
		// parent was down/busy when the worker exited. Restart-safe and
		// exactly-once via the record's Acked flag.
		d.replayUnackedCompletions(completions[profile])
	}
	d.pruneDormantProfiles(profiles)
	d.lastPassSynced = synced
	if synced == 0 {
		// syncProfile sweeps fresh-start tokens; with every profile dormant
		// only the orphan-age spend is left to do.
		d.sweepFreshStartTokens(nil, now)
	}

	d.maybeSweepInboxTTL()

	return nextInterval
}

// replayUnackedCompletions is ReplayUnackedCompletions over records already
// read (one profile's).
func (d *TransitionDaemon) replayUnackedCompletions(recs []CompletionRecord) {
	for _, rec := range recs {
		if rec.Acked || strings.TrimSpace(rec.Status) == "" {
			continue
		}
		committed, parked, reason := d.notifier.deliverCompletion(rec)
		if committed {
			_ = AckCompletion(rec.Profile, rec.ChildID)
			continue
		}
		// _unowned is a discovery copy, never an acknowledgement. Keep the
		// completion record replayable across daemon/parent restart, but do not
		// spend its dead-letter budget merely because the parent is absent.
		if parked {
			continue
		}
		// The child is gone from the registry: no retry can ever deliver this,
		// and a dead letter for it could never be acked (messaging audit P1-4).
		// The terminal drop already wrote the missed-log line; ack and move on.
		if reason == deadLetterReasonChildMissing {
			_ = AckCompletion(rec.Profile, rec.ChildID)
			continue
		}
		// Not committed: the parent is unresolvable (e.g. removed) or a
		// transient error. Count it against the bounded dead-letter budget so
		// an unresolvable completion is dead-lettered to a terminal state after
		// MaxUnresolvedAttempts polls instead of replaying ~1/sec forever
		// (issue #1225 — the dropped_no_target runaway). Acking after
		// dead-letter is safe: the record is durably parked, not lost.
		ev := TransitionNotificationEvent{
			ChildSessionID: rec.ChildID,
			ChildTitle:     rec.Title,
			Profile:        rec.Profile,
			Kind:           transitionKindFinished,
			DoneStatus:     rec.Status,
			DoneSummary:    rec.Summary,
			Timestamp:      time.Now(),
		}
		if d.notifier.deadLetterSink().RecordUnresolvable(ev) {
			_ = AckCompletion(rec.Profile, rec.ChildID)
		}
	}
}

// maybeSweepInboxTTL invokes SweepInboxByTTL when more than
// inboxTTLSweepInterval has elapsed since the last call. Issue #962
// variant: prevents inbox-file growth from children that never see a
// later transition (the cleanup-on-success path alone can't reach
// them).
func (d *TransitionDaemon) maybeSweepInboxTTL() {
	now := time.Now()
	if !d.lastInboxTTLSweep.IsZero() && now.Sub(d.lastInboxTTLSweep) < inboxTTLSweepInterval {
		return
	}
	d.lastInboxTTLSweep = now
	_, _ = SweepInboxByTTL(InboxTTL())
}

// maybeWriteNotifyHeartbeat stamps notify-daemon.heartbeat on the first pass,
// whenever the resolved path changes or disappears, or at most once per
// notifyHeartbeatWriteInterval (15s vs 90s staleness window, #3414).
func (d *TransitionDaemon) maybeWriteNotifyHeartbeat(now time.Time) {
	path, err := notifyHeartbeatPath()
	if err != nil {
		return
	}
	if path == d.lastHeartbeatPath && !d.lastHeartbeatAt.IsZero() {
		monoElapsed := now.Sub(d.lastHeartbeatAt)
		wallElapsed := now.Round(0).Sub(d.lastHeartbeatAt.Round(0))
		if monoElapsed >= 0 && monoElapsed < notifyHeartbeatWriteInterval &&
			wallElapsed >= 0 && wallElapsed < notifyHeartbeatWriteInterval {
			if _, statErr := os.Stat(path); statErr == nil {
				return
			}
		}
	}
	WriteNotifyHeartbeat()
	d.lastHeartbeatPath = path
	d.lastHeartbeatAt = now
}

// statusProbeBudget bounds a single instance's status refresh in the
// no-live-TUI sync path. The notify-daemon recurring-freeze bug: Run is a
// single-threaded poll loop, so a status probe that never returns — a wedged
// tmux pane, a stuck tmux server, a session whose query hangs, or lock
// contention on inst.mu behind an earlier hung probe — froze the entire
// delivery loop and muted every profile until launchctl kickstart. The
// underlying tmux subprocesses are individually context-bounded (CapturePane
// 3s, Exists 2s, IsPaneDead 2s, WaitDelay 2s); this budget is the loop-level
// backstop that keeps the daemon alive even if some future call site is added
// without its own timeout, or several probes pile up at once.
var statusProbeBudget = 6 * time.Second

// syncPassBudget bounds the cumulative time one no-live-TUI pass spends probing
// instance status. Past it the remaining instances keep their last-known status
// for this pass and are retried next pass, so a burst of simultaneously wedged
// tmux servers can't stretch a single pass without bound (worst case otherwise
// is instanceCount × statusProbeBudget).
var syncPassBudget = 30 * time.Second

// probeStallLogInterval rate-limits the per-(profile,instance) probe-stall
// breadcrumb so a permanently wedged instance doesn't flood the log.
const probeStallLogInterval = time.Minute

// liveStatusPrior is one pass's settled verdict for an instance, carried to
// the next pass so the flip debounce can confirm on a second sample.
type liveStatusPrior struct {
	status      Status
	flipPending bool
}

// statusProbeFunc is the signature of the swappable status-probe seam.
type statusProbeFunc = func(inst *Instance) error

// updateInstanceStatus is the swappable status-probe seam used by tests to
// inject a blocking or fake probe on the no-live-TUI sync path. A nil
// statusProbeFunc (the production default) routes through the active
// StatusUpdatePass.UpdateStatusOnly (sharing per-pass socket listings and
// config, and skipping metadata/transcript-prompt discovery that the daemon
// never persists). Held in an atomic.Value so reads remain race-free against
// tests that swap and restore it.
var updateInstanceStatus atomic.Value

func init() {
	updateInstanceStatus.Store(statusProbeFunc(nil))
}

// refreshInstanceStatusBounded runs the status probe for inst under
// statusProbeBudget. It returns timedOut=true when the probe didn't finish in
// time, in which case a detached goroutine is still inside UpdateStatus —
// possibly holding inst.mu — and the caller must NOT read lock-guarded instance
// state (it would block on that same lock and re-freeze the loop).
//
// Why a goroutine budget and not only the per-subprocess timeouts: the tmux
// execs already use exec.CommandContext, but UpdateStatus also takes inst.mu and
// can serialize behind a previous hung probe on the same instance, and not every
// reachable call site (e.g. a future helper) is guaranteed to carry its own
// deadline. We deliberately accept a possibly-leaked goroutine over a leaked
// lock: we never block the loop waiting on inst.mu, a still-hung instance simply
// times out again next pass instead of wedging the daemon, and the leak is
// bounded in practice because the subprocess context timeouts let the detached
// probe return within a few seconds.
func (d *TransitionDaemon) refreshInstanceStatusBounded(profile string, pass *StatusUpdatePass, inst *Instance) (timedOut bool) {
	if refreshStatusBoundedWithPass(pass, inst, statusProbeBudget) {
		d.logProbeStall(profile, inst.ID, "probe_budget")
		return true
	}
	return false
}

// refreshStatusBounded runs the status probe seam (hook-driven state first,
// pane fallback) for inst under budget. It reports timedOut=true when the probe
// did not finish in time; see refreshInstanceStatusBounded for why the caller
// must then not touch lock-guarded instance state. Shared by the daemon's sync
// pass and the wake-nudge idle gate (review round 2, P2-D).
func refreshStatusBounded(inst *Instance, budget time.Duration) (timedOut bool) {
	return refreshStatusBoundedWithPass(nil, inst, budget)
}

func refreshStatusBoundedWithPass(pass *StatusUpdatePass, inst *Instance, budget time.Duration) (timedOut bool) {
	run := updateInstanceStatus.Load().(statusProbeFunc)
	if run == nil {
		if pass != nil {
			run = pass.UpdateStatusOnly
		} else {
			run = func(inst *Instance) error { return inst.updateStatus(nil, false) }
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = run(inst)
	}()
	select {
	case <-done:
		return false
	case <-time.After(budget):
		return true
	}
}

type daemonProbeKey struct {
	activity    int64
	paneTitle   string
	paneCommand string
	hasHook     bool
	hook        HookStatus
}

type daemonPrevProbe struct {
	daemonProbeKey
	inst      *Instance
	status    Status
	checkedAt time.Time
}

// carryOverDaemonProbeState snapshots the inputs before probing. A pane that
// was active in the capture second cannot become safe just by aging between
// ticks. Only a quiet result from a completed, accepted probe is saved below.
func carryOverDaemonProbeState(prev daemonPrevProbe, inst *Instance, hs *HookStatus, now time.Time) (daemonPrevProbe, bool) {
	ts := inst.GetTmuxSession()
	if ts == nil || ts.SocketName != tmux.DefaultSocketName() {
		return daemonPrevProbe{}, false
	}
	act := ts.GetCachedWindowActivity()
	if act <= 0 || now.Sub(time.Unix(act, 0)) < daemonQuietPaneAge {
		return daemonPrevProbe{}, false
	}
	info, ok := tmux.GetCachedPaneInfo(ts.TmuxName())
	if !ok || info.Dead {
		return daemonPrevProbe{}, false
	}
	key := daemonProbeKey{activity: act, paneTitle: info.Title, paneCommand: info.CurrentCommand}
	if hs != nil {
		// Same-second hooks can differ only in receipt time or turn identity.
		key.hasHook, key.hook = true, *hs
	}
	probe := daemonPrevProbe{daemonProbeKey: key, inst: inst, checkedAt: now}
	if prev.inst != nil && (prev.status == StatusWaiting || prev.status == StatusIdle) &&
		prev.status == inst.GetStatusThreadSafe() && prev.daemonProbeKey == key &&
		now.Sub(prev.checkedAt) < daemonQuietMaxAge && sameReloadIdentity(prev.inst, inst) {
		// Keep checking liveness every tick. Never carry idle/error throttles
		// or let a cache hit extend the deadline for a fresh probe.
		ts.InheritQuietProbeState(prev.inst.GetTmuxSession())
		probe.checkedAt = prev.checkedAt
	}
	return probe, true
}

// logProbeStall appends a breadcrumb to notifier-probe-stalls.log when a status
// probe (or a whole pass) exceeds its budget, mirroring the notifier-missed.log
// diagnostic idiom so a future hang is visible and the daemon's self-recovery is
// auditable. Rate-limited per (profile|key) to probeStallLogInterval.
func (d *TransitionDaemon) logProbeStall(profile, instanceID, reason string) {
	dedupKey := profile + "|" + instanceID + "|" + reason
	now := time.Now()
	if d.lastProbeStall == nil {
		d.lastProbeStall = map[string]time.Time{}
	}
	if last, ok := d.lastProbeStall[dedupKey]; ok && now.Sub(last) < probeStallLogInterval {
		return
	}
	d.lastProbeStall[dedupKey] = now

	path := notifierProbeStallLogPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	budget := statusProbeBudget
	if reason == "pass_budget" {
		budget = syncPassBudget
	}
	entry := map[string]any{
		"ts":       now.Format(time.RFC3339Nano),
		"profile":  profile,
		"instance": instanceID,
		"reason":   reason,
		"budget":   budget.String(),
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return
	}
	if err := appendRotatingLogLine(path, line, transitionLogRotation); err != nil {
		commsLog.Debug("probe_stall_log_write_failed", slog.String("path", path), slog.String("error", err.Error()))
	}
}

func notifierProbeStallLogPath() string {
	path, err := logDataPath("notifier-probe-stalls.log")
	if err != nil {
		return tempAgentDeckPath("logs", "notifier-probe-stalls.log")
	}
	return path
}

func profilesForTransitionDaemon() []string {
	profiles, err := ListProfiles()
	if err != nil || len(profiles) == 0 {
		return nil
	}
	sort.Strings(profiles)
	return profiles
}

// syncProfile runs one status pass over a profile's instances and returns the
// interval until the next pass. Live-status priors are not seeded into
// persisted stopped or queued instances, so a stale sample cannot override
// those decisions (issue #2526).
func (d *TransitionDaemon) syncProfile(profile string) time.Duration {
	d.lastSyncEmpty = false
	storage := d.getStorage(profile)
	if storage == nil {
		return notifyPollSlow
	}

	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		return notifyPollSlow
	}
	d.lastSyncEmpty = len(instances) == 0
	if len(instances) > 0 && (d.passTmuxRefreshedAt.IsZero() || time.Since(d.passTmuxRefreshedAt) >= daemonTmuxCacheRefreshWindow) {
		// Issue #2770: warm the shared tmux caches once per pass, as the TUI
		// (backgroundStatusUpdate), web and CLI status paths do once per tick.
		// Without it every Exists() (hook rebind gate, turn liveness) and
		// IsPaneDead() (UpdateStatus) below missed the cache and spawned its
		// own has-session / list-panes: ~5 tmux processes per session per
		// pass. Exists() still trusts only a positive hit and confirms a miss
		// (or a session on another socket) with a direct probe.
		//
		// Issue #3657: one batched tmux client fills the session, window and
		// pane caches together (the TUI's #3419 path), not a list-windows -a
		// and a list-panes -a client of their own on every pass. Max age 0:
		// every pass lists tmux afresh, as before, so a session killed since
		// the previous pass is never answered from its listing.
		tmux.RefreshPollCaches(0)
		if d.passStatus != nil {
			d.passTmuxRefreshedAt = time.Now()
		}
	}

	byID := make(map[string]*Instance, len(instances))
	hookCandidates := make(map[string]hookTransitionCandidate, len(instances))
	hookStatuses := make(map[string]*HookStatus, len(instances))
	confirmedLinks := d.confirmedClaudeLinks[profile]
	for _, inst := range instances {
		byID[inst.ID] = inst
		if HookStatusTool(inst.Tool) {
			// A record from a Codex subagent or helper thread is not this
			// pane's turn edge: using it emitted running -> waiting every time
			// a spawned subagent finished (codexHookFromForeignThread).
			if hs := d.hookStatusForInstance(inst.ID); hs != nil && !inst.codexHookFromForeignThread(hs) {
				// Issue #1349: only let a hook status rebind the session id when
				// the instance is actually LIVE (running/waiting/idle with a real
				// tmux session). A stopped/removed session keeps a stale
				// SessionEnd hook file for up to 24h; without this gate the daemon
				// rebinds its session id every poll cycle from that stale record,
				// colliding two ids onto one session-id and corrupting routing
				// (wrong transcript, dropped completions, mis-delivered input).
				// Done-signal / transition-candidate handling stays unguarded so
				// terminal completions are still observed.
				if isLiveSessionStatus(inst.Status) && inst.Exists() {
					// Carry forward confirmed Claude session_links across
					// LoadWithGroups reloads so steady-state polls do not
					// re-upsert unchanged links on every tick (#3414).
					if prev := confirmedLinks[inst.ID]; prev != "" && inst.ClaudeSessionID == prev {
						inst.linkedClaudeSessionID = prev
					}
					inst.UpdateHookStatus(hs)
					if inst.linkedClaudeSessionID != "" {
						if d.confirmedClaudeLinks == nil {
							d.confirmedClaudeLinks = map[string]map[string]string{}
						}
						if d.confirmedClaudeLinks[profile] == nil {
							d.confirmedClaudeLinks[profile] = map[string]string{}
							confirmedLinks = d.confirmedClaudeLinks[profile]
						}
						confirmedLinks[inst.ID] = inst.linkedClaudeSessionID
					} else if confirmedLinks != nil {
						delete(confirmedLinks, inst.ID)
					}
				} else if hs.Status == HookStatusExited {
					// A dead row's clean exit that landed after its error
					// verdict (issue #3603): judged again on this pass, not
					// after the confirmed-ghost interval. No session-id
					// rebind (#1349).
					inst.ReopenErrorForLateCleanExit()
				}
				hookStatuses[inst.ID] = hs
				if candidate, ok := terminalHookTransitionCandidate(inst.Tool, hs); ok {
					hookCandidates[inst.ID] = candidate
				}
			}
		}
	}
	for id := range confirmedLinks {
		if _, ok := byID[id]; !ok {
			delete(confirmedLinks, id)
		}
	}

	db := storage.GetDB()
	tuiAlive := false
	if db != nil {
		if count, err := db.AliveInstanceCount(); err == nil && count > 0 {
			tuiAlive = true
		}
	}

	statuses := map[string]string{}
	// substates holds the cached substate of instances this pass probed
	// itself; anything else is unknown to the journal, never "none".
	substates := map[string]string{}
	if tuiAlive {
		// The TUI owns the verdicts while it is alive; a prior carried from an
		// earlier no-TUI pass would be hours old by the time the TUI exits.
		delete(d.livePrior, profile)
		delete(d.prevProbes, profile)
		// The TUI enforces idle timeouts too (#1143). Drop this daemon's pane
		// baselines so a TUI that closes later never leaves a stale one.
		delete(d.idleTimeouts, profile)
		if db != nil {
			if rows, err := db.ReadAllStatuses(); err == nil {
				for id, row := range rows {
					statuses[id] = normalizeStatusString(row.Status)
				}
			}
		}
		for _, inst := range instances {
			if _, ok := statuses[inst.ID]; !ok {
				statuses[inst.ID] = normalizeStatusString(string(inst.Status))
			}
		}
	} else {
		// No live TUI: the daemon is the only thing refreshing status, so it
		// must probe each instance via tmux itself. This loop is the freeze
		// surface — Run is single-threaded (SyncOnce → syncProfile →
		// UpdateStatus per instance), so any probe that blocks here mutes the
		// whole daemon for every profile until launchctl kickstart. Bound each
		// probe (statusProbeBudget) and the cumulative pass (syncPassBudget) so
		// one wedged tmux call — or a burst of them during a busy sprint — can't
		// wedge delivery. See refreshInstanceStatusBounded for the lock
		// reasoning.
		passStart := time.Now()
		passBudgetSpent := false
		statusPass := d.passStatusUpdate
		if statusPass == nil {
			statusPass = &StatusUpdatePass{}
		}
		prevProbes := d.prevProbes[profile]
		priors := d.livePrior[profile]
		nextPriors := make(map[string]liveStatusPrior, len(instances))
		nextProbes := make(map[string]daemonPrevProbe, len(instances))
		// probed holds the instances this pass sampled itself. A timed-out
		// probe may still hold its instance's lock, so it is left out.
		var probed []*Instance
		for _, inst := range instances {
			previousStatus := normalizeStatusString(string(inst.Status))
			if passBudgetSpent || time.Since(passStart) > syncPassBudget {
				if !passBudgetSpent {
					passBudgetSpent = true
					d.logProbeStall(profile, "", "pass_budget")
				}
				// Out of pass budget: keep last-known status for the remaining
				// instances and retry them next pass rather than stretching this
				// one without bound.
				statuses[inst.ID] = previousStatus
				continue
			}
			probe, cacheable := carryOverDaemonProbeState(prevProbes[inst.ID], inst, hookStatuses[inst.ID], time.Now())
			// Persisted stop and queue decisions supersede older live samples.
			// Keep them intact so UpdateStatus can distinguish an intentional
			// stop or capacity wait from a vanished pane, while detecting starts.
			if prior, ok := priors[inst.ID]; ok && inst.Status != StatusStopped && inst.Status != StatusQueued {
				inst.SeedLiveStatusPrior(prior.status, prior.flipPending)
			}
			if d.refreshInstanceStatusBounded(profile, statusPass, inst) {
				// Probe exceeded its per-instance budget. A detached goroutine is
				// still inside UpdateStatus and may hold inst.mu, so reading
				// GetStatusThreadSafe would block on that same lock — fall back to
				// the last-known status and keep the loop delivering.
				statuses[inst.ID] = previousStatus
				continue
			}
			prevObs, obsGen, wasObservedStop := inst.ConsumeObservedStop()
			status := normalizeStatusString(string(inst.GetStatusThreadSafe()))
			if db != nil && status != previousStatus {
				applied, err := db.WriteStatusIfCurrent(inst.ID, previousStatus, status, inst.Tool)
				if err != nil || !applied {
					// Another writer may have stopped the session while this
					// probe ran. Publish the committed verdict, not our stale
					// sample, and drop its debounce prior and substate.
					statuses[inst.ID] = previousStatus
					if err == nil {
						if rows, readErr := db.ReadAllStatuses(); readErr == nil {
							if row, ok := rows[inst.ID]; ok {
								statuses[inst.ID] = normalizeStatusString(row.Status)
							}
						}
					}
					inst.mu.Lock()
					inst.Status = Status(statuses[inst.ID])
					inst.mu.Unlock()
					continue
				}
				if status == string(StatusStopped) && wasObservedStop && prevObs != StatusStopped {
					inst.RecordObservedStop(obsGen)
				}
			}
			statuses[inst.ID] = status
			probed = append(probed, inst)
			substates[inst.ID] = string(inst.CachedSubstate())
			if st, pending, sampled := inst.LiveStatusPrior(); sampled {
				nextPriors[inst.ID] = liveStatusPrior{status: st, flipPending: pending}
			}
			if cacheable {
				probe.status = inst.GetStatusThreadSafe()
				if probe.status == StatusWaiting || probe.status == StatusIdle {
					nextProbes[inst.ID] = probe
				}
			}
		}
		d.livePrior[profile] = nextPriors
		if d.prevProbes == nil {
			d.prevProbes = map[string]map[string]daemonPrevProbe{}
		}
		d.prevProbes[profile] = nextProbes
		// Issue #3271: with no TUI, nothing else enforces idle timeouts.
		d.enforceIdleTimeouts(profile, storage, probed, statuses)
	}

	// Self-heal Stage 1 (observe-only): evaluate every instance through the
	// profile's observe engine, logging what it WOULD do and taking ZERO action.
	// Runs every poll (including the first) so the dwell/confirm clocks start
	// immediately. Reuses the instances/hookStatuses already loaded above — no
	// extra capture, no new goroutine (F3). Disabled-by-config → cheap no-op.
	d.runSelfHealObservePass(profile, instances, statuses, hookStatuses, db, time.Now().UTC())

	// Issue #2900: open a Codex run for every child seen running, before any
	// emission path of this pass can decide a turn end.
	d.observeCodexRuns(profile, byID, statuses, time.Now())

	// Issue #2481: a child seen running starts a new run, so the next observed
	// flip is a new turn unless a path journals one for it first.
	d.forgetJournaledTurnsOfRunning(profile, statuses)

	// A daemon PROCESS start (first pass for the profile) seeds the turn
	// baseline from the registry against the persisted last-notified state, so
	// a recycle does not republish every parked child. See seedTurnBaseline.
	if !d.initialized[profile] {
		d.seedTurnBaseline(profile, byID, statuses)
	}
	// Runs on EVERY pass, the first scan included — see the FIRST SCAN note on
	// recordTerminalTurns for why suppressing it would recreate the field bug.
	d.recordTerminalTurns(profile, byID, statuses, hookStatuses)
	// Comms Ledger: a second, independent store fed from the producers'
	// spool. Runs after the inbox path so nothing above changes.
	d.ingestCommsSpool(profile, byID)
	// Delivery canary ([comms] consumers): the ledger, not the inbox,
	// wakes and feeds the listed parents.
	d.deliverCommsLedger(profile, byID, statuses)
	d.journalStatusChanges(profile, byID, statuses, substates)
	d.recordSubstates(profile, db, byID, substates)
	if cfg, _ := LoadUserConfig(); cfg != nil && cfg.Macapp.TranscriptEvents {
		transcriptGrowth.publish(profile, instances)
	}

	if !d.initialized[profile] {
		// Cover fast transitions that completed before we observed a running snapshot.
		d.emitHookTransitionCandidates(profile, byID, nil, statuses, hookCandidates)
		d.emitDoneSignals(profile, byID, hookStatuses)
		d.lastStatus[profile] = copyStatusMap(statuses)
		d.initialized[profile] = true
		return choosePollInterval(statuses)
	}

	prev := d.lastStatus[profile]
	notifyEnabled := GetNotificationsSettings().GetTransitionEventsEnabled()
	for id, to := range statuses {
		d.clearDesktopEdgeIfRunning(profile, id, to)

		from := normalizeStatusString(prev[id])
		if !ShouldNotifyTransition(from, to) {
			continue
		}
		inst := byID[id]

		// Desktop notification runs BEFORE (and independently of) the
		// parent-routing gate below. That gate drops a session with no
		// ParentSessionID, which is exactly the top-level session whose
		// operator has no other out-of-TUI signal. Gating the two together
		// would reproduce the hole this exists to close.
		d.notifyDesktopTransition(profile, inst, from, to)

		if !notifyEnabled || !instanceAcceptsTransitionEvents(inst) {
			continue
		}
		// Issue #2469: every emission path goes through emitTurn, which
		// classifies the turn from the transcript and journals it once. A
		// pending (unflushed) turn is picked up by recordTerminalTurns on the
		// next poll, so skipping the edge here loses nothing.
		_, _ = d.emitTurnWith(profile, inst, byID, from, to, time.Now(), true, nil, hookStatuses[id])
	}
	// Issue #2806: an idle child whose process died; no turn, so not emitTurn.
	d.confirmIdleExits(profile, byID, prev, statuses, notifyEnabled, time.Now())
	d.emitHookTransitionCandidates(profile, byID, prev, statuses, hookCandidates)
	// Issue #2900: a Codex run that ended at the composer with no record from
	// the paths above gets exactly one now.
	d.emitCodexTurnFallbacks(profile, byID, statuses, notifyEnabled, time.Now())
	d.emitDoneSignals(profile, byID, hookStatuses)
	d.wakeForInfoDigests(profile, byID, statuses)

	// Last, after this pass's own sends and wakes: idle sessions on an
	// outdated Claude/Codex build restart onto the new one ([sessions]
	// auto_refresh_idle_builds, default on).
	d.runIdleBuildRefreshPass(profile, instances, statuses, substates)
	d.sweepRestartTokens(profile, byID, statuses, time.Now())
	d.sweepFreshStartTokens(byID, time.Now())

	d.lastStatus[profile] = copyStatusMap(statuses)
	return choosePollInterval(statuses)
}

// wakeForInfoDigests wakes an idle parent once when info records have waited
// past [inbox] info_digest_minutes (issue #2469, design principle 4). One
// non-consuming inbox read per parent per pass; parents are few.
func (d *TransitionDaemon) wakeForInfoDigests(profile string, byID map[string]*Instance, statuses map[string]string) {
	parents := map[string]bool{}
	for _, inst := range byID {
		if target := inst.reportTargetIDIn(byID); target != "" {
			parents[target] = true
		}
	}
	now := time.Now()
	for parentID := range parents {
		parent := byID[parentID]
		if parent == nil {
			continue
		}
		cfg := ResolveInboxConfigForInstance(parent)
		window := time.Duration(cfg.GetInfoDigestMinutes()) * time.Minute
		due, records, children := DigestDue(parentID, window, now)
		if !due {
			continue
		}
		if st := normalizeStatusString(statuses[parentID]); st != string(StatusIdle) && st != string(StatusWaiting) {
			continue
		}
		if d.notifier.fireDigestNudge(parent, profile, DigestNudgeMessage(records, children)) {
			markDigestWake(parentID, now)
			_ = BumpInboxStats(parentID, func(s *InboxStats) { s.WakeupsDigest++ })
		}
	}
}

// journalStatusChanges appends one status event per instance whose observed
// status or substate differs from what the journal last saw, on the pass that
// sees it. It reads only what this pass already observed: no tmux call, no
// pane read. The first pass for a profile seeds the baseline and writes
// nothing, so `from` is always a status this daemon observed.
//
// The write itself goes through the profile's AsyncWriter (see journalWriter),
// never straight to the journal: this runs on the daemon's only goroutine, the
// one every other profile's status detection also depends on, so a slow or
// wedged health volume must not be able to block it.
func (d *TransitionDaemon) journalStatusChanges(profile string, byID map[string]*Instance, statuses, substates map[string]string) {
	// The writer (a goroutine and a queue) is resolved on the first event,
	// so a profile with nothing to journal never starts one (ASK-229).
	seen, known := d.lastJournaled[profile]
	if !known {
		seen = map[string]string{}
		d.lastJournaled[profile] = seen
	}
	now := time.Now()
	for id, to := range statuses {
		substate := substates[id]
		key := to + "|" + substate
		previous, ok := seen[id]
		seen[id] = key
		if !known || !ok || previous == key {
			continue
		}
		from, fromSubstate, _ := strings.Cut(previous, "|")
		// Recall trigger (docs/recall.md): a running session that stopped
		// running just finished a turn; queue its transcript for the next
		// sweep. Handed to the recall notify worker like the journal write
		// goes to its async writer: resolving the transcript path walks
		// the recall roots, and nothing on this goroutine may.
		if from == "running" && to != "running" {
			RecallNotifyInstanceAsync(byID[id], "turn_end")
		}
		writer := d.journalWriter(profile)
		if writer == nil {
			continue
		}
		event := health.Event{TS: now, SessionID: id, Kind: health.KindStatus, From: from, To: to}
		detail := map[string]any{}
		if substate != "" {
			detail["substate"] = substate
		}
		if exitCode := byID[id].ExitCode(); exitCode != nil {
			detail["exit_code"] = *exitCode
		}
		if fromSubstate != "" {
			detail["substate_from"] = fromSubstate
		}
		if len(detail) > 0 {
			event.Detail = detail
		}
		writer.Append(event)
	}
	for id := range seen {
		if _, ok := statuses[id]; !ok {
			delete(seen, id)
			delete(d.orphansEmitted, id)
		}
	}
}

// recordSubstates persists the substates this pass probed itself (the no-TUI
// branch; while a TUI is alive it records its own) so `list --cached --json`
// can report them without a pane capture (#3220). It reuses the cached
// classification the probe just left; it never captures.
func (d *TransitionDaemon) recordSubstates(profile string, db *statedb.StateDB, byID map[string]*Instance, substates map[string]string) {
	if db == nil || len(substates) == 0 {
		return
	}
	rec := d.substateRecorders[profile]
	if rec == nil {
		if d.substateRecorders == nil {
			d.substateRecorders = map[string]*SubstateRecorder{}
		}
		rec = &SubstateRecorder{}
		d.substateRecorders[profile] = rec
	}
	now := time.Now()
	obs := make([]statedb.SubstateObservation, 0, len(substates))
	keep := make(map[string]struct{}, len(substates))
	for id := range substates {
		inst := byID[id]
		if inst == nil {
			continue
		}
		keep[id] = struct{}{}
		if o, ok := ObserveSubstate(inst, now); ok {
			obs = append(obs, o)
		}
	}
	rec.Retain(keep)
	_ = rec.Record(db, obs)
}

// journalWriter resolves the profile's async journal writer, creating it (and
// the journal behind it) on first use and caching the answer, nil included,
// for the daemon's lifetime. A nil writer means the session_events kill switch
// is off for this profile; Append and Stop on it are no-ops.
func (d *TransitionDaemon) journalWriter(profile string) *health.AsyncWriter {
	if writer, ok := d.journalWriters[profile]; ok {
		return writer
	}
	var writer *health.AsyncWriter
	// The kill switch yields a nil *Journal, which must be caught here: boxed
	// into a health.Appender it would no longer compare equal to nil.
	if journal := SessionEventJournal(profile); journal != nil {
		writer = health.NewAsyncWriter(journal, health.DefaultJournalQueueSize)
	}
	d.journalWriters[profile] = writer
	return writer
}

// turnBaseline returns the per-instance completed-turn map for profile,
// creating it on first use. Shared by seedTurnBaseline and recordTerminalTurns.
func (d *TransitionDaemon) turnBaseline(profile string) map[string]string {
	if d.lastTurn == nil {
		d.lastTurn = map[string]map[string]string{}
	}
	if d.lastTurn[profile] == nil {
		d.lastTurn[profile] = map[string]string{}
	}
	return d.lastTurn[profile]
}

// seedTurnBaseline runs once per profile, on the daemon's first pass, BEFORE
// recordTerminalTurns. It marks every child already parked at a recordable
// status as "seen" so the first pass publishes nothing for it — unless the
// persisted last-notified state (transition-notify-state.json) says the child
// was last notified at a DIFFERENT status or transcript signal, in which case
// the turn happened while the daemon was down and recordTerminalTurns notifies
// it once.
//
// Issue #2240 (field report, v1.16.5): the notify-daemon is recycled by its
// systemd unit (RuntimeMaxSec) and after every auto-update, and on every start
// it re-emitted a running→waiting record for EVERY parked child, however old.
// The consumed-turn ledger collapsed the records on drain, so the conductor saw
// "No pending events" — but the [INBOX] wake-nudge had already landed: one
// wasted turn per conductor per restart. The FIRST SCAN note on
// recordTerminalTurns leaned on that ledger to make the replay free; the nudge
// made it not free.
//
// Rules, per child at a recordable status:
//   - no persisted record (first-ever start, or a child never notified) → seed
//     silently. This is deliberately the same on a brand-new install: a fresh
//     daemon must not present every long-finished session as news.
//   - persisted record equals the current (status, signal) → already
//     notified, seed silently.
//   - persisted record differs → leave unseeded so recordTerminalTurns records
//     the turn that completed during the downtime, exactly once.
//
// A corrupt or unreadable state file loads as empty (logged by loadState), so
// it degrades to the first-ever-start case rather than a replay storm.
//
// Children that appear AFTER this pass are not seeded and are recorded on first
// sight, which is what keeps the field round-3 race (session launched and
// finished between two polls) covered. The residual hole is narrow and
// accepted: a child that had never been notified before and completed its
// first turn inside the daemon's own restart window is seeded, not notified.
func (d *TransitionDaemon) seedTurnBaseline(profile string, byID map[string]*Instance, statuses map[string]string) {
	seen := d.turnBaseline(profile)
	for id, to := range statuses {
		if !isRecordableTurnStatus(to) {
			continue
		}
		inst := byID[id]
		if inst == nil {
			continue
		}
		if _, known := seen[id]; known {
			continue
		}
		signal := d.turnSignal(inst)
		lastTo, lastHash, notified := d.notifier.lastNotifiedTurn(id)
		told := ""
		if signal == "" && strings.HasPrefix(lastHash, bootAttentionPrefix) {
			// The last wake told a quiet boot's attention; its turn signal
			// is still the empty one.
			told, lastHash = d.restoreAttentionClear(inst, lastHash), ""
		}
		if notified && (lastTo != to || lastHash != signal) &&
			!(attentionClass(lastTo) == attentionClass(to) && d.codexRunRecordCovers(inst, to)) {
			// Changed while down: recordTerminalTurns notifies it once. A
			// Codex record under a run signal never equals the hook signal
			// (issue #2900): it is seeded when the hook holds nothing newer.
			continue
		}
		key := to + "|" + signal
		if signal == "" {
			key += untokenedSpawnKeyPart(inst)
			// A quiet boot's menu or permission prompt (bootAttention) is
			// seeded as told only when the last wake carried it.
			attention := d.bootAttention(inst, to, nil, time.Now())
			if notified && told != "" && ((attention != "" && d.adoptToldAttention(id, attention, told)) ||
				(attention == "" && d.keepUnreadAttention(inst, told))) {
				key += "|" + told
			}
		}
		seen[id] = key
	}
}

// recordTerminalTurns records EVERY completed turn into the drainable ledgers,
// whether or not a completion sentinel was printed and whether or not the daemon
// happened to observe the session mid-`running`.
//
// Field failure (2026-08-20, Mac↔agentbox, reproduced on g14 with the same
// binary): a fresh claude session completed a turn, went to `waiting`, and
// NOTHING was written anywhere. Two independent causes, both closed here.
//
//  1. DETECTION. The snapshot loop fires only on an observed edge, and
//     ShouldNotifyTransition returns false when `from` is empty. A session first
//     seen already at `waiting` — any turn that finishes between two polls, which
//     is most short turns — therefore has no edge to fire on, and is then seeded
//     into lastStatus so it can never fire for that turn afterwards. The
//     compensating hook path (emitHookTransitionCandidates) covers exactly this
//     case but needs Claude Stop-hooks wired into ~/.claude/settings.json; on a
//     plain box none are, so hookStatuses is empty and it never runs.
//
//  2. RECORDING. WriteLedgerEntry was reachable ONLY from emitDoneSignals, which
//     returns immediately when len(hookStatuses) == 0 and otherwise requires a
//     ===AGENTDECK_DONE=== sentinel. Ordinary sessions — every interactive one —
//     wrote no ledger entry, ever.
//
// The turn key is status + the transcript signal rather than a status edge. The
// transcript is append-only and grows only on a real message, so the key is
// stable while a session sits parked and changes on a genuine new turn. That
// also catches waiting→running→waiting entirely between two polls, which no
// edge-based rule can see. A tool with no resolvable transcript yields an empty
// signal, so it records once per status change — the honest limit of what is
// observable without a transcript, and the reason a sentinel still helps.
//
// FIRST SCAN. This runs on the daemon's first pass too, deliberately. The
// 2026-08-20 field round 3 lost its turn to exactly that window: the daemon was
// started, a session was launched, and its turn finished before any pass had
// seen it running — a first-scan race. Seeding a silent baseline instead would
// suppress precisely the turns the field test proved are being lost. The cost of
// not seeding is re-publishing turns that are still parked when a daemon
// restarts, and that costs nothing in practice: the record carries the same
// transcript signal, so it produces an identical EventFingerprint and the inbox
// collapses it. Across a consumption boundary the #1225 turn_fingerprint ledger
// collapses the consumer effect instead. Both layers already existed; this
// leans on them rather than adding a third.
//
// This does NOT emit desktop notifications: the operator-facing alert stays on
// the observed-edge rule above, deliberately, so closing the ledger gap cannot
// change notification volume.
//
// Duplicates are not a concern by construction. A turn the snapshot loop already
// emitted produces an identical EventFingerprint here (same child, same
// from=running, same to, same transcript signal), so WriteInboxEventIfNew
// collapses the two — in the parent inbox and in the _unowned ledger alike.
// Ordinary terminal observations are deliberately NOT completion-ledger entries:
// only a sentinel asserts that a task finished. Mirroring a waiting transition
// into that ledger changes its kind to "finished" during export.
func (d *TransitionDaemon) recordTerminalTurns(
	profile string,
	byID map[string]*Instance,
	statuses map[string]string,
	hookStatuses map[string]*HookStatus,
) {
	notifyEnabled := GetNotificationsSettings().GetTransitionEventsEnabled()
	seen := d.turnBaseline(profile)

	for id, to := range statuses {
		var snap *HookStatus
		if pinst := byID[id]; pinst != nil && strings.EqualFold(strings.TrimSpace(pinst.Tool), "pi") {
			snap = d.statusSnapshot(id) // the one read of this candidate, orphan and verdict alike
			d.recordOrphanedPiRuns(profile, pinst, byID, snap, notifyEnabled)
		}
		if !isRecordableTurnStatus(to) {
			if notifyEnabled {
				d.rememberHeldSendFromPoll(byID[id], to)
			}
			continue
		}
		inst := byID[id]
		if inst == nil {
			continue
		}
		var signal string
		var pi *piTurnVerdict
		if strings.EqualFold(strings.TrimSpace(inst.Tool), "pi") {
			v := piVerdict(inst, snap, to, time.Now())
			if v.Awaiting {
				continue // an unsettled turn_end is a status edge, not an inbox turn
			}
			pi, signal = &v, v.Signal
		} else {
			signal = transitionEventOutputHash(inst)
		}
		key := to + "|" + signal
		if signal == "" && pi == nil {
			// A replacement spawn keeps the status and the empty signal of the
			// boot before it: the spawn is part of the key, so the key that
			// boot committed does not hide the replacement's first edge.
			key += untokenedSpawnKeyPart(inst)
			// A quiet boot keeps its status and its empty signal when a menu
			// opens or a permission hook fires; what asks for an answer is
			// part of the key, so the key the dropped boot committed does not
			// hide it.
			if attention := d.bootAttention(inst, to, hookStatuses[id], time.Now()); attention != "" {
				key += "|" + attention
			} else if s := d.bootPanes[id]; !s.clearAt.IsZero() {
				d.notifier.markAttentionClear(id, s.since, s.clearAt)
			}
		}
		previous, known := seen[id]
		if known && previous == key {
			continue
		}
		if known && strings.HasPrefix(previous, key+"|") {
			// The menu or prompt the parent was told about is gone: no news.
			seen[id] = key
			continue
		}
		// NOTE ON A SUPPRESSION THAT WAS TRIED AND REMOVED. A first observation
		// with no transcript signal looks like a launch rather than a completion
		// — a pane that has just come up sits at `idle` with nothing behind it,
		// and an early version skipped that case to avoid reporting a launch as a
		// finished turn. It was wrong: a tool that never writes a transcript at
		// all (a bash one-shot, field round 1) has an empty signal for its REAL
		// completion too, so the rule silenced exactly the sessions the field
		// test was trying to see. A spurious `idle` record is honest — the
		// session is idle — while a missed completion is the bug this exists to
		// fix. No transition is skipped here.
		_ = known

		// Liveness is checked only for a new candidate, so the tmux probe costs
		// nothing in steady state after an eligible turn has been recorded. A
		// registry row for a long-dead session sits at `error`
		// indefinitely; recording that as a completed turn published 34 stale
		// sessions on the first scan when this was first run against a real
		// profile, which is how the check came to be here.
		if d.turnLiveCheck != nil && !d.turnLiveCheck(inst) {
			continue
		}

		if !notifyEnabled || !instanceAcceptsTransitionEvents(inst) {
			continue
		}
		// FromStatus is stamped `running` rather than the observed previous
		// status, matching what emitHookTransitionCandidates already does for
		// turns too fast to observe: a turn that reached a terminal status ran,
		// whether or not any poll caught it doing so. It also makes the
		// fingerprint identical to the snapshot loop's for the same turn, which
		// is what lets the inbox collapse the pair.
		//
		// Issue #2469: emitTurn classifies and journals the turn. A pending
		// turn (assistant record not flushed yet) leaves the key uncommitted so
		// this exact observation retries next poll instead of being recorded
		// under the size signal and then again under the turn signal.
		var ok bool
		if pi != nil {
			_, ok = d.emitTurnWith(profile, inst, byID, string(StatusRunning), to, time.Now(), false, pi, hookStatuses[id])
		} else {
			_, ok = d.emitTurnWith(profile, inst, byID, string(StatusRunning), to, time.Now(), false, nil, hookStatuses[id])
		}
		if !ok {
			continue
		}
		// Commit the dedup key only after the observation is eligible. A registry
		// row can appear before its tmux session, and notification settings can be
		// enabled while a turn remains parked; neither temporary rejection may
		// permanently suppress that unchanged turn.
		seen[id] = key
	}

	// Instances that disappeared (stopped, removed) must not keep an entry, or a
	// long-lived daemon accumulates one per session ever seen.
	for id := range seen {
		if _, ok := statuses[id]; !ok {
			delete(seen, id)
			delete(d.bootPanes, id)
		}
	}
}

// recordOrphanedPiRuns emits each run a pi child's status file carries forward
// because newer runs overwrote it unsettled (hook-handler's carryOrphanedPiRuns),
// once, as a waiting turn under that run's own key, whatever the child is doing
// now. The notifier's persisted pi-run fingerprint is the durable dedupe; the
// per-instance set here only spares the following polls the work, and keeps just
// the runs the file still lists.
func (d *TransitionDaemon) recordOrphanedPiRuns(profile string, inst *Instance, byID map[string]*Instance, hs *HookStatus, notifyEnabled bool) {
	if hs == nil || hs.PiOrphanCount == 0 {
		delete(d.orphansEmitted, inst.ID)
		return
	}
	done := d.orphansEmitted[inst.ID]
	next := map[string]bool{}
	for _, o := range hs.PiOrphanRuns[:hs.PiOrphanCount] {
		if o.expired(time.Now()) {
			continue // its consumed key may be pruned: it must not come back
		}
		signal := piRunSignal(o.RunID)
		if done[signal] {
			next[signal] = true
			continue
		}
		if d.turnLiveCheck != nil && !d.turnLiveCheck(inst) {
			continue
		}
		if !notifyEnabled || !instanceAcceptsTransitionEvents(inst) {
			continue
		}
		at := time.Now()
		if o.TurnEndNS > 0 {
			at = time.Unix(0, o.TurnEndNS)
		}
		v := &piTurnVerdict{Signal: signal}
		if _, ok := d.emitTurnWith(profile, inst, byID, string(StatusRunning), string(StatusWaiting), at, false, v, nil); ok {
			next[signal] = true
		}
	}
	if d.orphansEmitted == nil {
		d.orphansEmitted = map[string]map[string]bool{}
	}
	d.orphansEmitted[inst.ID] = next
}

// emitDoneSignals turns a worker-printed completion sentinel (persisted into
// the hook status file by the Stop-hook handler, issue #1186) into a distinct
// "finished" event delivered to the parent. Per-task idempotency is enforced
// via d.lastDone: the same sentinel re-read across polls — or repeated on a
// later identical Stop — fires at most once. A genuinely new completion
// (different status/summary) fires again. Stale hook files (older than
// hookFreshWindow) are ignored so a daemon restart doesn't replay a long-dead
// completion. When the hook's own scan was inconclusive (transcript not
// flushed at Stop time), the hook file carries the transcript path instead of
// done fields and the daemon finishes the scan here — see doneSignalFor.
func (d *TransitionDaemon) emitDoneSignals(profile string, byID map[string]*Instance, hookStatuses map[string]*HookStatus) {
	if len(hookStatuses) == 0 {
		return
	}
	notifyEnabled := GetNotificationsSettings().GetTransitionEventsEnabled()
	for id, hs := range hookStatuses {
		if hs == nil {
			continue
		}
		sig, ok := d.doneSignalFor(profile, id, hs)
		if !ok && hs.DoneStatus == "" {
			sig, ok = byID[id].antigravityStopDone(profile, hs)
		}
		if !ok {
			continue
		}
		inst := byID[id]
		if inst == nil {
			continue
		}
		if !notifyEnabled || !instanceAcceptsTransitionEvents(inst) {
			d.recordSuppressedDone(profile, inst, sig, hs.UpdatedAt, notifyEnabled)
			continue
		}
		if prev, ok := d.lastDone[profile][id]; ok && prev == sig {
			continue // already emitted this exact completion (here or by emitTurn)
		}
		if d.suppressedDoneSeen(profile, id, sig, hs.UpdatedAt) {
			// This hook file's completion was recorded while delivery was
			// off; delivery is back on, but re-reading the same file is not a
			// new completion. Only this hook-file path holds it: a child with
			// a transcript gets the parked turn from emitTurn, as on main.
			// Not remembered in lastDone, so an identical completion on a
			// later Stop is delivered.
			continue
		}
		// Issue #2481: after a daemon restart (or for a tool without a
		// transcript) the durable ledger still recognises a repeat. This
		// path has no trigger, so it treats the turn as background; for a
		// child with a readable transcript emitTurn owns the decision (it
		// knows who started the turn), so a repeat here is held back without
		// being counted and emitTurn delivers or counts it.
		at := hs.UpdatedAt
		if at.IsZero() {
			at = time.Now()
		}
		_, emitTurnOwns := instanceTurnFacts(inst)
		if repeat, counted := checkDoneRepeat(id, profile, sig, "", true, !emitTurnOwns, at); repeat {
			if counted {
				_ = BumpInboxStats(statsParentForIn(inst, byID), func(s *InboxStats) { s.DoneRepeats++ })
			}
			d.rememberDone(profile, id, sig)
			continue
		}

		event := TransitionNotificationEvent{
			ChildSessionID: id,
			ChildTitle:     inst.Title,
			Profile:        profile,
			DoneStatus:     sig.Status,
			DoneSummary:    sig.Summary,
			Timestamp:      hs.UpdatedAt,
		}
		_ = d.notifier.NotifyFinished(event)
		d.rememberDone(profile, id, sig)

		// Record the completion to the non-destructive ledger so a parent can
		// query `session children` without consuming the delivery event.
		// Best-effort: a ledger failure must never block notification.
		_ = WriteLedgerEntry(CompletionLedgerEntry{
			ChildID:    id,
			Profile:    profile,
			Title:      inst.Title,
			Status:     sig.Status,
			Summary:    sig.Summary,
			FinishedAt: hs.UpdatedAt,
		})
	}
}

// recordSuppressedDone handles a completion whose delivery is switched off
// (the child's NoTransitionNotify, or [notifications] transition_events =
// false). Nothing goes to the parent, but the child did finish: the
// completion goes to the ledger `session children` reads, and the
// suppression is logged once so it can be told apart from a lost event.
// checkDoneRepeat is not consulted: it counts repeats of a delivered
// completion into the parent's stats, and nothing was delivered. The entry is
// marked Suppressed so checkDoneRepeat does not treat it as delivered either.
// One completion is one (signal, Stop edge): re-reads of the same hook file
// are skipped in-process and, after a daemon restart, against the ledger. It
// is remembered as handled only once the ledger write succeeds, so a failed
// write is retried on the next poll.
func (d *TransitionDaemon) recordSuppressedDone(profile string, inst *Instance, sig DoneSignal, at time.Time, notifyEnabled bool) {
	if d.suppressedDoneSeen(profile, inst.ID, sig, at) {
		return
	}
	// Muted while the hook file of a completion that was already delivered is
	// still fresh: that delivered entry stands. Its time is the delivery
	// (emitTurn) or this Stop edge (hook path), never before the edge; a
	// later identical Stop has a later edge and is recorded.
	if prev, ok := ReadLedgerEntry(inst.ID); ok && !prev.Suppressed && sameDelivered(prev, profile, sig) && !prev.FinishedAt.Before(at) {
		d.rememberSuppressedDone(profile, inst.ID, sig, at)
		return
	}
	reason := deadLetterReasonNoNotify
	if !notifyEnabled {
		reason = "transition_events_disabled"
	}
	if err := WriteLedgerEntry(CompletionLedgerEntry{
		ChildID:    inst.ID,
		Profile:    profile,
		Title:      inst.Title,
		Status:     sig.Status,
		Summary:    sig.Summary,
		FinishedAt: at,
		Suppressed: true,
	}); err != nil {
		commsLog.Warn("done_suppressed_ledger_write_failed", slog.String("child", inst.ID), slog.String("error", err.Error()))
		return
	}
	d.rememberSuppressedDone(profile, inst.ID, sig, at)
	commsLog.Info("done_suppressed",
		slog.String("child", inst.ID),
		slog.String("profile", profile),
		slog.String("reason", reason),
		slog.String("status", sig.Status))
}

// suppressedDone identifies one completion recorded while delivery was off.
type suppressedDone struct {
	sig DoneSignal
	at  time.Time
}

// suppressedDoneSeen reports whether sig at this Stop edge was already
// recorded while delivery was off: in this process, or, after a daemon
// restart, in the ledger (which it then remembers in-process).
func (d *TransitionDaemon) suppressedDoneSeen(profile, childID string, sig DoneSignal, at time.Time) bool {
	if prev, ok := d.lastSuppressedDone[profile][childID]; ok && prev.sig == sig && prev.at.Equal(at) {
		return true
	}
	if prev, ok := ReadLedgerEntry(childID); ok && prev.Suppressed && sameDelivered(prev, profile, sig) && prev.FinishedAt.Equal(at) {
		d.rememberSuppressedDone(profile, childID, sig, at)
		return true
	}
	return false
}

func (d *TransitionDaemon) rememberSuppressedDone(profile, childID string, sig DoneSignal, at time.Time) {
	if d.lastSuppressedDone == nil {
		d.lastSuppressedDone = map[string]map[string]suppressedDone{}
	}
	if d.lastSuppressedDone[profile] == nil {
		d.lastSuppressedDone[profile] = map[string]suppressedDone{}
	}
	d.lastSuppressedDone[profile][childID] = suppressedDone{sig: sig, at: at}
}

// doneSignalFor resolves a hook status into a completion sentinel, or reports
// none (ok=false). Two sources, in order:
//
//  1. Done fields persisted by the Stop hook's own scan — the common path.
//  2. A pending transcript rescan (issue #1186 flush race): Claude Code can
//     fire the Stop hook BEFORE appending the turn's final assistant record,
//     and the hook — synchronous since #1225, Claude blocks on its exit —
//     must not sleep waiting for the flush. The hook persists the validated
//     transcript path instead, and the daemon's poll loop is the retry: each
//     pass re-scans the tail until the record lands (typically the very next
//     poll) or the hook file ages out of hookFreshWindow.
//
// Both sources respect the #1214 completion-wrapper ownership gate and the
// freshness window exactly like the pre-existing done-fields path.
func (d *TransitionDaemon) doneSignalFor(profile, id string, hs *HookStatus) (DoneSignal, bool) {
	fresh := hs.UpdatedAt.IsZero() || time.Since(hs.UpdatedAt) <= hookFreshWindow

	if strings.TrimSpace(hs.DoneStatus) != "" {
		// Issue #1214: a task worker run one-shot under the completion wrapper
		// owns its own done signal via the kernel-exit path (cmd.Wait ->
		// durable record -> active wake). Stand down from poll-inference for it
		// — the freshness window + lastDone dedup that simulate exactly-once
		// over a polled file are exactly what the kernel exit replaces. The
		// claim record exists for the whole run, so this also wins the race
		// against the worker's own Stop hook. Interactive sessions (no record)
		// keep the path below unchanged.
		if CompletionRecordExists(profile, id) {
			return DoneSignal{}, false
		}
		if !fresh {
			return DoneSignal{}, false
		}
		return DoneSignal{
			Status:  strings.ToLower(strings.TrimSpace(hs.DoneStatus)),
			Summary: strings.TrimSpace(hs.DoneSummary),
		}, true
	}

	// Pending rescan path. Freshness uses a hard zero-check here (unlike the
	// done-fields path, which tolerates a zero UpdatedAt for legacy files):
	// the window is the only bound on the retry loop.
	if strings.TrimSpace(hs.TranscriptPath) == "" {
		return DoneSignal{}, false
	}
	if hs.UpdatedAt.IsZero() || !fresh {
		return DoneSignal{}, false
	}
	// Already reached a conclusive scan for this Stop edge — don't re-read
	// the transcript every poll for the rest of the freshness window. (Hook
	// timestamps have second granularity; two Stop edges inside the same
	// second could collide here, which degrades to the pre-#1186 waiting
	// transition — turns take seconds, so this is acceptable.)
	if resolved, ok := d.lastDoneScan[profile][id]; ok && !hs.UpdatedAt.After(resolved) {
		return DoneSignal{}, false
	}
	if CompletionRecordExists(profile, id) {
		return DoneSignal{}, false
	}
	cleanPath, ok := ValidateTranscriptPath(hs.TranscriptPath)
	if !ok {
		d.markDoneScanResolved(profile, id, hs.UpdatedAt)
		return DoneSignal{}, false
	}
	sig, found, pending := ScanTranscriptTailForDone(cleanPath)
	if pending {
		return DoneSignal{}, false // record still unflushed: retry next poll
	}
	d.markDoneScanResolved(profile, id, hs.UpdatedAt)
	return sig, found
}

func (d *TransitionDaemon) markDoneScanResolved(profile, id string, at time.Time) {
	if d.lastDoneScan[profile] == nil {
		d.lastDoneScan[profile] = map[string]time.Time{}
	}
	d.lastDoneScan[profile][id] = at
}

func (d *TransitionDaemon) getStorage(profile string) *Storage {
	if s, ok := d.storages[profile]; ok && s != nil {
		return s
	}
	s, err := NewStorageWithProfile(profile)
	if err != nil {
		return nil
	}
	d.storages[profile] = s
	return s
}

func (d *TransitionDaemon) ensureHookWatcher() {
	if d.hookWatcher != nil {
		return
	}
	watcher, err := NewStatusFileWatcher(nil)
	if err != nil {
		return
	}
	d.hookWatcher = watcher
	go watcher.Start()
}

func (d *TransitionDaemon) shutdown() {
	if d.hookWatcher != nil {
		d.hookWatcher.Stop()
	}
	// Flush any in-flight async dispatches before closing storage so their
	// logEvent/logMissed writes aren't lost when the process exits.
	d.Flush()
	// Stop and join the wake retry loops (they run past the counted legs).
	stopWakeRetries(wakeLegBound)
	d.closeCommsLedgers()
	for _, s := range d.storages {
		if s != nil {
			_ = s.Close()
		}
	}
}

// journalFlushTimeout bounds how long a clean shutdown waits for queued
// journal events to land. Short and fixed: a shutdown must not itself hang on
// the same wedged volume the async writer exists to protect against.
const journalFlushTimeout = 2 * time.Second

// Flush exposes the notifier's in-flight-dispatch wait, and drains every
// profile's journal writer, for callers of SyncOnce that need deterministic
// on-disk state before returning (e.g., the `agent-deck notify-daemon --once`
// CLI path, and shutdown above). Draining a journal writer also stops it for
// good, which suits every caller: they are the paths that exit right after.
func (d *TransitionDaemon) Flush() {
	if d.notifier != nil {
		d.notifier.Flush()
	}
	// Join the desktop alert goroutines (banner, sound, command hook), so
	// `notify-daemon --once` does not exit before its alerts are delivered.
	d.waitDesktopForShutdown()
	for _, w := range d.journalWriters {
		w.Stop(journalFlushTimeout)
	}
}

func choosePollInterval(statuses map[string]string) time.Duration {
	anyRunning := false
	anyWaiting := false
	for _, status := range statuses {
		s := normalizeStatusString(status)
		if s == string(StatusRunning) {
			anyRunning = true
			break
		}
		if s == string(StatusWaiting) {
			anyWaiting = true
		}
	}
	if anyRunning {
		return notifyPollFast
	}
	if anyWaiting {
		return notifyPollMedium
	}
	return notifyPollSlow
}

func normalizeStatusString(status string) string {
	return strings.ToLower(strings.TrimSpace(status))
}

func copyStatusMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// statusSnapshot reads an instance's hook status file once per SyncOnce and
// shares that snapshot with every consumer in the pass (the hook status lookup,
// recordTerminalTurns and emitTurn), so a file that changes mid-pass cannot give
// one candidate two different verdicts. Outside a pass it reads directly.
func (d *TransitionDaemon) statusSnapshot(instanceID string) *HookStatus {
	if d.passStatus == nil {
		return readHookStatusForPass(instanceID)
	}
	hs, ok := d.passStatus[instanceID]
	if !ok {
		hs = readHookStatusForPass(instanceID)
		d.passStatus[instanceID] = hs
	}
	return hs
}

// turnSignal is transitionEventOutputHash for a pass: a pi child's run key comes
// from the pass's one status snapshot, never a read of its own.
func (d *TransitionDaemon) turnSignal(inst *Instance) string {
	if strings.EqualFold(strings.TrimSpace(inst.Tool), "pi") {
		return piVerdict(inst, d.statusSnapshot(inst.ID), "", time.Now()).Signal
	}
	return transitionEventOutputHash(inst)
}

func (d *TransitionDaemon) hookStatusForInstance(instanceID string) *HookStatus {
	var best *HookStatus
	if d.hookWatcher != nil {
		if hs := d.hookWatcher.GetHookStatus(instanceID); hs != nil {
			best = hs
		}
	}
	if hs := d.statusSnapshot(instanceID); hs != nil {
		if best == nil || hs.UpdatedAt.After(best.UpdatedAt) {
			best = hs
		}
	}
	return best
}

// hookStatusFilePath resolves the on-disk status file for an instance.
// Sandboxed sessions bridge a PER-INSTANCE scoped subdir from the container, so
// their status lands at …/hooks/sandbox/<id>/<id>.json; non-sandbox sessions
// write the flat …/hooks/<id>.json. Prefer the scoped path when it exists, else
// fall back to flat. Robust to a missing sandbox subtree (Lstat just errors and
// we fall through to flat).
//
// We Lstat (not Stat) the scoped path so a container-planted SYMLINK at
// <id>.json is NOT preferred: Lstat reports the link itself, and the subsequent
// no-follow read (readStatusFileNoFollow) refuses to follow it. A symlinked
// scoped path therefore neither gets selected over the flat path nor gets read
// through, closing the exfiltration/DoS vector at the read site too.
func hookStatusFilePath(instanceID string) string {
	hooksDir := GetHooksDir()
	scoped := filepath.Join(hooksDir, "sandbox", instanceID, instanceID+".json")
	if info, err := os.Lstat(scoped); err == nil && info.Mode()&os.ModeSymlink == 0 {
		return scoped
	}
	return filepath.Join(hooksDir, instanceID+".json")
}

// HookTurnSeqSuffix names the file next to the hook file that holds the
// instance's turn_seq as a decimal (#3012). The hook handler writes it on each
// turn edge, and a 0 at the first SessionStart, under the status lock. It outlives <id>.json, which the TUI
// removes on every attach-return (ClearHookStatus); only the prune of a
// deleted session's artifacts removes it.
const HookTurnSeqSuffix = ".turnseq"

// readHookTurnSeq is the instance's turn_seq (#3012): the larger of the hook
// file's and <id>.turnseq's, 0 when neither has one. Unlike readHookStatusFile
// it does not check the launch generation: the count belongs to the instance,
// not to one process, so a token taken before a respawn reads the same counter
// the new process continues.
func readHookTurnSeq(instanceID string) uint64 {
	if strings.TrimSpace(instanceID) == "" {
		return 0
	}
	var seq uint64
	if data, err := readStatusFileNoFollow(hookStatusFilePath(instanceID)); err == nil {
		var raw struct {
			TurnSeq uint64 `json:"turn_seq"`
		}
		if json.Unmarshal(data, &raw) == nil {
			seq = raw.TurnSeq
		}
	}
	// A sandboxed handler writes it in the instance's scope, any other in
	// the flat dir; a scope can outlive its sandbox, so read both.
	hooksDir := GetHooksDir()
	for _, path := range []string{
		filepath.Join(hooksDir, instanceID+HookTurnSeqSuffix),
		filepath.Join(hooksDir, "sandbox", instanceID, instanceID+HookTurnSeqSuffix),
	} {
		if data, err := readStatusFileNoFollow(path); err == nil {
			if n, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64); err == nil {
				seq = max(seq, n)
			}
		}
	}
	return seq
}

// ReadHookStatusFile is the canonical reader of an instance's hook file:
// no-follow and size-bounded, with the launch-generation checks applied, so a
// record from another generation reads as none. For readers outside this
// package (the web overlay, issue #3603).
func ReadHookStatusFile(instanceID string) *HookStatus {
	return readHookStatusFile(instanceID)
}

// hookTurnSeqZero tells a turn_seq recorded as zero from the zero
// readHookTurnSeq also returns for a count that is missing or unreadable.
// readable is false when a file that holds the count cannot be read or parsed,
// or holds a count above zero. zero needs the 0 the handler writes to
// <id>.turnseq at SessionStart.
func hookTurnSeqZero(instanceID string) (zero, readable bool) {
	if data, err := readStatusFileNoFollow(hookStatusFilePath(instanceID)); err == nil {
		var raw struct {
			TurnSeq uint64 `json:"turn_seq"`
		}
		if json.Unmarshal(data, &raw) != nil || raw.TurnSeq != 0 {
			return false, false
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, false
	}
	hooksDir := GetHooksDir()
	for _, path := range []string{
		filepath.Join(hooksDir, instanceID+HookTurnSeqSuffix),
		filepath.Join(hooksDir, "sandbox", instanceID, instanceID+HookTurnSeqSuffix),
	} {
		data, err := readStatusFileNoFollow(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, false
		}
		if n, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64); err != nil || n != 0 {
			return false, false
		}
		zero = true
	}
	return zero, true
}

func readHookStatusFile(instanceID string) *HookStatus {
	if strings.TrimSpace(instanceID) == "" {
		return nil
	}
	// No-follow + size-bounded read for both the scoped (sandbox) and flat
	// (non-sandbox) paths: a container could symlink or oversize its <id>.json
	// to read a host file or OOM the shared notify-daemon that polls this.
	statusPath := hookStatusFilePath(instanceID)
	data, err := readStatusFileNoFollow(statusPath)
	if err != nil || len(data) == 0 {
		return nil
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
		CodexReplyFrom           string        `json:"codex_reply_from"`
		CodexReplyText           string        `json:"codex_reply_text"`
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
		TurnSeq                  uint64        `json:"turn_seq"`
		PriorWaitingNS           int64         `json:"prior_waiting_ns"`
		ExitDisposition          string        `json:"exit_disposition"`
		LaunchToken              string        `json:"launch_token"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}
	if strings.TrimSpace(raw.Status) == "" {
		return nil
	}
	if generation, authority := hookGenerationForInstance(instanceID); !hookGenerationRecordAccepted(raw.HookGeneration, generation, authority) {
		return nil
	}
	updatedAt := time.Now()
	if raw.Timestamp > 0 {
		updatedAt = time.Unix(raw.Timestamp, 0)
	}
	hookStatus := &HookStatus{
		Status:                   HookRecordStatus(raw.Status, raw.ExitDisposition),
		SessionID:                raw.SessionID,
		Event:                    raw.Event,
		UpdatedAt:                updatedAt,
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
		Sequence:                 raw.Sequence,
		LaunchToken:              raw.LaunchToken,
		PiSettleTurnID:           raw.PiSettleTurnID,
		PiSettleSessionID:        raw.PiSettleSessionID,
		PiSettledAt:              raw.PiSettledAt,
		Settles:                  raw.Settles,
		PiRunID:                  raw.PiRunID,
		PiOrphanRuns:             orphanArray(raw.PiOrphanRuns), PiOrphanCount: min(len(raw.PiOrphanRuns), PiOrphanRunsMax),
		ReceivedAt:     receivedAtFromNS(raw.ReceivedAtNS),
		PriorWaitingAt: receivedAtFromNS(raw.PriorWaitingNS),
		TurnSeq:        raw.TurnSeq,
	}
	// Only the host writer can vouch for a send. A sandbox controls its
	// own scoped hook file and must not choose another session to wake.
	if statusPath == filepath.Join(GetHooksDir(), instanceID+".json") {
		hookStatus.CodexReplyFrom, hookStatus.CodexReplyText = raw.CodexReplyFrom, raw.CodexReplyText
	}
	maskConsumedCodexCompletion(instanceID, hookStatus)
	return hookStatus
}

// rememberHeldSendFromPoll remembers the sender of a tagged send whose turn
// handed off to background work, seen from the poll rather than a Stop hook
// (issue #2473). A hook-less Claude session ([claude] hooks_enabled = false)
// never yields a hook candidate, and neither does a Stop the notify daemon
// missed while it was down; on both, the merged status stays running for the
// whole workflow, so the send turn is never recorded. Without this the task
// turn that settles the work would carry no sender and the sender would get
// no reply. rememberHeldSend is idempotent per turn and skips a turn the
// journal already holds, so the hook path and this one may both see the same
// held turn, and a send turn answered during a menu or a lapsed hold is not
// remembered again when the work resumes.
func (d *TransitionDaemon) rememberHeldSendFromPoll(inst *Instance, status string) {
	if inst == nil || normalizeStatusString(status) != string(StatusRunning) {
		return
	}
	if !instanceAcceptsTransitionEvents(inst) || !backgroundWorkHoldsTurn(inst) {
		return
	}
	if facts, ok := instanceTurnFacts(inst); ok {
		rememberHeldSend(inst.ID, facts)
	}
}

func (d *TransitionDaemon) emitHookTransitionCandidates(
	profile string,
	byID map[string]*Instance,
	prev map[string]string,
	current map[string]string,
	candidates map[string]hookTransitionCandidate,
) {
	if len(candidates) == 0 {
		return
	}
	notifyEnabled := GetNotificationsSettings().GetTransitionEventsEnabled()
	for id, candidate := range candidates {
		inst := byID[id]
		if !notifyEnabled || !instanceAcceptsTransitionEvents(inst) {
			continue
		}
		// Issue #1214: the completion wrapper owns a task worker's terminal
		// signal; suppress poll-inferred candidates for it. Interactive
		// sessions (no completion record) are unaffected.
		if CompletionRecordExists(profile, id) {
			continue
		}

		// Issue #2473: a Stop hook that ended the turn by handing off to
		// background work (a Workflow, background agents, shells, a Monitor)
		// is not a finished turn. The merged status keeps such a session
		// running; the hook file alone must not emit running -> waiting for
		// it. The real edge is emitted when the work reports back and the
		// session settles (snapshot path, trigger "task"). A permission
		// request or elicitation is never held: the child is blocked on
		// input while the work runs, and the parent must be told.
		if !hookEventBlocksTurn(candidate.Event) &&
			normalizeStatusString(current[id]) == string(StatusRunning) && backgroundWorkHoldsTurn(inst) {
			// The held turn may be the only one that names a tagged send's
			// sender; remember it so the turn that settles the work replies.
			if facts, ok := instanceTurnFacts(inst); ok {
				rememberHeldSend(inst.ID, facts)
			}
			continue
		}

		to := normalizeStatusString(candidate.ToStatus)
		// A live TUI heartbeat routes `current` through DB status rows. A TUI
		// that holds the heartbeat without refreshing its rows (orphaned tab,
		// or sessions created after it loaded its list) leaves rows frozen at
		// `running`, and letting that stale row override a FRESH terminal hook
		// status drops the child's completion entirely — no transition event,
		// no log line. The hook file is the child's own runtime asserting its
		// state; only defer to the row when the row itself is notify-terminal
		// (it may be MORE final, e.g. error). A non-terminal row never vetoes
		// a fresh terminal hook status.
		if curr := normalizeStatusString(current[id]); curr != "" && isNotifyTerminalStatus(curr) {
			to = curr
		}
		if !isNotifyTerminalStatus(to) {
			continue
		}

		fromSnapshot := ""
		if prev != nil {
			fromSnapshot = normalizeStatusString(prev[id])
		}
		// Snapshot transition path already handled this case.
		if ShouldNotifyTransition(fromSnapshot, normalizeStatusString(current[id])) {
			continue
		}

		// Desktop-notify here too, AFTER the veto above so the two emission
		// paths cannot double-fire for one transition. This path covers a
		// transition fast enough that no `running` snapshot was ever observed
		// (a short prompt answered between polls), which is the common case
		// for an interactive agent, so omitting it would miss most alerts.
		d.notifyDesktopTransition(profile, inst, string(StatusRunning), to)

		// The candidate's event goes along: the hook file it came from can
		// hold a later event by now (an async SessionStart over a
		// PermissionRequest), and the boot judges must still see it.
		captured := &HookStatus{Status: candidate.ToStatus, Event: candidate.Event, UpdatedAt: candidate.Timestamp, ReceivedAt: candidate.ReceivedAt}
		_, _ = d.emitTurnWith(profile, inst, byID, string(StatusRunning), to, candidate.Timestamp, false, nil, captured)
	}
}

// isRecordableTurnStatus is the set of statuses that mean "a turn finished":
// waiting, idle, error. Deliberately NARROWER than isNotifyTerminalStatus, which
// also includes `stopped` — a stopped session did not complete a turn, it was
// shut down, and recording that as a completion tells a conductor something
// untrue.
func isRecordableTurnStatus(status string) bool {
	s := normalizeStatusString(status)
	return s == string(StatusWaiting) || s == string(StatusIdle) || s == string(StatusError)
}

func isNotifyTerminalStatus(status string) bool {
	s := normalizeStatusString(status)
	return s == string(StatusWaiting) || s == string(StatusError) || s == string(StatusIdle) || s == string(StatusStopped)
}

func terminalHookTransitionCandidate(tool string, hs *HookStatus) (hookTransitionCandidate, bool) {
	if hs == nil || hs.UpdatedAt.IsZero() {
		return hookTransitionCandidate{}, false
	}
	if time.Since(hs.UpdatedAt) > hookFreshWindow {
		return hookTransitionCandidate{}, false
	}

	to := normalizeStatusString(hs.Status)
	if !isNotifyTerminalStatus(to) {
		return hookTransitionCandidate{}, false
	}

	event := strings.ToLower(strings.TrimSpace(hs.Event))
	toolKey := strings.ToLower(strings.TrimSpace(tool))
	if IsCodexCompatible(tool) {
		// Issue #2900: a custom tool wrapping Codex writes the same notify
		// hook file; keyed on the literal "codex" its turn ends never
		// produced a candidate.
		toolKey = "codex"
	} else if IsAntigravityCompatible(tool) {
		toolKey = "antigravity"
	}
	switch toolKey {
	case "claude", "antigravity":
		// SessionStart is intentionally excluded (initial prompt isn't task completion).
		if event == "stop" || event == "permissionrequest" || event == "notification" {
			return hookTransitionCandidate{ToStatus: to, Timestamp: hs.UpdatedAt, ReceivedAt: hs.ReceivedAt, Event: hs.Event}, true
		}
	case "codex":
		if isCodexTerminalHookEvent(event) {
			return hookTransitionCandidate{ToStatus: to, Timestamp: hs.UpdatedAt, Event: hs.Event}, true
		}
	case "cursor":
		// sessionStart is intentionally excluded (initial prompt isn't task completion).
		if event == "stop" {
			return hookTransitionCandidate{ToStatus: to, Timestamp: hs.UpdatedAt, Event: hs.Event}, true
		}
	case "hermes":
		if event == "post_llm_call" || event == "postllmcall" || event == "onsessionend" || event == "on_session_end" {
			return hookTransitionCandidate{ToStatus: to, Timestamp: hs.UpdatedAt, Event: hs.Event}, true
		}
	case "kimi":
		// SessionStart is intentionally excluded (initial prompt isn't task completion).
		if event == "stop" || event == "interrupt" || event == "permissionrequest" || event == "stopfailure" {
			return hookTransitionCandidate{ToStatus: to, Timestamp: hs.UpdatedAt, Event: hs.Event}, true
		}
	case "pi":
		// Issue #2665: pi's extension emits turn_end when a turn finishes.
		// Without this case a pi turn reached the parent only through the
		// snapshot edge, which needs a polled `running` status. A short turn
		// answered between two polls (the common case, and every turn after a
		// revive left the tracked status at error) never produced an event.
		// session_start is excluded like Claude's SessionStart.
		if event == "turn_end" || event == "turnend" {
			return hookTransitionCandidate{ToStatus: to, Timestamp: hs.UpdatedAt, Event: hs.Event}, true
		}
	}
	return hookTransitionCandidate{}, false
}

// isTerminalHookEvent reports whether a hook event name denotes session/thread
// termination (issue #1349). It mirrors the allowlist in
// cmd/agent-deck/hook_handler.go:isTerminalHookEvent (kept in the main package
// for the hook writer); this copy lets the session package refuse to bind a
// session id from a terminal payload. A SessionEnd record must never be a bind
// source — by the time it fires the session is gone, so its session_id is at
// best stale and at worst belongs to a different live session after id reuse.
func isTerminalHookEvent(event string) bool {
	norm := strings.ToLower(strings.TrimSpace(event))
	if norm == "" {
		return false
	}
	norm = strings.NewReplacer(".", "", "-", "", "_", "", "/", "", " ", "").Replace(norm)
	switch norm {
	case "sessionend", "sessionended", "sessionclose", "sessionclosed", "sessiondone", "sessionexit", "sessionexited",
		"onsessionfinalize", "sessionshutdown",
		"threadend", "threadended", "threadterminate", "threadterminated", "threadclose", "threadclosed",
		"threaddone", "threadexit", "threadexited":
		return true
	default:
		return false
	}
}

func isCodexTerminalHookEvent(event string) bool {
	e := strings.ToLower(strings.TrimSpace(event))
	if e == "" {
		return false
	}
	canon := strings.NewReplacer(".", "/", "-", "/", "_", "/").Replace(e)
	if !strings.Contains(canon, "turn") {
		return false
	}
	return strings.Contains(canon, "complete") ||
		strings.Contains(canon, "fail") ||
		strings.Contains(canon, "abort") ||
		strings.Contains(canon, "cancel")
}

// clearDesktopEdgeIfRunning drops a session's desktop edge record once it has
// moved on from the state the operator was alerted about, so its NEXT prompt
// notifies again. See releasesDesktopEdge for which statuses count.
//
// Without this the edge record set by notifyDesktop would persist for the life
// of the process and the FIRST prompt in a session would be the only one that
// ever alerted, which is a worse failure than the banner spam the edge record
// exists to prevent.
func (d *TransitionDaemon) clearDesktopEdgeIfRunning(profile, instanceID, toStatus string) {
	if d == nil || d.lastDesktopNotify == nil {
		return
	}
	if !releasesDesktopEdge(toStatus) {
		return
	}
	delete(d.lastDesktopNotify, profile+"|"+instanceID)
}

// releasesDesktopEdge reports whether a status means the session has moved on
// from whatever the operator was last alerted about, so its next prompt should
// alert again.
//
// Re-arming on running alone is not enough. The hook-candidate dispatch site
// exists precisely for turns too fast for a running snapshot to be observed, so
// the sequence waiting -> (answered, agent finishes fast) -> idle -> waiting can
// occur with the daemon never seeing running. Keyed on running only, the edge
// record stays pinned at "waiting" and the SECOND genuine prompt is suppressed:
// a silently dropped alert, which is the exact failure this feature exists to
// remove, and a worse outcome than the banner spam the edge prevents.
//
// idle and starting are therefore releases too: both mean "not currently
// asking the operator for anything". The attention statuses (waiting, error)
// are deliberately NOT releases, because holding the edge while a session sits
// in one of them is what stops per-poll spam.
func releasesDesktopEdge(status string) bool {
	switch normalizeStatusString(status) {
	case string(StatusRunning), string(StatusIdle), string(StatusStarting):
		return true
	default:
		return false
	}
}

// notifyDesktop raises an OS notification for a session that needs the
// operator. No-op unless [notifications] desktop is enabled, and best-effort
// after that: a status poll must never fail or stall because a notifier did.
func (d *TransitionDaemon) notifyDesktop(profile string, inst *Instance, toStatus string) {
	d.notifyDesktopTransition(profile, inst, "", toStatus)
}

// notifyDesktopTransition is notifyDesktop with the status the session left,
// which the [notifications] command hook receives as "from".
func (d *TransitionDaemon) notifyDesktopTransition(profile string, inst *Instance, fromStatus, toStatus string) {
	if d == nil || d.deskNotifier == nil || inst == nil {
		return
	}
	cfg := GetNotificationsSettings()
	if !cfg.GetDesktopEnabled() || (cfg.DesktopChildren != nil && !*cfg.DesktopChildren && inst.ParentSessionID != "") {
		return
	}
	// Narrower than the parent-routing status set: see desknotify.ShouldNotify.
	if !desknotify.ShouldNotify(toStatus) {
		return
	}
	// Honour the per-session opt-out the parent path already respects, so one
	// noisy session can be silenced without disabling notifications globally.
	if inst.NoTransitionNotify {
		return
	}
	// An archived session is one the operator filed away, so it never raises
	// a banner. Only this operator alert is gated: the parent-inbox path in
	// the poll loop still records the child's turn, because a conductor
	// archives a finished worker and still needs its completion record.
	if inst.IsArchived() {
		return
	}
	// Edge-trigger: notify once per entry into a status, not once per poll
	// while the session sits in it. Required because the hook-candidate call
	// site re-derives a candidate for the whole 45s hookFreshWindow. Keyed on
	// the status too, so waiting -> error still alerts.
	key := profile + "|" + inst.ID
	if d.lastDesktopNotify[key] == toStatus {
		return
	}
	if d.lastDesktopNotify == nil {
		d.lastDesktopNotify = map[string]string{}
	}
	d.lastDesktopNotify[key] = toStatus

	// Dispatch OFF the poll loop. Notify shells out to a notifier binary and
	// bounds itself at 3s, but that bound is per invocation and nothing wraps
	// this call: statusProbeBudget and syncPassBudget cover status probes, not
	// this. N sessions transitioning in one pass would otherwise serialize into
	// N x 3s of blocking in a single-threaded loop that has a documented freeze
	// history (see statusProbeBudget). Fire-and-forget is safe because the
	// result is already advisory: Notify never returns an error, and no caller
	// branches on whether a banner appeared. The edge record above is written
	// BEFORE the goroutine starts, so suppression does not depend on it.
	//
	// Everything below that can block (the skip_attached tmux query, the
	// sound player, the command hook, the transcript read for the hook's
	// message) runs inside that goroutine. The tmux query, notifier, player
	// and hook each have their own timeout; the message read is a plain file
	// read (or a bounded capture-pane for terminal tools).
	sound := cfg.SoundFor(toStatus)
	soundCommand := append([]string(nil), cfg.SoundCommand...)
	hookArgv := append([]string(nil), cfg.Command...)
	skipArgv := append([]string(nil), cfg.SkipCommand...)
	check := len(skipArgv) > 0 && skipArgv[0] != ""
	banner := cfg.Banner == nil || *cfg.Banner
	hints := desknotify.Hints{
		AppName:  strings.TrimSpace(cfg.AppName),
		Category: strings.TrimSpace(cfg.Category),
	}
	if banner && d.readContext != nil && len(cfg.ReadTerminal) > 0 && cfg.ReadTerminal[0] != "" {
		hints.Read = &desknotify.ReadAction{
			Terminal: append([]string(nil), cfg.ReadTerminal...), Profile: profile, ID: inst.ID,
			TerminalFailed: func() {
				sessionLog.Warn("desktop_read_terminal_start_failed", slog.String("setting", "notifications.read_terminal"))
			},
		}
	}
	if len(soundCommand) == 0 {
		// No player configured: the notifier carries the sound as a hint.
		// With a player, the hint is left out so it never plays twice.
		hints.Sound = sound
	}
	notif := desknotify.Notification{
		SessionTitle: inst.Title,
		Profile:      profile,
		ToStatus:     toStatus,
		Hints:        hints,
	}
	var event desknotify.Event
	if check || len(hookArgv) > 0 {
		event = desknotify.Event{
			ID:              inst.ID,
			Title:           inst.Title,
			Profile:         profile,
			From:            fromStatus,
			To:              toStatus,
			ParentSessionID: inst.ParentSessionID,
			Tool:            inst.Tool,
			Timestamp:       time.Now().UTC().Format(time.RFC3339),
		}
	}
	// Read the tmux handle here, on the poll loop, for the skip_attached
	// query and the event. (lastMessageForHook still reads the Instance in
	// the goroutine: see its comment.)
	tmuxSess := inst.GetTmuxSession()
	if tmuxSess != nil {
		event.TmuxSession = tmuxSess.Name
	}
	skipAttached := cfg.SkipAttached
	clientAttached := d.deskClientAttached
	if clientAttached == nil {
		clientAttached = func(*Instance) (bool, error) { return humanClientAttached(tmuxSess) }
	}
	playSound := d.deskPlaySound
	if playSound == nil {
		playSound = desknotify.PlaySound
	}
	runCommand := d.deskRunCommand
	if runCommand == nil {
		runCommand = desknotify.RunCommand
	}
	instanceID := inst.ID
	d.desktopWG.Add(1)
	go func() {
		defer d.desktopWG.Done()
		if skipAttached {
			attached, err := clientAttached(inst)
			if err != nil {
				// Fail open: a missed alert is the failure this feature
				// exists to remove, a duplicate one only an annoyance.
				sessionLog.Debug("desktop_notification_attached_check_failed",
					slog.String("instance_id", instanceID),
					slog.String("error", err.Error()))
			} else if attached {
				sessionLog.Debug("desktop_notification_skipped_attached",
					slog.String("instance_id", instanceID),
					slog.String("to_status", toStatus))
				return
			}
		}
		// Read once so both programs see exactly the same event. A failed
		// or timed-out check must not suppress a genuine request for input.
		var payload []byte
		if check || len(hookArgv) > 0 {
			event.Message = lastMessageForHook(inst)
			var err error
			payload, err = event.JSON()
			if err != nil {
				sessionLog.Warn("desktop_notification_command_payload_failed", slog.String("error", err.Error()))
			} else if check {
				if _, err := runCommand(skipArgv, payload); err == nil {
					return
				}
			}
		}
		if banner {
			notify := func(ctx context.Context) {
				if backend := d.deskNotifier.NotifyContext(ctx, notif); backend != "" {
					sessionLog.Debug("desktop_notification_sent", slog.String("instance_id", instanceID), slog.String("to_status", toStatus), slog.String("backend", backend))
				}
			}
			if hints.Read != nil {
				// Waiting for a click must not hold up the sound or command.
				d.desktopWG.Add(1)
				go func() { defer d.desktopWG.Done(); notify(d.readContext) }()
			} else {
				notify(context.Background())
			}
		}
		if len(soundCommand) > 0 && sound != "" {
			if err := playSound(soundCommand, sound); err != nil {
				sessionLog.Debug("desktop_notification_sound_failed",
					slog.String("instance_id", instanceID),
					slog.String("error", err.Error()))
			}
		}
		if len(hookArgv) > 0 && payload != nil {
			res, err := runCommand(hookArgv, payload)
			if err != nil {
				sessionLog.Warn("desktop_notification_command_failed",
					slog.String("instance_id", instanceID),
					slog.String("command", hookArgv[0]),
					slog.String("error", err.Error()),
					slog.String("stderr", res.Stderr))
				return
			}
			sessionLog.Debug("desktop_notification_command_ran",
				slog.String("instance_id", instanceID),
				slog.String("command", hookArgv[0]),
				slog.String("stdout", res.Stdout),
				slog.String("stderr", res.Stderr))
		}
	}()
}

// hookMessageMaxRunes caps the last-reply text sent to a command hook.
const hookMessageMaxRunes = 4000

// lastMessageForHook reads the session's last assistant reply for the command
// hook's "message" field, or "" when none can be read. Uses the read-only
// GetLastResponse (never the BestEffort variant, which rebinds session ids)
// and runs off the poll loop. That is safe because the daemon builds fresh
// Instances on every pass and nothing after notifyDesktopTransition writes the
// fields these readers use (the Claude reader also takes the session id under
// mu). Cut on a rune boundary.
func lastMessageForHook(inst *Instance) string {
	if inst == nil {
		return ""
	}
	resp, err := inst.GetLastResponse()
	if err != nil || resp == nil {
		return ""
	}
	msg := strings.TrimSpace(resp.Content)
	if utf8.RuneCountInString(msg) > hookMessageMaxRunes {
		msg = string([]rune(msg)[:hookMessageMaxRunes])
	}
	return msg
}

// humanClientAttached is the real skip_attached query: list-clients on the
// session's own tmux socket, counting only non-control-mode clients (a
// person's terminal). Never inferred from process names.
func humanClientAttached(ts *tmux.Session) (bool, error) {
	if ts == nil {
		return false, fmt.Errorf("session has no tmux session")
	}
	return ts.HumanClientAttached()
}

// desktopShutdownWait bounds how long a flush waits for in-flight desktop
// alerts. Each step of one alert is bounded (3s attached query, 3s notifier,
// 10s+2s sound player, 10s+2s hook), so this covers the worst case of all of
// them plus slack for the message read.
const desktopShutdownWait = 35 * time.Second

// waitDesktopForShutdown joins in-flight desktop alerts, up to
// desktopShutdownWait. Every child they run has its own timeout, so the
// goroutines end on their own soon after even if this gives up.
func (d *TransitionDaemon) waitDesktopForShutdown() {
	done := make(chan struct{})
	go func() {
		d.desktopWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(desktopShutdownWait):
		sessionLog.Warn("desktop_notification_shutdown_wait_timeout",
			slog.Duration("waited", desktopShutdownWait))
	}
}
