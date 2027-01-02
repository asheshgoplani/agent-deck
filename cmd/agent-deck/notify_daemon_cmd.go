package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/events"
	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// versionCheckInterval is how often the always-on daemon re-reads the on-disk
// binary version to decide whether it should recycle (issue #1214 STEP 1).
const versionCheckInterval = 60 * time.Second

// handleNotifyDaemon runs the always-on transition notifier daemon.
func handleNotifyDaemon(args []string) {
	fs := flag.NewFlagSet("notify-daemon", flag.ContinueOnError)
	once := fs.Bool("once", false, "Run one sync pass and exit")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck notify-daemon [--once]")
		fmt.Println()
		fmt.Println("Run status-driven transition notification daemon.")
		fmt.Println()
		fmt.Println("While it runs it also recovers queued sends: every 5 seconds it starts the")
		fmt.Println("delivery worker of each session that has a queued send and no worker (the")
		fmt.Println("sender ran in a sandbox, or a reboot or a kill took the worker away). --once")
		fmt.Println("does not. AGENTDECK_SEND_RECOVERY_INTERVAL sets another interval (a Go")
		fmt.Println("duration such as 2s).")
	}
	// notify-daemon takes no positional operands (only --once), so a bare
	// "help" can never collide with a legitimate data value; treat it the
	// same as --help/-h (issue #2025).
	if hooksHelpRequested(args) {
		fs.Usage()
		return
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	// handleNotifyDaemon is dispatched from main()'s early command switch and
	// returns before main() runs logging.Init, so without this the daemon's
	// globalLogger stays nil and every commsLog record — including
	// wake_nudge_send_failed / wake_nudge_dispatch_failed — goes to io.Discard.
	// That blind spot is exactly why the 2026-06-18 wake regression could not be
	// diagnosed from the logs. See initDaemonLogging.
	defer initDaemonLogging()()

	// One unconditional startup line so an operator can confirm the daemon is
	// alive AND that its logging pipeline works (the absence of which hid the
	// 2026-06-18 regression). Subsequent comms records share this CompNotif
	// stream in ~/.cache/agent-deck/debug.log.
	logging.ForComponent(logging.CompNotif).Info("notify_daemon_started",
		"once", *once,
		"version", Version,
		"debug", os.Getenv("AGENTDECK_DEBUG") != "",
	)

	// Review round 2 (P1-A/P1-B): the hook half of the spine must not stay
	// broken until an operator runs `hooks install`. Repair a dangling,
	// stale-version or marker-less install before the first sync pass.
	healClaudeHooksAtDaemonStart()

	daemon := session.NewTransitionDaemon()
	if *once {
		daemon.SyncOnce(context.Background())
		// Ensure async dispatches started during SyncOnce land on disk
		// before the process exits; otherwise logs/queue state written by
		// the watcher/sender goroutines would race with the CLI shutdown
		// and leave the operator staring at an empty log.
		daemon.Flush()
		return
	}

	defer startRuntimeHealth("", "notify-daemon")()

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	start := realNotifyDaemonStart()
	start.begin(ctx, cancel)

	err := daemon.Run(ctx)
	// Join the queued-send recovery before the process goes on to exit: end
	// its context and wait for the look it is in. The workers it started are
	// detached processes and stay.
	cancel()
	if !start.waitForRecovery(queuedSendRecoveryStopTimeout) {
		logging.ForComponent(logging.CompNotif).Warn("queued_send_recovery_stop_timed_out", slog.Duration("waited", queuedSendRecoveryStopTimeout))
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "notify-daemon error: %v\n", err)
		_ = events.CloseDefault()
		exitCLI(1)
	}
}

// queuedSendRecoveryInterval is how often the daemon looks for queued sends
// that no worker is delivering; AGENTDECK_SEND_RECOVERY_INTERVAL overrides it.
func queuedSendRecoveryInterval() time.Duration {
	return envDuration("AGENTDECK_SEND_RECOVERY_INTERVAL", 5*time.Second)
}

// queuedSendRestartBackoffMax caps the time between two workers the daemon
// starts for a target whose waiting sends do not change. A worker that exits
// without moving its record has a fault that waiting a few seconds does not
// clear, so the gap doubles from two looks (10 s) up to this.
const queuedSendRestartBackoffMax = 5 * time.Minute

// queuedSendRecoveryStopTimeout bounds how long the daemon waits, once its
// context has ended, for the recovery to finish the look it is in.
const queuedSendRecoveryStopTimeout = 5 * time.Second

// recoverQueuedSends starts a worker for every target that has a send waiting
// and none, in every profile, until ctx ends. A sender starts its target's
// worker itself, but a sender in a sandbox cannot (sendqueue.ErrWorkerConfined)
// and a reboot or a kill takes the worker away; without this such a send
// waited until somebody read its status.
func recoverQueuedSends(ctx context.Context, every time.Duration, spawn func(profile, sessionID string) error) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	// One scan per profile, kept between looks: it remembers the records
	// that can no longer wait and the targets it already asked a worker for.
	scans := map[string]*sendqueue.OrphanScan{}
	maxGap := int(queuedSendRestartBackoffMax / every)
	for {
		scans = restartOrphanedSendWorkers(ctx, scans, maxGap, spawn)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// restartOrphanedSendWorkers is one look. It returns the scans of the
// profiles that exist now, for the next look.
func restartOrphanedSendWorkers(ctx context.Context, scans map[string]*sendqueue.OrphanScan, maxGap int, spawn func(profile, sessionID string) error) map[string]*sendqueue.OrphanScan {
	profiles, err := session.ListProfiles()
	if err != nil {
		return scans
	}
	kept := make(map[string]*sendqueue.OrphanScan, len(profiles))
	for _, profile := range profiles {
		scan := scans[profile]
		if scan == nil {
			profileDir, err := session.GetProfileDir(profile)
			if err != nil {
				continue
			}
			scan = sendqueue.NewOrphanScan(sendqueue.Dir(profileDir))
		}
		kept[profile] = scan
		if ctx.Err() != nil {
			continue // the daemon is ending: start nothing more
		}
		for _, target := range scan.Due(time.Now(), maxGap) {
			if ctx.Err() != nil {
				break
			}
			if err := spawn(profile, target); err != nil {
				logging.ForComponent(logging.CompNotif).Warn("queued_send_worker_start_failed", "profile", profile, "target", target, "error", err.Error())
				continue
			}
			logging.ForComponent(logging.CompNotif).Info("queued_send_worker_started", "profile", profile, "target", target)
		}
	}
	return kept
}

// initDaemonLogging wires up structured file logging for the always-on daemon
// and returns a shutdown func for the caller to defer. Unlike the TUI/CLI, the
// daemon has no terminal to corrupt, so it always logs to the XDG cache
// debug.log at info level (bumped to debug under AGENTDECK_DEBUG) — capturing
// the Warn-level comms failures that previously vanished into io.Discard.
// lumberjack rotation (size/backup/age) bounds growth. On cache-dir failure it
// degrades to a no-op so the daemon still runs.
func initDaemonLogging() func() {
	cacheDir, err := ensureEffectiveCacheDir()
	if err != nil {
		return func() {}
	}
	level := "info"
	if os.Getenv("AGENTDECK_DEBUG") != "" {
		level = "debug"
	}
	logCfg := logging.Config{
		Debug:                 true, // daemon has no TUI to interfere with; always write
		LogDir:                cacheDir,
		Level:                 level,
		Format:                "json",
		MaxSizeMB:             10,
		MaxBackups:            5,
		MaxAgeDays:            10,
		Compress:              true,
		RingBufferSize:        10 * 1024 * 1024,
		AggregateIntervalSecs: 30,
	}
	// Honor the same user-config log overrides main() applies, so an operator
	// who tuned rotation/format in config.toml gets it for the daemon too.
	if userCfg, err := session.LoadUserConfig(); err == nil {
		ls := userCfg.Logs
		if os.Getenv("AGENTDECK_DEBUG") != "" && ls.DebugLevel != "" {
			logCfg.Level = ls.DebugLevel
		}
		if ls.DebugFormat != "" {
			logCfg.Format = ls.DebugFormat
		}
		if ls.DebugMaxMB > 0 {
			logCfg.MaxSizeMB = ls.DebugMaxMB
		}
		if ls.DebugBackups > 0 {
			logCfg.MaxBackups = ls.DebugBackups
		}
		if ls.DebugRetentionDays > 0 {
			logCfg.MaxAgeDays = ls.DebugRetentionDays
		}
		logCfg.Compress = ls.GetDebugCompress()
	}
	logging.Init(logCfg)
	session.LogStoreRootSelection()
	return logging.Shutdown
}

// watchBinaryVersion periodically compares the running binary's compiled-in
// version against the version of the binary currently on disk; on a mismatch it
// cancels the daemon context so it exits cleanly and the supervisor restarts it
// fresh. Recycling only on a definite mismatch (ShouldRecycleForVersion ignores
// empty/unknown versions) means a transient read failure never flaps the daemon.
func watchBinaryVersion(ctx context.Context, cancel context.CancelFunc) {
	watchBinaryVersionAt(ctx, cancel, os.Executable, versionCheckInterval)
}

// watchBinaryVersionAt is watchBinaryVersion with the executable lookup and
// interval as seams. The install path is resolved once, before the first
// tick: after an upgrade swaps the binary (rename to <path>.old, new file into
// <path>, remove .old), os.Executable on Linux reports the running inode as
// "<path>.old (deleted)", which cannot be run, so probing it would read
// "unknown" forever and the daemon would never recycle.
func watchBinaryVersionAt(ctx context.Context, cancel context.CancelFunc, executable func() (string, error), interval time.Duration) {
	exe, err := executable()
	if err != nil || exe == "" {
		return
	}
	exe = installedExePath(exe)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			onDisk := readOnDiskVersion(exe)
			if session.ShouldRecycleForVersion(Version, onDisk) {
				fmt.Fprintf(os.Stderr, "notify-daemon: binary upgraded (running %s, on-disk %s); recycling\n", Version, onDisk)
				cancel()
				return
			}
		}
	}
}

// installedExePath maps the path os.Executable reports for this process to
// the install path an upgrade writes: Linux appends " (deleted)" once the
// running file is unlinked, and the updater moves the running file to
// <path>.old before the new one takes its place. The ".old" suffix is only
// dropped when the install path exists, so an install that really ends in
// ".old" keeps its name.
func installedExePath(exe string) string {
	p := strings.TrimSuffix(exe, " (deleted)")
	if base, ok := strings.CutSuffix(p, ".old"); ok {
		if _, err := os.Stat(base); err == nil {
			return base
		}
	}
	return p
}

// readOnDiskVersion runs the binary at the install path with `version` and
// parses the semver token. After an in-place upgrade the path holds the new
// bytes while this process still runs the old inode, so this reads the NEW
// version. Returns "" on any failure (treated as "unknown" -> no recycle).
func readOnDiskVersion(exe string) string {
	// Bounded so a hung binary cannot stall the version watcher.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, installedExePath(exe), "version").Output() //nolint:gosec // G204: the path is this process's own install path (os.Executable), the argument is the fixed "version", no shell
	if err != nil {
		return ""
	}
	return parseAgentDeckVersion(string(out))
}

// parseAgentDeckVersion extracts the version token from a writeVersionOutput
// line, e.g. "Agent Deck v1.9.42 (update available: v1.9.43)" -> "1.9.42".
func parseAgentDeckVersion(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	const marker = "Agent Deck v"
	_, rest, ok := strings.Cut(s, marker)
	if !ok {
		return ""
	}
	end := len(rest)
	for i, r := range rest {
		if r == ' ' || r == '(' {
			end = i
			break
		}
	}
	return strings.TrimSpace(rest[:end])
}

// notifyDaemonStart is the background work the long-running daemon starts
// before its run loop. A seam so tests can drive the real start sequence
// with fakes and prove what it starts, and how often.
type notifyDaemonStart struct {
	watchVersion        func(ctx context.Context, cancel context.CancelFunc)
	headlessAutoInstall func(ctx context.Context)
	healUpdateTimer     func()
	// settlePending drops this service's own deferred launchd
	// re-registration once launchd has started it again (nil: skipped).
	settlePending func()
	// recoverQueuedSends starts, until ctx ends, the worker of every queued
	// send that has none (nil: skipped).
	recoverQueuedSends func(ctx context.Context)
	// recoveryDone is closed when recoverQueuedSends has returned: the handle
	// waitForRecovery joins it by.
	recoveryDone chan struct{}
}

func realNotifyDaemonStart() notifyDaemonStart {
	// Read here, once, not in the recovery goroutine: a test replaces the
	// hook and puts it back.
	startWorker := startSendWorker
	return notifyDaemonStart{
		watchVersion:        watchBinaryVersion,
		headlessAutoInstall: startHeadlessAutoInstall,
		healUpdateTimer: func() {
			healUpdateTimerAtDaemonStart(logging.ForComponent(logging.CompNotif))
		},
		settlePending: func() {
			settleOwnPendingAtDaemonStart(os.Getppid(), daemonStartedAt, logging.ForComponent(logging.CompNotif))
		},
		recoverQueuedSends: func(ctx context.Context) {
			// The daemon is no sender in a sandbox: it stays up, and so do the
			// workers it starts, whatever its $TMUX names (a tmux server that
			// is gone, or one outside its container). The workers inherit the
			// setting for the workers they start in turn.
			_ = os.Setenv(sendqueue.WorkerHereEnv, "1")
			recoverQueuedSends(ctx, queuedSendRecoveryInterval(), startWorker)
		},
		recoveryDone: make(chan struct{}),
	}
}

// waitForRecovery waits up to limit for the queued-send recovery that begin
// started to return, which it does once begin's context has ended and the
// look it was in is over. It reports false when the recovery still runs
// then. A start without a recovery has nothing to wait for.
func (s notifyDaemonStart) waitForRecovery(limit time.Duration) bool {
	if s.recoverQueuedSends == nil || s.recoveryDone == nil {
		return true
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-s.recoveryDone:
		return true
	case <-timer.C:
		return false
	}
}

// daemonStartedAt is when this process came up: a launchd deferral
// recorded before it is one launchd has since answered by starting the
// service again on the replaced binary.
var daemonStartedAt = time.Now()

// daemonSettlePending is update.SettleRespawnedService; a seam so tests
// never read the host's pending marker.
var daemonSettlePending = update.SettleRespawnedService

// settleOwnPendingAtDaemonStart clears the daemon's own deferred launchd
// re-registration once launchd has respawned it (2026-10-10: the notifier
// stayed "pending" after it was already running the new build, because
// every run inside it keeps the entry and the only run outside it, a TUI
// tick, was parked in an attach all night). Only the service's main
// process (parent launchd, pid 1) may settle: a child inheriting
// XPC_SERVICE_NAME proves nothing about the service's own start.
func settleOwnPendingAtDaemonStart(ppid int, startedAt time.Time, log *slog.Logger) {
	if ppid != 1 {
		return
	}
	if _, err := daemonSettlePending(update.RebootstrapOptions{Logger: log}, startedAt); err != nil {
		log.Warn("launchagent_pending_settle_failed", "error", err.Error())
	}
}

// begin starts the daemon's background work; it is called once per start.
func (s notifyDaemonStart) begin(ctx context.Context, cancel context.CancelFunc) {
	// STEP 1 (issue #1214): never run stale code. The transition-notifier unit
	// is Restart=always, so cleanly exiting on a binary upgrade guarantees the
	// supervisor brings the daemon back on the current binary — the 20-day
	// stale window becomes impossible. RuntimeMaxSec in the unit file is the
	// belt-and-suspenders backstop for environments without this watcher.
	go s.watchVersion(ctx, cancel)

	// A headless machine running only notify-daemon (no `web --no-tui`, no
	// open TUI) previously had nothing polling GitHub between runs of the
	// daily update timer: near-event-driven updates need every long-running
	// process to poll, not just the ones with a UI. Same installer, same
	// gates (auto_install, suppression, Homebrew) as `web --no-tui` uses.
	s.headlessAutoInstall(ctx)

	// The update timer heals the way the hooks do (#2472): once per daemon
	// start, off the start path, gated by [updates] manage_timer.
	go s.healUpdateTimer()

	if s.settlePending != nil {
		go s.settlePending()
	}

	// A sender in a sandbox cannot start its send worker, and a reboot or a
	// kill takes a worker away: the daemon is the one process that is always
	// there to start it. Whoever called begin joins it: end ctx, then
	// waitForRecovery.
	if s.recoverQueuedSends != nil {
		go func() {
			if s.recoveryDone != nil {
				defer close(s.recoveryDone)
			}
			s.recoverQueuedSends(ctx)
		}()
	}
}

// daemonEnsureUpdateTimer is the daemon's timer heal; a seam so tests never
// touch the host's launchd or systemd.
var daemonEnsureUpdateTimer = session.AutoEnsureUpdateTimer

// healUpdateTimerAtDaemonStart installs or heals this host's update timer
// once (a missing, inactive or legacy timer; see update.EnsureTimer) and
// logs one line with the outcome. Best-effort: the daemon runs regardless.
func healUpdateTimerAtDaemonStart(log *slog.Logger) update.TimerEnsureResult {
	res, err := daemonEnsureUpdateTimer(log)
	switch {
	case err != nil:
		log.Warn("update_timer_heal_failed", "action", res.Action, "error", err.Error())
	case res.Changed():
		log.Info("update_timer_healed", "action", res.Action, "kind", res.Status.Kind, "line", res.Line())
	default:
		log.Info("update_timer_heal_skipped", "action", res.Action, "reason", res.Reason)
	}
	return res
}

// healClaudeHooksAtDaemonStart runs session.HealClaudeHooks for the daemon's
// Claude config dir when hooks are enabled. Best-effort: a failure is logged
// and the daemon still runs.
func healClaudeHooksAtDaemonStart() {
	cfg, _ := session.LoadUserConfig()
	if cfg != nil && !cfg.Claude.GetHooksEnabled() {
		return
	}
	configDir := getClaudeConfigDirForHooks()
	res, err := session.HealClaudeHooks(configDir, Version)
	log := logging.ForComponent(logging.CompNotif)
	// The accounts usage feed exists by construction: every configured slot's
	// statusLine is wrapped with the ingester here too, so a remote whose
	// binary was just updated starts feeding without an operator visit.
	for _, r := range session.HealUsageFeeds(cfg) {
		switch {
		case r.Err != nil:
			log.Warn("claude_usage_feed_heal_failed", "slot", r.Slot, "error", r.Err.Error())
		case r.Changed:
			log.Info("claude_usage_feed_wired", "slot", r.Slot, "command", r.Feed.Command)
		}
		for _, warning := range r.Feed.Warnings {
			log.Warn("claude_usage_feed_warning", "slot", r.Slot, "warning", warning)
		}
	}
	switch {
	case err != nil:
		log.Warn("claude_hooks_heal_failed", "config_dir", configDir, "error", err.Error())
	case res.Healed:
		log.Info("claude_hooks_healed", "config_dir", configDir, "reasons", strings.Join(res.Reasons, "; "))
	case res.Skipped != "":
		// An unpinnable dev build, or a hook binary newer than this one:
		// reported, never written (review round 3, finding 2).
		log.Info("claude_hooks_heal_skipped", "config_dir", configDir, "reason", res.Skipped)
	}
}
