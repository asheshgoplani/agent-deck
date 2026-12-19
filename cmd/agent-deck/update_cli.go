package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/procowner"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/telemetry"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// Exit codes of `agent-deck update --unattended`.
const (
	exitUpdateOK       = 0
	exitUpdateFailed   = 1
	exitUpdateHomebrew = 2 // brew is never run unattended; the command is printed
)

var updateCLILog = logging.ForComponent(logging.CompUpdate)

// updateTrigger resolves who started this run, for the audit trail only:
// the --trigger flag wins, then AGENTDECK_UPDATE_TRIGGER (set by the timer
// units), then "manual".
func updateTrigger(flagValue string) string {
	if v := strings.TrimSpace(flagValue); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv(update.TriggerEnv)); v != "" {
		return v
	}
	return "manual"
}

// recordUpdateAttempt runs install and records its outcome as one opt-in
// update event (plus the update error on failure), so every install path
// reports the same way. Telemetry is a no-op without consent, and it records
// only with a person at a terminal (telemetry's canRecord): unattended runs
// from the timer or a remote nudge have no TTY and so still record nothing.
// Every attempt also appends one line to auto-update.log naming source (the
// unattended trigger, or the manual path), so a swapped binary always says
// which path replaced it, whatever the telemetry consent.
//
// install gets this attempt's own recorder, to pass to
// update.PerformVerifiedUpdate. When the install renamed a new binary into
// place, the line is stamped with that flip time and ends with the
// installed path (even if a later step failed: the binary was still
// replaced). The recorder is per attempt, so an install made by anything
// else, concurrent or not, is never reported as this attempt's.
func recordUpdateAttempt(from, to string, kind telemetry.UpdateKind, source string, install func(rec *update.FlipRecorder) error) error {
	rec := &update.FlipRecorder{}
	err := install(rec)
	flip, flipped := rec.Flip()
	now, binPath := time.Now(), ""
	if flipped {
		now, binPath = flip.At, flip.Path
	}
	appendInstallLogLineWithPath(now, from, to, source, binPath, err)
	if err != nil {
		telemetry.UpdateAttempted(from, to, kind, telemetry.UpdateError, false)
		telemetry.ErrorOccurred(telemetry.AreaUpdate, telemetry.KindOther, "")
		return err
	}
	telemetry.UpdateAttempted(from, to, kind, telemetry.UpdateOK, false)
	return nil
}

// installLogPath is where appendInstallLogLineWithPath writes: auto-update.log in
// the agent-deck log dir, the file the launchd timer's output already goes
// to. A seam so tests never write the host's log.
var installLogPath = func() (string, error) {
	dir, err := agentpaths.EffectiveDataPath("logs", "logs")
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, update.TimerLogFileName), nil
}

// appendInstallLogLineWithPath appends one line per install attempt, e.g.
// "2026-10-19T00:27:35+02:00 install 1.16.29 -> 1.16.30 ok source=web pid=1 ppid=2".
// Best effort: a log that cannot be written never fails the install. It also
// names binPath, the path the new binary was installed at, when it is set:
// "... ppid=2 path=/Users/me/.local/bin/agent-deck" (quoted when it holds
// spaces, so it stays one field).
func appendInstallLogLineWithPath(now time.Time, from, to, source, binPath string, installErr error) {
	path, err := installLogPath()
	if err != nil || path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	outcome := "ok"
	if installErr != nil {
		outcome = "failed: " + strings.Join(strings.Fields(installErr.Error()), " ")
	}
	line := fmt.Sprintf("%s install %s -> %s %s source=%s pid=%d ppid=%d", now.Format(time.RFC3339), from, to, outcome, source, os.Getpid(), os.Getppid())
	if svc := os.Getenv("XPC_SERVICE_NAME"); svc != "" && svc != "0" {
		line += " service=" + svc
	}
	if binPath != "" {
		if strings.ContainsAny(binPath, " \t\n\r\"") {
			binPath = strconv.Quote(binPath)
		}
		line += " path=" + binPath
	}
	if err := writeInstallLogLine(path, line); err != nil {
		// Strip line breaks from the logged values (go/log-injection).
		updateCLILog.Warn("install_log_write_failed",
			slog.String("path", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(path), "\n", ""), "\r", "")),
			slog.String("err", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(err.Error()), "\n", ""), "\r", "")))
	}
}

// writeInstallLogLine appends line to the log at path and reports a failed
// write or close: on a full or failing disk the close is where a lost line
// shows up.
func writeInstallLogLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := fmt.Fprintln(f, line)
	return errors.Join(werr, f.Close())
}

// updateKindForTrigger maps an unattended run's trigger to its telemetry
// update kind: the timer, the TUI's auto install, or a controller's nudge.
func updateKindForTrigger(trigger string) telemetry.UpdateKind {
	switch trigger {
	case "timer":
		return telemetry.UpdateTimer
	case "tui":
		return telemetry.UpdateAuto
	case "nudge", "nudge-fallback":
		return telemetry.UpdateRemoteSweep
	}
	return telemetry.UpdateManual
}

// updateCheckJSON is the --check --json document.
type updateCheckJSON struct {
	Current           string             `json:"current"`
	Latest            string             `json:"latest"`
	Available         bool               `json:"available"`
	Publishing        string             `json:"publishing,omitempty"`
	AutoInstall       bool               `json:"auto_install"`
	AutoRestart       bool               `json:"auto_restart"`
	AutoUpdateRemotes bool               `json:"auto_update_remotes"`
	Timer             update.TimerStatus `json:"timer"`
	// OnDisk is the version of the binary at this executable's path (what
	// a TUI restarts into); RunningTUIs lists every TUI with a heartbeat,
	// outdated when it runs something older than OnDisk, with the reason
	// it has not restarted. Empty when no TUI reports.
	OnDisk      string             `json:"on_disk,omitempty"`
	RunningTUIs []update.TUIReport `json:"running_tuis"`
	// PendingLaunchAgents lists the launch agents no run has managed to
	// re-register yet (deferred by a run inside them, or booted out and
	// never accepted back), with the attempts so far. Empty when none.
	PendingLaunchAgents []update.PendingAgent `json:"pending_launch_agents"`
	// RemoteNudges is each configured remote's latest auto_update_remotes
	// nudge outcome (#2472); omitted when this host never nudged.
	RemoteNudges []session.RemoteNudgeRecord `json:"remote_nudges,omitempty"`
	// ShadowedBy lists the older agent-deck copies earlier on PATH than
	// this executable: shells run those instead. Empty when PATH is clean.
	ShadowedBy []update.ShadowCopy `json:"shadowed_by"`
}

func buildUpdateCheckJSON(info *update.UpdateInfo, settings session.UpdateSettings, timer update.TimerStatus, onDisk string, tuis []update.TUIReport, pending []update.PendingAgent, nudges ...session.RemoteNudgeRecord) updateCheckJSON {
	if tuis == nil {
		tuis = []update.TUIReport{}
	}
	if pending == nil {
		pending = []update.PendingAgent{}
	}
	return updateCheckJSON{
		Current:             info.CurrentVersion,
		Latest:              info.LatestVersion,
		Available:           info.Available,
		Publishing:          info.PublishingVersion,
		AutoInstall:         settings.GetAutoInstall(),
		AutoRestart:         settings.GetAutoRestart(),
		AutoUpdateRemotes:   settings.GetAutoUpdateRemotes(),
		Timer:               timer,
		OnDisk:              onDisk,
		RunningTUIs:         tuis,
		PendingLaunchAgents: pending,
		RemoteNudges:        nudges,
		ShadowedBy:          []update.ShadowCopy{},
	}
}

// runningTUIReports reads the TUI heartbeats in the cache dir and reports
// them against onDisk. Any failure yields an empty list: the check must
// never fail because of a heartbeat file.
func runningTUIReports(onDisk string) []update.TUIReport {
	dir, err := ensureEffectiveCacheDir()
	if err != nil {
		return nil
	}
	hbs, err := update.ListTUIHeartbeats(dir, procowner.Alive)
	if err != nil {
		return nil
	}
	return update.ReportTUIs(hbs, onDisk, time.Now())
}

// onDiskVersion probes the binary at this executable's path: after an
// in-place install the file is newer than the running process.
func onDiskVersion() string {
	exe, err := os.Executable()
	if err != nil {
		return Version
	}
	v, err := update.ProbeBinaryVersion(exe)
	if err != nil || v == "" {
		return Version
	}
	return v
}

func printUpdateCheckJSON(w io.Writer, doc updateCheckJSON) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(doc)
}

// unattendedDeps are the collaborators of the unattended flow, split out so
// the decision tree is testable without GitHub, the binary or launchctl.
type unattendedDeps struct {
	version     string
	trigger     string
	autoInstall bool
	// off is why automatic update work is turned off ([updates]
	// check_enabled = false), or "". When set the run does nothing at all:
	// no timer heal, no check, no install, no remote sweep.
	off     string
	lockDir string
	out     io.Writer
	// log is the run's logger (update.log + debug log, tagged with the
	// run's identity); nil falls back to the debug log tagged with trigger.
	log *slog.Logger

	check          func() (*update.UpdateInfo, error)
	detectHomebrew func() (execPath, upgradeCmd string, managed bool, err error)
	preflight      func() error
	install        func(latest string, rec *update.FlipRecorder) error
	updateBridge   func() error
	hygiene        func() error
	// drainPending re-registers launch agents an earlier run left pending
	// (update.DrainPendingRebootstrap: deferred because it ran inside
	// them, or booted out and never accepted back); it runs whenever the
	// run does not install, since an install's own hygiene covers every
	// agent anyway.
	drainPending func() error
	// ensureTimer installs or heals this host's update timer (#2472:
	// install on first unattended use, migrate a legacy unit). It runs
	// first, whatever the run then finds, and never changes the exit code.
	// With automatic updates off it still runs, and then only points a
	// timer that reads another, updates-on config.toml at this one.
	ensureTimer func() (update.TimerEnsureResult, error)
	// sweepRemotes pushes the new version to older remotes when
	// [updates] auto_update_remotes is on (#2166); it never prompts and
	// its failures are per-remote, never this run's.
	sweepRemotes func(latest string)
	// whatsNew prints the "What's new" block for (from, to] after a
	// successful install (ASK-205); nil skips it. It never fails the run.
	whatsNew func(from, to string)
}

// runUnattendedUpdate is `agent-deck update --unattended`: no prompts, no
// changelog, no stdin. Returns the process exit code. Every branch logs with
// the trigger so the debug log shows what a timer or TUI run did.
func runUnattendedUpdate(d unattendedDeps) int {
	log := d.log
	if log == nil {
		log = unattendedLogger(d.trigger)
	}
	if d.off != "" {
		fmt.Fprintf(d.out, "Automatic updates are off (%s); nothing checked or installed (run `agent-deck update` to update by hand)\n", d.off)
		log.Info("unattended_skipped", slog.String("reason", d.off))
		// The timer heal still runs: with updates off it checks and
		// installs nothing and only points a timer that reads another,
		// updates-on config.toml at this one. On macOS a run inside the
		// timer's own launchd job leaves the plist as it is (it would
		// unload itself); the next run outside the job rewrites it.
		ensureTimerForUnattendedRun(d, log)
		return exitUpdateOK
	}
	log.Info("unattended_update_start", slog.String("current", d.version))

	ensureTimerForUnattendedRun(d, log)

	info, err := d.check()
	if err != nil {
		fmt.Fprintf(d.out, "Update check failed: %v\n", err)
		log.Error("unattended_check_failed", slog.String("err", err.Error()))
		return exitUpdateFailed
	}
	// Whatever stops the install, the pending launch agents are retried:
	// a launch agent left unloaded must not wait for the next release.
	drain := func() int {
		if d.drainPending == nil {
			return exitUpdateOK
		}
		if err := d.drainPending(); err != nil {
			fmt.Fprintf(d.out, "Launch agent still not re-registered: %v\n", err)
			log.Error("unattended_pending_drain_failed", slog.String("err", err.Error()))
			return exitUpdateFailed
		}
		return exitUpdateOK
	}
	if info.PublishingVersion != "" {
		fmt.Fprintf(d.out, "v%s is still publishing (no binary for this platform yet); nothing installed\n", info.PublishingVersion)
		log.Info("unattended_skipped", slog.String("reason", "publishing"), slog.String("publishing", info.PublishingVersion))
		return drain()
	}
	if !info.Available {
		fmt.Fprintf(d.out, "v%s is current; nothing to do\n", d.version)
		log.Info("unattended_skipped", slog.String("reason", "current"))
		// A run that finds nothing to install locally still sweeps: a
		// remote sweep killed mid-transfer (2026-09-20: the launch-agent
		// bootout of #2340) leaves remotes behind a controller that is
		// already current, and the "current" skip must not silently strand
		// them there until the next release. sweepRemotesUnattended defers
		// to any sweep already running rather than racing it.
		if d.sweepRemotes != nil {
			d.sweepRemotes(d.version)
		}
		return drain()
	}
	if !d.autoInstall {
		fmt.Fprintf(d.out, "v%s available but auto_install is off in config.toml, nothing installed (run `agent-deck update` to install by hand)\n", info.LatestVersion)
		log.Info("unattended_skipped", slog.String("reason", "auto_install_off"), slog.String("latest", info.LatestVersion))
		return drain()
	}

	execPath, upgradeCmd, managed, err := d.detectHomebrew()
	if err == nil && managed {
		fmt.Fprintf(d.out, "Homebrew-managed install at %s; brew is never run unattended. Run: brew update && %s\n", execPath, upgradeCmd)
		log.Info("unattended_skipped", slog.String("reason", "homebrew"), slog.String("path", execPath))
		return exitUpdateHomebrew
	}

	release, busy, err := update.AcquireUpdateLock(d.lockDir, update.UpdateLockStaleAfter)
	if err != nil {
		fmt.Fprintf(d.out, "Cannot take update lock: %v\n", err)
		log.Error("unattended_lock_failed", slog.String("err", err.Error()))
		return exitUpdateFailed
	}
	if busy {
		fmt.Fprintln(d.out, "Another agent-deck update is already running; nothing to do")
		log.Info("unattended_skipped", slog.String("reason", "lock_busy"))
		return exitUpdateOK
	}
	defer release()

	if err := d.preflight(); err != nil {
		fmt.Fprintf(d.out, "Refusing to install v%s: post-install launchd hygiene cannot run (%v)\n", info.LatestVersion, err)
		log.Error("unattended_preflight_failed", slog.String("err", err.Error()))
		return exitUpdateFailed
	}

	log.Info("unattended_install_start", slog.String("latest", info.LatestVersion))
	if err := recordUpdateAttempt(d.version, info.LatestVersion, updateKindForTrigger(d.trigger), d.trigger, func(rec *update.FlipRecorder) error {
		return d.install(info.LatestVersion, rec)
	}); err != nil {
		fmt.Fprintf(d.out, "Error installing v%s: %v\n", info.LatestVersion, err)
		log.Error("unattended_install_failed", slog.String("err", err.Error()))
		return exitUpdateFailed
	}
	log.Info("unattended_install_done", slog.String("installed", info.LatestVersion))

	if err := d.updateBridge(); err != nil {
		fmt.Fprintf(d.out, "Warning: failed to update bridge.py: %v\n", err)
		log.Warn("unattended_bridge_failed", slog.String("err", err.Error()))
	}

	if err := d.hygiene(); err != nil {
		fmt.Fprintf(d.out, "Installed v%s but %v\n", info.LatestVersion, err)
		log.Error("unattended_hygiene_failed", slog.String("err", err.Error()))
		return exitUpdateFailed
	}

	fmt.Fprintf(d.out, "✓ Updated to v%s (unattended); running agent-deck processes restart themselves\n", info.LatestVersion)
	log.Info("unattended_update_done", slog.String("installed", info.LatestVersion))
	if d.whatsNew != nil {
		d.whatsNew(d.version, info.LatestVersion)
	}
	// No PATH shadow scan here: the timer and a controller's nudge run
	// with their own PATH (systemd's or launchd's default, an ssh
	// command's), not the user's shell PATH, so a scan would report
	// against the wrong PATH. update --check and doctor run it.

	if d.sweepRemotes != nil {
		d.sweepRemotes(info.LatestVersion)
	}
	return exitUpdateOK
}

// ensureTimerForUnattendedRun runs d.ensureTimer, when set, and reports
// the outcome; it never changes the run's exit code.
func ensureTimerForUnattendedRun(d unattendedDeps, log *slog.Logger) {
	if d.ensureTimer == nil {
		return
	}
	res, err := d.ensureTimer()
	switch {
	case err != nil:
		fmt.Fprintf(d.out, "Warning: %s failed: %v\n", res.Line(), err)
		log.Warn("unattended_timer_ensure_failed", slog.String("action", res.Action), slog.String("err", err.Error()))
	case res.Changed():
		fmt.Fprintln(d.out, res.Line())
		log.Info("unattended_timer_ensured", slog.String("action", res.Action), slog.String("kind", res.Status.Kind))
	default:
		log.Info("unattended_timer_unchanged", slog.String("action", res.Action), slog.String("reason", res.Reason))
	}
}

// unattendedLogger tags every line of an unattended run with its trigger.
func unattendedLogger(trigger string) *slog.Logger {
	return updateCLILog.With(slog.String("trigger", trigger), slog.String("mode", "unattended"))
}

// checkForTrigger is the update check a run with trigger makes. A
// controller's nudge ("nudge") runs detached on this host (nohup, see
// session.SSHRunner.NudgeCheckNow) right after a release is published, so a
// failed check there (the shared anonymous GitHub budget spent, a network
// blip) schedules a retry after the rate-limit reset or a backoff
// (update.CheckWithRetry) rather than leaving this host on the old version
// until its next scheduled check. Every other trigger checks once: the
// timer, the TUI and the daemon's installer run it in the foreground or
// under a timeout, and each has its own next tick.
func checkForTrigger(trigger string, check func() (*update.UpdateInfo, error), opts update.RetryOptions) func() (*update.UpdateInfo, error) {
	if trigger != "nudge" {
		return check
	}
	return func() (*update.UpdateInfo, error) {
		info, _, err := update.CheckWithRetry(context.Background(), check, opts)
		return info, err
	}
}

// realUnattendedDeps wires runUnattendedUpdate to GitHub, the binary and
// launchd. The returned func closes the audit log (update.log) after the
// run.
func realUnattendedDeps(trigger string) (unattendedDeps, func()) {
	lockDir, err := ensureEffectiveCacheDir()
	if err != nil {
		lockDir = os.TempDir()
	}
	// Every line of the run goes to update.log too, so the audit trail
	// survives the shared debug.log being rotated by another process.
	log, closeLog, auditErr := update.OpenAuditLog(lockDir, logging.Logger(), update.NewAuditIdentity(trigger, Version))
	if auditErr != nil {
		log.Warn("unattended_audit_log_unavailable", slog.String("err", auditErr.Error()))
	}
	return unattendedDeps{
		version:     Version,
		trigger:     trigger,
		autoInstall: session.GetUpdateSettings().GetAutoInstall(),
		off:         session.AutomaticUpdatesOff(),
		lockDir:     lockDir,
		out:         os.Stdout,
		log:         log,
		check: checkForTrigger(trigger, func() (*update.UpdateInfo, error) {
			return update.CheckForUpdate(Version, true)
		}, update.RetryOptions{Log: log}),
		detectHomebrew: update.DetectHomebrewManagedInstall,
		preflight: func() error {
			return update.PreflightLaunchctl(update.RebootstrapOptions{Logger: log})
		},
		install: func(latest string, rec *update.FlipRecorder) error {
			release, err := update.FetchReleaseByTag(latest)
			if err != nil {
				return fmt.Errorf("failed to fetch release info: %w", err)
			}
			return update.PerformVerifiedUpdate(release, runtime.GOOS, runtime.GOARCH, rec)
		},
		updateBridge: update.UpdateBridgePy,
		hygiene:      func() error { return rebootstrapLaunchAgentsAfterInstall(log) },
		drainPending: func() error { return drainPendingLaunchAgents(log) },
		ensureTimer:  func() (update.TimerEnsureResult, error) { return session.AutoEnsureUpdateTimer(log) },
		sweepRemotes: remoteFollowUpForTrigger(trigger, log),
		// Printed for the log only: the version stays unseen so the TUI
		// shows the What's new dialog when it restarts on the new binary.
		whatsNew: func(from, to string) { printWhatsNewAfterUpdate(context.Background(), os.Stdout, from, to, false) },
	}, closeLog
}

// remoteFollowUpForTrigger returns the unattendedDeps.sweepRemotes hook for
// this run's trigger, or nil to skip it entirely. A run whose own trigger is
// "nudge" or "nudge-fallback" — i.e. this process is itself answering
// another controller's nudge — never follows up with its own remotes: the
// nudge is not meant to fan out across hops, only from the one controller
// that actually installed a release to the remotes it is configured with.
func remoteFollowUpForTrigger(trigger string, log *slog.Logger) func(latest string) {
	if trigger == "nudge" || trigger == "nudge-fallback" {
		return nil
	}
	return func(latest string) { remoteFollowUpUnattended(latest, log) }
}

// drainPendingLaunchAgents re-registers the launch agents a previous run
// left in the pending marker (it ran inside them, or booted them out and
// launchd never accepted them back). No marker: no-op.
//
// It refuses to run while a remote sweep from this controller is still in
// flight (session.RemoteSweepInProgress): the pending marker for
// com.agentdeck.web is exactly what an install's own hygiene leaves behind
// because it cannot safely bootout the service it is running inside, and
// that service's child is often the very process still streaming a binary
// to a remote. Draining it there boots the service out from under that
// child mid-transfer, which is what truncated the binary agentbox got at
// v1.16.15 (#2340): a second, tui-triggered run found the controller
// already current, skipped straight to drain(), and killed the web
// daemon's sweep child while it was mid-write. A deferred drain is picked
// up by the next run once the sweep has cleared the marker.
func drainPendingLaunchAgents(log *slog.Logger) error {
	return drainPendingLaunchAgentsOn(runtime.GOOS, log)
}

// drainPendingRebootstrapSeam lets tests observe whether a pending marker
// would be drained without touching launchd.
var drainPendingRebootstrapSeam = update.DrainPendingRebootstrap

func drainPendingLaunchAgentsOn(goos string, log *slog.Logger) error {
	// No AGENT_DECK_HOME gate: the marker is the default deck's (see
	// update.defaultPendingPath) and draining it only re-registers plists
	// already on disk, the same as rebootstrapLaunchAgentsOn.
	if goos != "darwin" || !update.HasPendingRebootstrap() {
		return nil
	}
	// The sweep record is read from the default deck too: the guard protects
	// that deck's web service, whatever deck runs the drain.
	return drainPendingLaunchAgentsUnlessSweeping(log, session.DefaultDeckRemoteSweepInProgress)
}

// drainPendingLaunchAgentsUnlessSweeping is the GOOS-independent core of
// drainPendingLaunchAgents, split out so the sweep guard is testable on any
// platform (the darwin/pending-marker gates above it are not).
func drainPendingLaunchAgentsUnlessSweeping(log *slog.Logger, sweepInProgress func() (session.RemoteSweep, bool)) error {
	if sweep, running := sweepInProgress(); running {
		fmt.Printf("Launch agent re-registration deferred: a remote sweep (pid %d, started %s) is still running\n", sweep.PID, sweep.StartedAt.Format("15:04:05"))
		log.Info("unattended_pending_drain_deferred", slog.Int("sweep_pid", sweep.PID), slog.Time("sweep_started_at", sweep.StartedAt))
		return nil
	}
	fmt.Println("Re-registering launchd agents a previous update left pending...")
	res, err := drainPendingRebootstrapSeam(update.RebootstrapOptions{Logger: log})
	if err != nil {
		return err
	}
	for _, label := range res.Deferred {
		fmt.Printf("  ⏸ %s: still deferred, this run is inside it\n", label)
	}
	return nil
}

// remoteFollowUpUnattended is what an unattended run does with its
// configured remotes after installing (or finding itself already current):
// nudge every one of them to check for the release right now (best-effort,
// never blocking on their download, never sending them any bytes), then —
// only when [updates].sweep_remotes opts back into the old push model —
// also run the byte-pushing sweep this replaced.
func remoteFollowUpUnattended(latest string, log *slog.Logger) {
	config, err := session.LoadUserConfig()
	if err != nil {
		log.Info("unattended_remote_followup_skipped", slog.String("reason", "config unreadable: "+err.Error()))
		return
	}
	if config == nil {
		return
	}
	remotes := session.ActiveRemotes(config.Remotes)
	if len(remotes) == 0 {
		return
	}

	fmt.Printf("nudging %d remote(s) to check for v%s now\n", len(remotes), latest)
	log.Info("unattended_remote_nudge_start", slog.Int("remotes", len(remotes)), slog.String("latest", latest))
	nudgeRemotesAndRecord(context.Background(), remotes, latest, log, session.NudgeRemoteOptions{}, os.Stdout)

	if !session.GetUpdateSettings().GetSweepRemotes() {
		return
	}
	sweepRemotesUnattended(latest, log, &session.UserConfig{Remotes: remotes})
}

// nudgeRemotesAndRecord runs one nudge pass, prints a line per remote and
// records each remote's outcome with the version it asked for, so a failed
// nudge shows in `update --check --json` (remote_nudges) and not only in
// auto-update.log (#2472).
func nudgeRemotesAndRecord(ctx context.Context, remotes map[string]session.RemoteConfig, latest string, log *slog.Logger, opts session.NudgeRemoteOptions, out io.Writer) []session.NudgeResult {
	results := session.NudgeRemotes(ctx, remotes, log, opts)
	for _, r := range results {
		fmt.Fprintf(out, "  %s\n", r)
	}
	if err := session.RecordRemoteNudges(latest, results, time.Now()); err != nil {
		log.Warn("unattended_remote_nudge_record_failed", slog.String("err", err.Error()))
	}
	return results
}

// sweepRemotesUnattended is the opt-in byte-pushing sweep [updates]
// sweep_remotes restores: with it on, an unattended run also SSHes the new
// binary onto every remote (#2166's original behavior), same no-prompt
// deploy as `agent-deck remote update --all`. Every way the sweep does not
// run is logged with its reason (unattended_remote_sweep_skipped or
// _deferred), so "the remotes are still old" is never a silent outcome.
func sweepRemotesUnattended(latest string, log *slog.Logger, config *session.UserConfig) {
	sweep, running := session.RemoteSweepInProgress()
	d := unattendedSweepDecision(config, sweep, running)
	if d.deferred {
		fmt.Printf("remote sweep deferred: %s\n", d.reason)
		log.Info("unattended_remote_sweep_deferred", slog.String("reason", d.reason), slog.Int("remotes", d.remotes), slog.Int("sweep_pid", sweep.PID))
		return
	}
	fmt.Printf("sweep_remotes is on: pushing v%s to %d remote(s)\n", latest, d.remotes)
	log.Info("unattended_remote_sweep_start", slog.Int("remotes", d.remotes), slog.String("latest", latest))
	results := runPostUpdateRemoteSweep(context.Background(), config.Remotes, latest, true)
	if results == nil {
		log.Info("unattended_remote_sweep_deferred", slog.String("reason", "another sweep took the marker first"))
		return
	}
	fmt.Printf("\n%s\n", remoteUpdateSummary(results))
	log.Info("unattended_remote_sweep_done", slog.Int("remotes", len(results)), slog.String("summary", remoteUpdateSummary(results)))
}

// sweepDecision is why an unattended byte-push sweep does not run now ("":
// runs it); deferred means another sweep from this controller is already
// running, so this one is not lost, just not now.
type sweepDecision struct {
	reason   string
	deferred bool
	remotes  int
}

// unattendedSweepDecision is the pure decision behind sweepRemotesUnattended.
// Callers only reach it once sweep_remotes and "there are remotes" are
// already known true, so the only thing left to decide is whether another
// sweep from this controller is still running.
func unattendedSweepDecision(config *session.UserConfig, sweep session.RemoteSweep, running bool) sweepDecision {
	d := sweepDecision{remotes: len(config.Remotes)}
	if running {
		d.reason = fmt.Sprintf("a sweep from pid %d (started %s) is still running; the next start of a newer controller sweeps again", sweep.PID, sweep.StartedAt.Format("15:04:05"))
		d.deferred = true
	}
	return d
}

// rebootstrapLaunchAgentsAfterInstall is the post-install hygiene shared by
// every install path. On macOS it re-registers the com.agentdeck.* launch
// agents that run this binary (see update.RebootstrapLaunchAgents); elsewhere
// it is a no-op. The returned error already names the agent and the repair
// commands.
func rebootstrapLaunchAgentsAfterInstall(log *slog.Logger) error {
	return rebootstrapLaunchAgentsOn(runtime.GOOS, log)
}

// rebootstrapLaunchAgentsSeam lets tests observe whether the launchd agents
// would be touched.
var rebootstrapLaunchAgentsSeam = update.RebootstrapLaunchAgents

func rebootstrapLaunchAgentsOn(goos string, log *slog.Logger) error {
	if goos != "darwin" {
		return nil
	}
	// Not gated on AGENT_DECK_HOME, unlike the units a custom deck must not
	// install or heal. The com.agentdeck.* agents belong to the default deck
	// but run the shared binary this run just replaced, and launchd refuses
	// them until they are re-registered; skipping here left them
	// crash-looping with no record for the default deck. Re-registration
	// writes no plist and reads nothing from this deck's config: it boots
	// out and bootstraps the plists already in ~/Library/LaunchAgents, and
	// a deferral or failure goes to the default deck's pending marker.
	fmt.Println("Re-registering launchd agents that run agent-deck...")
	res, err := rebootstrapLaunchAgentsSeam(update.RebootstrapOptions{Logger: log})
	if err != nil {
		return err
	}
	if len(res.Restarted) == 0 && len(res.Disabled) == 0 {
		fmt.Println("  (none run this binary)")
	}
	return nil
}

// warnIfLaunchctlUnavailable is the interactive counterpart of the
// unattended preflight: a failure is printed, never fatal.
func warnIfLaunchctlUnavailable() {
	if runtime.GOOS != "darwin" {
		return
	}
	if err := update.PreflightLaunchctl(update.RebootstrapOptions{}); err != nil {
		fmt.Printf("Warning: launchd agents cannot be re-registered after this install (%v)\n", err)
		fmt.Println("  If com.agentdeck.* agents crash-loop afterwards, bootout and bootstrap them by hand.")
	}
}

// finishInstallHygiene runs the hygiene after an interactive install and
// prints the failure the way the spec words it. Returns false on failure so
// the caller can exit non-zero: the binary is already updated at that point
// and the message says so.
func finishInstallHygiene(version string) bool {
	if err := rebootstrapLaunchAgentsAfterInstall(updateCLILog); err != nil {
		fmt.Printf("\nInstalled v%s but %v\n", version, err)
		return false
	}
	return true
}

// timerCommandOptions are the flags the timer actions take.
type timerCommandOptions struct {
	DryRun bool
	JSON   bool
	// ManageTimer is [updates] manage_timer: the "ensure" action honours
	// it, and an uninstall says the automatic heal would put it back.
	ManageTimer bool
}

// runTimerCommand implements --install-timer / --ensure-timer /
// --uninstall-timer / --timer-status. Returns the exit code.
func runTimerCommand(action string, opts timerCommandOptions, out io.Writer) int {
	cfg, err := update.DefaultTimerConfig()
	if err != nil {
		fmt.Fprintf(out, "Error: %v\n", err)
		return 1
	}
	return runTimerCommandOpts(cfg, update.ExecRunner{}, action, opts, out)
}

// timerEnsureJSON is the --install-timer / --ensure-timer --json document.
type timerEnsureJSON struct {
	update.TimerEnsureResult
	Error string `json:"error,omitempty"`
}

func runTimerCommandOpts(cfg update.TimerConfig, r update.Runner, action string, opts timerCommandOptions, out io.Writer) int {
	log := updateCLILog.With(slog.String("action", action), slog.Bool("dry_run", opts.DryRun))
	if action != "status" {
		// The update timer is the default deck's: from a deck run with
		// AGENT_DECK_HOME, --install-timer and --uninstall-timer refuse and
		// the automatic --ensure-timer is a skip.
		if refusal := agentpaths.DefaultDeckOnly("the update timer"); refusal != nil {
			log.Debug("timer_command_skipped_custom_home", slog.String("reason", refusal.Error()))
			if action == "ensure" {
				res := update.TimerEnsureResult{Action: update.TimerActionSkipped, Reason: refusal.Error()}
				if opts.JSON {
					if err := writeIndentedJSON(out, timerEnsureJSON{TimerEnsureResult: res}); err != nil {
						return 1
					}
					return 0
				}
				fmt.Fprintln(out, res.Line())
				return 0
			}
			fmt.Fprintf(out, "Error: %v\n", refusal)
			return 1
		}
	}
	switch action {
	case "status":
		st := update.QueryTimerStatus(cfg, r)
		if opts.JSON {
			if err := writeIndentedJSON(out, st); err != nil {
				return 1
			}
			return 0
		}
		printTimerStatus(out, st)
		return 0
	case "install", "ensure":
		return runTimerEnsure(cfg, r, action == "ensure", opts, log, out)
	case "uninstall":
		plan, err := update.UninstallTimerPlan(cfg)
		if err != nil {
			fmt.Fprintf(out, "Error: %v\n", err)
			log.Error("timer_plan_failed", slog.String("err", err.Error()))
			return 1
		}
		if len(plan.Steps) == 0 {
			fmt.Fprintln(out, "Update timer is not installed; nothing to remove")
			return 0
		}
		if opts.DryRun {
			fmt.Fprintf(out, "Dry run: would uninstall the update timer with these steps (nothing executed):\n\n")
			fmt.Fprint(out, plan.Describe())
			return 0
		}
		if err := plan.Execute(r, log); err != nil {
			fmt.Fprintf(out, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintln(out, "✓ Update timer removed")
		if opts.ManageTimer {
			fmt.Fprintln(out, "  [updates] manage_timer is on: the next unattended run or daemon start installs it again; set manage_timer = false to keep it off")
		}
		return 0
	}
	fmt.Fprintf(out, "Error: unknown timer action %q\n", action)
	return 1
}

// runTimerEnsure is --install-timer (explicit: rewrites a stale timer, a
// skip is a failure) and --ensure-timer (automatic: honours manage_timer
// and the shared update gate (check_enabled): with updates off it only
// points a timer that reads another, updates-on config.toml at this one;
// a skip is not a failure).
// Both leave an active, current timer alone and migrate a legacy
// agentdeck-autoupdate pair (#2472).
func runTimerEnsure(cfg update.TimerConfig, r update.Runner, auto bool, opts timerCommandOptions, log *slog.Logger, out io.Writer) int {
	report := func(res update.TimerEnsureResult, err error) int {
		code := 0
		if err != nil || (!auto && res.Action == update.TimerActionSkipped) {
			code = 1
		}
		if opts.JSON {
			doc := timerEnsureJSON{TimerEnsureResult: res}
			if err != nil {
				doc.Error = err.Error()
			}
			if werr := writeIndentedJSON(out, doc); werr != nil {
				return 1
			}
			return code
		}
		switch {
		case err != nil:
			fmt.Fprintf(out, "Error: %v\n", err)
		case res.Action == update.TimerActionSkipped && !auto:
			fmt.Fprintf(out, "Error: update timer not installed: %s\n", res.Reason)
		case res.Action == update.TimerActionInstalled:
			fmt.Fprintf(out, "✓ Update timer installed (%s): %s\n  runs `agent-deck update --unattended` %s\n", res.Status.Kind, res.Status.Path, res.Status.Detail)
		case res.Action == update.TimerActionMigrated:
			fmt.Fprintln(out, res.Line())
		case res.Action == update.TimerActionNone, res.Action == update.TimerActionLoaded:
			fmt.Fprintln(out, "✓ "+res.Line())
		default:
			fmt.Fprintln(out, res.Line())
		}
		return code
	}
	var plan update.TimerEnsurePlan
	var err error
	off := ""
	if auto {
		// The automatic heal asks the shared gate first; --install-timer
		// is a command a person typed and does not.
		off = session.AutomaticUpdatesOff()
		if !opts.ManageTimer {
			reason := "[updates] manage_timer = false"
			if off != "" {
				reason = off
			}
			return report(update.TimerEnsureResult{Action: update.TimerActionSkipped, Reason: reason, Status: update.QueryTimerStatus(cfg, nil)}, nil)
		}
	}
	switch {
	case off != "":
		// Updates are off here: check and install nothing, only point a
		// timer that reads another, updates-on config.toml at this one.
		plan, err = session.PlanUpdateTimerRepoint(cfg, r, off)
	case auto:
		cfg.ConfigOff = func(configHome string) bool { return session.TimerConfigUpdatesOff(configHome, cfg.Home) }
		plan, err = update.PlanEnsureTimer(cfg, r, auto)
	default:
		plan, err = update.PlanEnsureTimer(cfg, r, auto)
	}
	if err != nil {
		log.Error("timer_plan_failed", slog.String("err", err.Error()))
		return report(update.TimerEnsureResult{Action: update.TimerActionSkipped, Reason: err.Error()}, err)
	}
	if opts.DryRun {
		if opts.JSON {
			return report(plan.Result, nil)
		}
		if len(plan.Steps) == 0 {
			fmt.Fprintf(out, "Dry run: nothing to do: %s\n", plan.Result.Line())
			if !auto && plan.Result.Action == update.TimerActionSkipped {
				return 1
			}
			return 0
		}
		verb := map[string]string{update.TimerActionMigrated: "migrate", update.TimerActionLoaded: "load", update.TimerActionStopped: "stop the legacy timer beside", update.TimerActionRepointed: "repoint"}[plan.Result.Action]
		if verb == "" {
			verb = "install"
		}
		fmt.Fprintf(out, "Dry run: would %s the update timer with these steps (nothing executed):\n\n", verb)
		fmt.Fprint(out, plan.Describe())
		return 0
	}
	return report(update.RunEnsurePlan(cfg, r, plan, log))
}

// printTimerStatus is the text form of --timer-status.
func printTimerStatus(out io.Writer, st update.TimerStatus) {
	if !st.Installed {
		fmt.Fprintf(out, "Update timer: not installed (run `agent-deck update --install-timer`)\n")
		if st.Note != "" {
			fmt.Fprintf(out, "  note: %s\n", st.Note)
		}
		return
	}
	state := "installed but not loaded"
	if st.Active {
		state = "active"
	}
	fmt.Fprintf(out, "Update timer: %s (%s)\n  unit: %s\n  schedule: %s\n", state, st.Kind, st.Path, st.Detail)
	if st.LastRun != "" {
		fmt.Fprintf(out, "  last run: %s\n", st.LastRun)
	}
	if st.NextRun != "" {
		fmt.Fprintf(out, "  next run: %s\n", st.NextRun)
	}
	switch {
	case st.Kind == update.TimerKindSystemdLegacy:
		fmt.Fprintf(out, "  hand-made legacy unit %s: `agent-deck update --install-timer` migrates it to %s\n", st.LegacyUnit, update.SystemdTimerTimer)
	case st.LegacyUnit != "":
		fmt.Fprintf(out, "  also found hand-made legacy unit %s at %s: `agent-deck update --install-timer` retires it\n", st.LegacyUnit, st.LegacyPath)
	}
	if st.Note != "" {
		fmt.Fprintf(out, "  note: %s\n", st.Note)
	}
}

// writeIndentedJSON prints v as indented JSON.
func writeIndentedJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// initUpdateCommandLogging routes the update command's log lines to the
// cache debug.log regardless of AGENTDECK_DEBUG: an unattended run has no
// terminal and the owner audits it after the fact. Same policy as the
// notify daemon, hence the shared setup.
func initUpdateCommandLogging() func() {
	shutdown := initDaemonLogging()
	return func() {
		if err := session.RotateAutoUpdateLog(); err != nil {
			slog.Debug("auto_update_log_rotation_failed", "error", err)
		}
		shutdown()
	}
}

// pendingLaunchAgentsForCheck is the pending marker as `update --check`
// reports it: an agent launchd has disabled is flagged as such (#2457).
func pendingLaunchAgentsForCheck() []update.PendingAgent {
	return update.MarkDisabledPending(update.ListPendingRebootstrap(), update.RebootstrapOptions{})
}

// printPendingLaunchAgents lists the launch agents still waiting to be
// re-registered, one line each, for `update --check`.
func printPendingLaunchAgents() {
	pending := pendingLaunchAgentsForCheck()
	if len(pending) == 0 {
		return
	}
	lines := make([]string, 0, len(pending))
	for _, p := range pending {
		lines = append(lines, "  "+update.DescribePendingAgent(p))
	}
	fmt.Printf("\nLaunch agents still waiting to be re-registered with launchd:\n%s\n", strings.Join(lines, "\n"))
}

// printFailedRemoteNudges lists the remotes whose latest nudge failed, one
// line each, for `update --check`.
func printFailedRemoteNudges(out io.Writer, nudges []session.RemoteNudgeRecord) {
	var lines []string
	for _, n := range nudges {
		if !n.OK {
			lines = append(lines, fmt.Sprintf("  %s: asked for v%s at %s: %s", n.Remote, n.AskedVersion, n.At.Local().Format("2006-01-02 15:04"), n.Error))
		}
	}
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(out, "\nRemotes whose last update nudge failed (they update on their own timer, or `agent-deck remote update <name>`):\n%s\n", strings.Join(lines, "\n"))
}

// printOutdatedTUIs lists the TUIs still running an image older than the
// binary on disk, one line each, for `update --check`.
func printOutdatedTUIs(onDisk string) {
	var lines []string
	for _, r := range runningTUIReports(onDisk) {
		if r.Outdated {
			lines = append(lines, "  "+update.DescribeTUIReport(r))
		}
	}
	if len(lines) == 0 {
		return
	}
	fmt.Printf("\nTUIs still running an older image than v%s on disk:\n%s\n", onDisk, strings.Join(lines, "\n"))
}
