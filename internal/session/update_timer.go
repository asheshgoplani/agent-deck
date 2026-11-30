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
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// The automatic install and heal of the update timer (#2472). Every
// automatic path (`update --unattended`, the TUI's periodic check, the
// notify daemon at start) goes through AutoEnsureUpdateTimer, so they share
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
func AutoEnsureUpdateTimer(log *slog.Logger) (update.TimerEnsureResult, error) {
	settings := updateTimerSettings()
	off := settings.AutomaticUpdatesOff()
	skip := func(reason string) (update.TimerEnsureResult, error) {
		return update.TimerEnsureResult{Action: update.TimerActionSkipped, Reason: reason}, nil
	}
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
	return plan, nil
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
	dir := filepath.Join(home, ".config", agentpaths.AppDirName)
	if v := strings.TrimSpace(configHome); v != "" && filepath.IsAbs(v) {
		dir = filepath.Join(v, agentpaths.AppDirName)
	}
	path := filepath.Join(dir, UserConfigFileName)
	if _, err := os.Stat(path); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return true
		}
		legacy := filepath.Join(home, ".agent-deck", UserConfigFileName)
		_, lerr := os.Stat(legacy)
		switch {
		case lerr == nil:
			path = legacy
		case errors.Is(lerr, fs.ErrNotExist):
			return false
		default:
			return true
		}
	}
	var cfg UserConfig
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return true
	}
	return cfg.Updates.AutomaticUpdatesOff() != ""
}
