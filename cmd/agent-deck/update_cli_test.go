package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/update"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateTrigger(t *testing.T) {
	t.Setenv(update.TriggerEnv, "")
	assert.Equal(t, "manual", updateTrigger(""))
	assert.Equal(t, "tui", updateTrigger(" tui "))
	t.Setenv(update.TriggerEnv, "timer")
	assert.Equal(t, "timer", updateTrigger(""))
	assert.Equal(t, "manual", updateTrigger("manual"), "flag wins over the env var")
}

func TestBuildUpdateCheckJSON(t *testing.T) {
	off := false
	doc := buildUpdateCheckJSON(
		&update.UpdateInfo{CurrentVersion: "1.16.5", LatestVersion: "1.17.0", Available: true, PublishingVersion: "1.17.1"},
		session.UpdateSettings{AutoInstall: &off},
		update.TimerStatus{Installed: true, Kind: "launchd", Path: "/x/com.agentdeck.autoupdate.plist", Active: true},
		"1.16.5",
		[]update.TUIReport{{PID: 94928, Version: "1.16.4", Outdated: true, Ticking: true, RestartState: "overdue", BlockReason: "close the open dialog first"}},
		[]update.PendingAgent{{Label: "com.agentdeck.web", Reason: update.PendingReasonBootstrapFailed, Since: time.Date(2026, 9, 19, 9, 0, 0, 0, time.UTC), Attempts: 3, LastError: "Input/output error"}},
	)
	var buf bytes.Buffer
	require.NoError(t, printUpdateCheckJSON(&buf, doc))

	var got map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	assert.Equal(t, "1.16.5", got["current"])
	assert.Equal(t, "1.17.0", got["latest"])
	assert.Equal(t, true, got["available"])
	assert.Equal(t, "1.17.1", got["publishing"])
	assert.Equal(t, false, got["auto_install"])
	assert.Equal(t, true, got["auto_restart"], "unset auto_restart defaults to true")
	assert.Equal(t, true, got["auto_update_remotes"], "unset auto_update_remotes defaults to true")
	timer := got["timer"].(map[string]any)
	assert.Equal(t, true, timer["installed"])
	assert.Equal(t, "launchd", timer["kind"])
	assert.Equal(t, "/x/com.agentdeck.autoupdate.plist", timer["path"])
	assert.Equal(t, "1.16.5", got["on_disk"])
	tuis := got["running_tuis"].([]any)
	require.Len(t, tuis, 1)
	tui := tuis[0].(map[string]any)
	assert.Equal(t, float64(94928), tui["pid"])
	assert.Equal(t, "1.16.4", tui["version"])
	assert.Equal(t, true, tui["outdated"])
	assert.Equal(t, "overdue", tui["restart_state"])
	assert.Equal(t, "close the open dialog first", tui["block_reason"])
	pending := got["pending_launch_agents"].([]any)
	require.Len(t, pending, 1)
	p := pending[0].(map[string]any)
	assert.Equal(t, "com.agentdeck.web", p["label"])
	assert.Equal(t, "bootstrap failed", p["reason"])
	assert.Equal(t, "2026-09-19T09:00:00Z", p["since"])
	assert.Equal(t, float64(3), p["attempts"])
	assert.Equal(t, "Input/output error", p["last_error"])

	_, hasDisabled := p["disabled"]
	assert.False(t, hasDisabled, "an enabled agent carries no disabled field")

	// A pending agent launchd has disabled says so (#2457).
	buf.Reset()
	require.NoError(t, printUpdateCheckJSON(&buf, buildUpdateCheckJSON(&update.UpdateInfo{}, session.UpdateSettings{}, update.TimerStatus{}, "", nil,
		[]update.PendingAgent{{Label: "com.agentdeck.web", Reason: update.PendingReasonDisabled, Since: time.Date(2026, 9, 28, 8, 25, 3, 0, time.UTC), Attempts: 158, Disabled: true}})))
	var gotDisabled struct {
		Pending []map[string]any `json:"pending_launch_agents"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &gotDisabled))
	require.Len(t, gotDisabled.Pending, 1)
	assert.Equal(t, true, gotDisabled.Pending[0]["disabled"])
	assert.Equal(t, "disabled", gotDisabled.Pending[0]["reason"])

	// No TUI reporting, nothing pending: empty lists, never null.
	buf.Reset()
	require.NoError(t, printUpdateCheckJSON(&buf, buildUpdateCheckJSON(&update.UpdateInfo{}, session.UpdateSettings{}, update.TimerStatus{}, "", nil, nil)))
	assert.Contains(t, buf.String(), `"running_tuis": []`)
	assert.Contains(t, buf.String(), `"pending_launch_agents": []`)

	// The release gate reads all three hands-off settings from this JSON.
	buf.Reset()
	require.NoError(t, printUpdateCheckJSON(&buf, buildUpdateCheckJSON(&update.UpdateInfo{}, session.UpdateSettings{AutoUpdateRemotes: &off}, update.TimerStatus{}, "", nil, nil)))
	assert.Contains(t, buf.String(), `"auto_update_remotes": false`)
}

// unattendedHarness records which collaborators ran.
type unattendedHarness struct {
	deps  unattendedDeps
	out   bytes.Buffer
	calls []string
}

func newUnattendedHarness(t *testing.T, info *update.UpdateInfo) *unattendedHarness {
	t.Helper()
	h := &unattendedHarness{}
	exe := filepath.Join(t.TempDir(), "agent-deck")
	require.NoError(t, os.WriteFile(exe, []byte("#!/bin/sh\necho 'Agent Deck v1.16.5'\n"), 0755))
	h.deps = unattendedDeps{
		version:     "1.16.5",
		trigger:     "timer",
		autoInstall: true,
		lockDir:     t.TempDir(),
		out:         &h.out,
		check: func() (*update.UpdateInfo, error) {
			h.calls = append(h.calls, "check")
			return info, nil
		},
		detectHomebrew: func() (string, string, bool, error) {
			h.calls = append(h.calls, "homebrew")
			return exe, "", false, nil
		},
		preflight: func() error { h.calls = append(h.calls, "preflight"); return nil },
		install: func(latest string, _ *update.FlipRecorder) error {
			h.calls = append(h.calls, "install "+latest)
			return nil
		},
		updateBridge: func() error { h.calls = append(h.calls, "bridge"); return nil },
		hygiene:      func() error { h.calls = append(h.calls, "hygiene"); return nil },
		drainPending: func() error { h.calls = append(h.calls, "drain"); return nil },
		sweepRemotes: func(latest string) { h.calls = append(h.calls, "remotes "+latest) },
	}
	return h
}

func availableInfo() *update.UpdateInfo {
	return &update.UpdateInfo{CurrentVersion: "1.16.5", LatestVersion: "1.17.0", Available: true}
}

func TestRunUnattendedUpdate_HappyPath(t *testing.T) {
	h := newUnattendedHarness(t, availableInfo())
	code := runUnattendedUpdate(h.deps)
	assert.Equal(t, exitUpdateOK, code)
	assert.Equal(t, []string{"check", "homebrew", "preflight", "install 1.17.0", "bridge", "hygiene", "remotes 1.17.0"}, h.calls)
	assert.Contains(t, h.out.String(), "✓ Updated to v1.17.0 (unattended); running agent-deck processes restart themselves")
	assert.NoFileExists(t, filepath.Join(h.deps.lockDir, update.UpdateLockFileName), "lock released")
}

func TestRunUnattendedUpdate_NothingToDo(t *testing.T) {
	h := newUnattendedHarness(t, &update.UpdateInfo{CurrentVersion: "1.16.5", LatestVersion: "1.16.5"})
	assert.Equal(t, exitUpdateOK, runUnattendedUpdate(h.deps))
	// A run with nothing to install locally still sweeps: remotes can be
	// behind an already-current controller (#2340: the sweep that should
	// have caught them up was killed mid-transfer by a concurrent run's
	// launch-agent bootout), so "current" must not be a silent dead end
	// for them.
	assert.Equal(t, []string{"check", "remotes 1.16.5", "drain"}, h.calls, "a current binary still sweeps remotes and drains launch agents an earlier run deferred")
	assert.Contains(t, h.out.String(), "v1.16.5 is current; nothing to do")

	h = newUnattendedHarness(t, &update.UpdateInfo{CurrentVersion: "1.16.5", LatestVersion: "1.16.5", PublishingVersion: "1.17.0"})
	assert.Equal(t, exitUpdateOK, runUnattendedUpdate(h.deps))
	assert.Equal(t, []string{"check", "drain"}, h.calls, "a release still publishing does not hold back the drain (and has nothing new to sweep)")
	assert.Contains(t, h.out.String(), "v1.17.0 is still publishing")
}

// A run that finds itself current but has no remotes configured must still
// drain: sweepRemotes (remoteFollowUpForTrigger's hook) always runs on the
// "current" skip, but remoteFollowUpUnattended itself is a no-op when there
// is nothing to nudge or sweep.
func TestUnattendedSweepDecision_NoRemotes(t *testing.T) {
	d := unattendedSweepDecision(&session.UserConfig{}, session.RemoteSweep{}, false)
	assert.Equal(t, sweepDecision{remotes: 0}, d)
	assert.False(t, d.deferred)
}

// The drain is independent of installing: a run that stops before the
// install (auto_install off, release still publishing) still retries the
// pending launch agents, and its failure is still the run's.
func TestRunUnattendedUpdate_DrainsWhenNotInstalling(t *testing.T) {
	h := newUnattendedHarness(t, availableInfo())
	h.deps.autoInstall = false
	assert.Equal(t, exitUpdateOK, runUnattendedUpdate(h.deps))
	assert.Equal(t, []string{"check", "drain"}, h.calls)

	h = newUnattendedHarness(t, availableInfo())
	h.deps.autoInstall = false
	h.deps.drainPending = func() error { return errors.New("com.agentdeck.web did not come back") }
	assert.Equal(t, exitUpdateFailed, runUnattendedUpdate(h.deps))
	assert.Contains(t, h.out.String(), "com.agentdeck.web did not come back")
}

// #2340: draining pending launch agents must never bootout a service whose
// child still holds the remote-sweep marker -- that is exactly how a
// tui-triggered run's drain killed the web daemon's sweep child mid-transfer
// and left a truncated binary on agentbox. A live sweep defers the drain
// entirely; DrainPendingRebootstrap is never called.
func TestDrainPendingLaunchAgentsUnlessSweeping_DefersToLiveSweep(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	called := false
	sweep := session.RemoteSweep{PID: 12345, StartedAt: time.Now()}
	err := drainPendingLaunchAgentsUnlessSweeping(log, func() (session.RemoteSweep, bool) {
		called = true
		return sweep, true
	})
	require.NoError(t, err)
	assert.True(t, called, "the sweep must be checked before draining")
}

// A pending launch agent that still cannot be re-registered is a loud
// failure of the run, not a silent "current".
func TestRunUnattendedUpdate_DrainFailureExits1(t *testing.T) {
	h := newUnattendedHarness(t, &update.UpdateInfo{CurrentVersion: "1.16.5", LatestVersion: "1.16.5"})
	h.deps.drainPending = func() error {
		return errors.New("com.agentdeck.web did not come back: state = waiting; run: launchctl bootout x; launchctl bootstrap y")
	}
	assert.Equal(t, exitUpdateFailed, runUnattendedUpdate(h.deps))
	assert.Contains(t, h.out.String(), "com.agentdeck.web did not come back")
}

func TestRunUnattendedUpdate_HonoursAutoInstallOff(t *testing.T) {
	h := newUnattendedHarness(t, availableInfo())
	h.deps.autoInstall = false
	assert.Equal(t, exitUpdateOK, runUnattendedUpdate(h.deps))
	assert.Equal(t, []string{"check", "drain"}, h.calls, "no install, but the pending launch agents are still retried")
	assert.Contains(t, h.out.String(), "auto_install is off in config.toml, nothing installed")
}

func TestRunUnattendedUpdate_HomebrewIsNeverRun(t *testing.T) {
	h := newUnattendedHarness(t, availableInfo())
	h.deps.detectHomebrew = func() (string, string, bool, error) {
		return "/opt/homebrew/Cellar/agent-deck/1.16.5/bin/agent-deck", "brew upgrade asheshgoplani/tap/agent-deck", true, nil
	}
	assert.Equal(t, exitUpdateHomebrew, runUnattendedUpdate(h.deps))
	assert.Equal(t, []string{"check"}, h.calls)
	assert.Contains(t, h.out.String(), "Run: brew update && brew upgrade asheshgoplani/tap/agent-deck")
}

func TestRunUnattendedUpdate_LockBusy(t *testing.T) {
	h := newUnattendedHarness(t, availableInfo())
	release, busy, err := update.AcquireUpdateLock(h.deps.lockDir, update.UpdateLockStaleAfter)
	require.NoError(t, err)
	require.False(t, busy)
	defer release()

	assert.Equal(t, exitUpdateOK, runUnattendedUpdate(h.deps))
	assert.Equal(t, []string{"check", "homebrew"}, h.calls)
	assert.Contains(t, h.out.String(), "already running")
}

func TestRunUnattendedUpdate_PreflightRefusesBeforeInstall(t *testing.T) {
	h := newUnattendedHarness(t, availableInfo())
	h.deps.preflight = func() error { return errors.New("`launchctl print gui/501` failed") }
	assert.Equal(t, exitUpdateFailed, runUnattendedUpdate(h.deps))
	assert.Equal(t, []string{"check", "homebrew"}, h.calls)
	assert.Contains(t, h.out.String(), "Refusing to install v1.17.0")
	assert.Contains(t, h.out.String(), "launchctl print gui/501")
	assert.NoFileExists(t, filepath.Join(h.deps.lockDir, update.UpdateLockFileName))
}

func TestRunUnattendedUpdate_HygieneFailureIsReported(t *testing.T) {
	h := newUnattendedHarness(t, availableInfo())
	h.deps.hygiene = func() error {
		return &update.AgentRestartError{
			Label:  "com.agentdeck.web",
			Cause:  errors.New("not running after 10s (state = waiting)"),
			Repair: []string{"launchctl bootout gui/501/com.agentdeck.web", "launchctl bootstrap gui/501 /x/com.agentdeck.web.plist"},
		}
	}
	assert.Equal(t, exitUpdateFailed, runUnattendedUpdate(h.deps))
	assert.Contains(t, h.out.String(), "Installed v1.17.0 but com.agentdeck.web did not come back: not running after 10s (state = waiting); run: launchctl bootout gui/501/com.agentdeck.web; launchctl bootstrap gui/501 /x/com.agentdeck.web.plist")
}

func TestRunUnattendedUpdate_BridgeFailureIsOnlyAWarning(t *testing.T) {
	h := newUnattendedHarness(t, availableInfo())
	h.deps.updateBridge = func() error { return errors.New("no conductor") }
	assert.Equal(t, exitUpdateOK, runUnattendedUpdate(h.deps))
	assert.Contains(t, h.out.String(), "Warning: failed to update bridge.py: no conductor")
	assert.Contains(t, h.out.String(), "✓ Updated to v1.17.0")
}

// recordingRunner is the cmd-level fake for launchctl/systemctl.
type recordingRunner struct{ calls []string }

func (r *recordingRunner) Run(argv ...string) (string, error) {
	r.calls = append(r.calls, strings.Join(argv, " "))
	return "", nil
}

func testTimerConfig(t *testing.T) update.TimerConfig {
	t.Helper()
	home := t.TempDir()
	return update.TimerConfig{
		GOOS:            "darwin",
		Exe:             "/Users/me/.local/bin/agent-deck",
		UID:             501,
		Home:            home,
		LogDir:          filepath.Join(home, "logs"),
		LaunchAgentsDir: filepath.Join(home, "LaunchAgents"),
		SystemdUserDir:  filepath.Join(home, "systemd"),
		Minute:          11,
	}
}

func TestRunTimerCommand_DryRunWritesNothing(t *testing.T) {
	cfg := testTimerConfig(t)
	r := &recordingRunner{}
	var out bytes.Buffer
	assert.Equal(t, 0, runTimerCommandWith(cfg, r, "install", true, &out))
	assert.Empty(t, r.calls)
	assert.NoFileExists(t, cfg.PlistPath())
	assert.Contains(t, out.String(), "Dry run: would install")
	assert.Contains(t, out.String(), "launchctl bootstrap gui/501 "+cfg.PlistPath())
	assert.Contains(t, out.String(), "<string>/bin/sh</string>")
}

func TestRunTimerCommand_InstallStatusUninstall(t *testing.T) {
	cfg := testTimerConfig(t)
	r := &recordingRunner{}
	var out bytes.Buffer

	assert.Equal(t, 0, runTimerCommandWith(cfg, r, "status", false, &out))
	assert.Contains(t, out.String(), "not installed")
	out.Reset()

	assert.Equal(t, 0, runTimerCommandWith(cfg, r, "install", false, &out))
	assert.FileExists(t, cfg.PlistPath())
	assert.Contains(t, out.String(), "✓ Update timer installed (launchd)")
	assert.Contains(t, out.String(), "daily at 07:11 local time")
	assert.Equal(t, []string{
		"launchctl bootout gui/501/com.agentdeck.autoupdate",
		"launchctl bootstrap gui/501 " + cfg.PlistPath(),
		"launchctl print gui/501/com.agentdeck.autoupdate",
		// #2472: the result reports the timer's state after the install
		// (a read, like the verify step before it).
		"launchctl print gui/501/com.agentdeck.autoupdate",
	}, r.calls)
	out.Reset()

	assert.Equal(t, 0, runTimerCommandWith(cfg, r, "status", false, &out))
	assert.Contains(t, out.String(), "Update timer: active (launchd)")
	out.Reset()

	r.calls = nil
	assert.Equal(t, 0, runTimerCommandWith(cfg, r, "uninstall", false, &out))
	assert.NoFileExists(t, cfg.PlistPath())
	assert.Equal(t, []string{"launchctl bootout gui/501/com.agentdeck.autoupdate"}, r.calls)
	assert.Contains(t, out.String(), "✓ Update timer removed")
	out.Reset()

	assert.Equal(t, 0, runTimerCommandWith(cfg, r, "uninstall", false, &out))
	assert.Contains(t, out.String(), "not installed; nothing to remove")
}

func TestRunTimerCommand_UnsupportedOS(t *testing.T) {
	cfg := testTimerConfig(t)
	cfg.GOOS = "windows"
	var out bytes.Buffer
	assert.Equal(t, 1, runTimerCommandWith(cfg, &recordingRunner{}, "install", false, &out))
	assert.Contains(t, out.String(), "not supported on windows")
}

// The only thing left for unattendedSweepDecision to decide, once a caller
// already knows sweep_remotes is on and there are remotes, is whether
// another sweep from this controller is still running: a running sweep is
// "deferred", not "skipped".
func TestUnattendedSweepDecision(t *testing.T) {
	two := &session.UserConfig{Remotes: map[string]session.RemoteConfig{"a": {Host: "a"}, "b": {Host: "b"}}}
	sweep := session.RemoteSweep{PID: 51055, StartedAt: time.Date(2026, 9, 19, 14, 35, 4, 0, time.Local)}

	d := unattendedSweepDecision(two, sweep, true)
	assert.True(t, d.deferred)
	assert.Contains(t, d.reason, "pid 51055")
	assert.Contains(t, d.reason, "14:35:04")

	d = unattendedSweepDecision(two, session.RemoteSweep{}, false)
	assert.Equal(t, sweepDecision{remotes: 2}, d)
}

// A run that is itself answering another controller's nudge ("nudge" or
// "nudge-fallback" trigger) must never follow up with its own remotes: the
// nudge fans out from the one controller that installed a release to the
// remotes it is configured with, not across hops.
func TestRemoteFollowUpForTrigger_NudgeTriggersDoNotFanOut(t *testing.T) {
	log := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	assert.Nil(t, remoteFollowUpForTrigger("nudge", log))
	assert.Nil(t, remoteFollowUpForTrigger("nudge-fallback", log))
	assert.NotNil(t, remoteFollowUpForTrigger("tui", log))
	assert.NotNil(t, remoteFollowUpForTrigger("timer", log))
	assert.NotNil(t, remoteFollowUpForTrigger("manual", log))
}
