package session

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// The automatic install and heal of the update timer (#2472). Every
// automatic path (`update --unattended`, the TUI's periodic check, the
// notify daemon at start, and while updates are off also the TUI and
// `web --no-tui` once per process) goes through AutoEnsureUpdateTimer, so
// they share
// the gates: [updates] manage_timer, the auto-update suppression a test,
// CI or script-driven process carries, and update.PlanEnsureTimer's own
// (unpinnable build, no systemd user session or launchd domain).
//
// The timer is one per user, whatever XDG_CONFIG_HOME a run has, so it
// reads one config.toml. An automatic run never points it away from a
// config.toml that turns updates off, and while updates are off here the
// heal (which then checks and installs nothing) points a timer that reads
// another, updates-on config.toml at this one: otherwise that timer would
// go on installing every day.

// Seams so tests never touch the host's init system or read its env.
var (
	// updateTimerSettings reads [updates] from config.toml.
	updateTimerSettings = GetUpdateSettings
	// updateTimerSuppressed is update.AutoUpdateSuppressed.
	updateTimerSuppressed = update.AutoUpdateSuppressed
	// updateTimerHost is this host's timer config and init-system runner.
	updateTimerHost = func() (update.TimerConfig, update.Runner, error) {
		cfg, err := update.DefaultTimerConfig()
		return cfg, update.ExecRunner{}, err
	}
	// ensureUpdateTimerOnHost runs the automatic ensure against this
	// host's real launchd/systemd.
	ensureUpdateTimerOnHost = func(log *slog.Logger) (update.TimerEnsureResult, error) {
		cfg, r, err := updateTimerHost()
		if err != nil {
			return update.TimerEnsureResult{Action: update.TimerActionSkipped, Reason: err.Error()}, err
		}
		cfg.ConfigOff = timerConfigOff(cfg)
		return update.EnsureTimer(cfg, r, true, log)
	}
)

// AutoEnsureUpdateTimer installs or heals this host's update timer when
// [updates] check_enabled and manage_timer allow it and nothing suppresses
// automatic update work here. With automatic updates off it only points a
// timer that reads another, updates-on config.toml at this one
// (PlanUpdateTimerRepoint). A skip is reported in the result, never as an
// error.
//
// Under AGENT_DECK_HOME it does nothing: the timer and the services the
// heal repoints belong to the default deck (agentpaths.DefaultDeckOnly).
func AutoEnsureUpdateTimer(log *slog.Logger) (update.TimerEnsureResult, error) {
	skip := func(reason string) (update.TimerEnsureResult, error) {
		return update.TimerEnsureResult{Action: update.TimerActionSkipped, Reason: reason}, nil
	}
	if err := agentpaths.DefaultDeckOnly("the update timer heal"); err != nil {
		if log == nil {
			log = logging.ForComponent(logging.CompUpdate)
		}
		log.Debug("update_timer_heal_skipped_custom_home", slog.String("reason", err.Error()))
		return skip(err.Error())
	}
	settings := updateTimerSettings()
	off := settings.AutomaticUpdatesOff()
	if !settings.GetManageTimer() {
		if off != "" {
			return skip(off)
		}
		return skip("[updates] manage_timer = false")
	}
	if reason := updateTimerSuppressed(); reason != "" {
		if off != "" {
			return skip(off)
		}
		return skip("automatic update work suppressed: " + reason)
	}
	if off != "" {
		cfg, r, err := updateTimerHost()
		if err != nil {
			return update.TimerEnsureResult{Action: update.TimerActionSkipped, Reason: off + "; " + err.Error()}, err
		}
		plan, err := PlanUpdateTimerRepoint(cfg, r, off)
		if err != nil {
			return plan.Result, err
		}
		return update.RunEnsurePlan(cfg, r, plan, log)
	}
	return ensureUpdateTimerOnHost(log)
}

// PlanUpdateTimerRepoint is the timer heal while automatic updates are off
// (offReason says why): update.PlanRepointWhenOff with ConfigOff set, so a
// timer is pointed at this config.toml only when the one it reads now does
// not turn updates off too. The result's reason starts with offReason.
func PlanUpdateTimerRepoint(cfg update.TimerConfig, r update.Runner, offReason string) (update.TimerEnsurePlan, error) {
	cfg.ConfigOff = timerConfigOff(cfg)
	plan, err := update.PlanRepointWhenOff(cfg, r)
	if err != nil {
		plan.Result = update.TimerEnsureResult{Action: update.TimerActionSkipped, Reason: offReason + "; " + err.Error(), Status: update.QueryTimerStatus(cfg, nil)}
		return plan, err
	}
	if plan.Result.Reason != "" {
		plan.Result.Reason = offReason + "; " + plan.Result.Reason
	} else {
		plan.Result.Reason = offReason
	}
	// The notify daemon, conductor heartbeats and standing-orders tick an
	// older version installed may read another config.toml too.
	plan = update.WithServiceHealWhenOff(cfg, r, plan, InstalledBackgroundServices(cfg))
	return plan, nil
}

// InstalledBackgroundServices lists the unit files (Linux, in
// cfg.SystemdUserDir) or plists (macOS, in cfg.LaunchAgentsDir) of the
// background services agent-deck installs that run agent-deck and exist
// on disk: the notify daemon, every conductor heartbeat and the
// standing-orders tick. The update timer has its own heal, and the
// conductor bridge always passed its config dir.
func InstalledBackgroundServices(cfg update.TimerConfig) []update.ServiceFile {
	var out []update.ServiceFile
	add := func(what, path string) {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			out = append(out, update.ServiceFile{What: what, Path: path})
		}
	}
	addGlob := func(what, dir, prefix, suffix string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if n := e.Name(); strings.HasPrefix(n, prefix) && strings.HasSuffix(n, suffix) && len(n) > len(prefix)+len(suffix) {
				add(what, filepath.Join(dir, n))
			}
		}
	}
	switch cfg.GOOS {
	case "linux":
		dir := cfg.SystemdUserDir
		add("notify daemon", filepath.Join(dir, systemdTransitionNotifierServiceName))
		addGlob("conductor heartbeat", dir, strings.TrimSuffix(SystemdHeartbeatServiceName(""), ".service"), ".service")
		add("standing-orders tick", filepath.Join(dir, SystemdOrdersServiceName()))
	case "darwin":
		dir := cfg.LaunchAgentsDir
		add("notify daemon", filepath.Join(dir, TransitionNotifierLaunchdPlistName+".plist"))
		addGlob("conductor heartbeat", dir, HeartbeatPlistLabel(""), ".plist")
		add("standing-orders tick", filepath.Join(dir, ordersLaunchdLabel+".plist"))
	}
	return out
}

// timerConfigOff is cfg's update.TimerConfig.ConfigOff: the timer's run
// has HOME set to cfg.Home.
func timerConfigOff(cfg update.TimerConfig) func(string) bool {
	return func(configHome string) bool { return TimerConfigUpdatesOff(configHome, cfg.Home) }
}

// TimerConfigUpdatesOff reports whether a timer run with XDG_CONFIG_HOME
// set to configHome ("" for none) and HOME set to home would find
// automatic updates off: it resolves config.toml as agentpaths does (an
// absolute XDG_CONFIG_HOME, else ~/.config, then the legacy ~/.agent-deck)
// and applies the same gate, so a file that cannot be read or parsed is
// off. No config.toml at all means the defaults: updates on.
func TimerConfigUpdatesOff(configHome, home string) bool {
	path, err := agentpaths.EffectiveConfigPathIn(UserConfigFileName, configHome, home)
	if err != nil {
		return true
	}
	if _, err := os.Stat(path); err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	var cfg UserConfig
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return true
	}
	return cfg.Updates.AutomaticUpdatesOff() != ""
}
