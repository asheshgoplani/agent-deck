package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// [updates] check_enabled = false must stop every automatic update check
// and install. Nothing here touches the network: the check and install
// steps are stubs that only count calls.

// writeUpdatesConfig points HOME at a fresh temp dir holding config.toml.
func writeUpdatesConfig(t *testing.T, body string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	dir := filepath.Join(home, ".config", "agent-deck")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
}

// runHeadlessInstaller runs inst with counting stubs until want checks
// were seen or the deadline passes, and returns the counts.
func runHeadlessInstaller(t *testing.T, inst *update.Installer, wait time.Duration, want int32) (checks, installs int32) {
	t.Helper()
	var c, i atomic.Int32
	inst.Interval = 5 * time.Millisecond
	inst.Check = func() (*update.UpdateInfo, error) {
		c.Add(1)
		return &update.UpdateInfo{Available: true, CurrentVersion: Version, LatestVersion: "99.0.0"}, nil
	}
	inst.Install = func(context.Context, string, string) (string, error) {
		i.Add(1)
		return "", nil
	}
	inst.Pending = func() bool { return false }
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); inst.Run(ctx) }()
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) && (want == 0 || c.Load() < want) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	wg.Wait()
	return c.Load(), i.Load()
}

// The installer built here is what both `web --no-tui` (main.go) and the
// notify daemon (notify_daemon_cmd.go, startHeadlessAutoInstall) run.
func TestHeadlessAutoInstaller_CheckDisabled_NeverChecks(t *testing.T) {
	stubHeadlessSuppression(t, "")
	notBrew := func() bool { return false }

	writeUpdatesConfig(t, "[updates]\ncheck_enabled = false\n")
	// The installer is always built; the gate is asked on every tick so a
	// later change to check_enabled applies without a restart.
	inst0 := newHeadlessAutoInstaller("/bin/agent-deck", notBrew)
	if inst0 == nil {
		t.Fatal("newHeadlessAutoInstaller returned nil; the off case would not be exercised")
	}
	if checks, installs := runHeadlessInstaller(t, inst0, 300*time.Millisecond, 0); checks != 0 || installs != 0 {
		t.Fatalf("check_enabled = false: %d checks, %d installs; want none", checks, installs)
	}

	writeUpdatesConfig(t, "[updates]\ncheck_enabled = true\n")
	inst := newHeadlessAutoInstaller("/bin/agent-deck", notBrew)
	if inst == nil {
		t.Fatal("check_enabled = true must build an installer")
	}
	if checks, _ := runHeadlessInstaller(t, inst, 5*time.Second, 1); checks == 0 {
		t.Fatal("check_enabled = true: the installer never checked")
	}
}

// The daily timer runs `update --unattended --trigger timer`; a controller's
// nudge runs `update --check-now`. Both go through runUnattendedUpdate.
func TestUnattendedUpdate_CheckDisabled_DoesNothing(t *testing.T) {
	for _, trigger := range []string{"timer", "nudge"} {
		t.Run(trigger, func(t *testing.T) {
			for _, tc := range []struct {
				config    string
				wantCheck bool
			}{
				{"[updates]\ncheck_enabled = false\n", false},
				{"[updates]\ncheck_enabled = true\n", true},
			} {
				writeUpdatesConfig(t, tc.config)
				deps, closeLog := realUnattendedDeps(trigger)
				var calls []string
				record := func(name string) func() error {
					return func() error { calls = append(calls, name); return nil }
				}
				deps.check = func() (*update.UpdateInfo, error) {
					calls = append(calls, "check")
					return &update.UpdateInfo{Available: false, CurrentVersion: Version, LatestVersion: Version}, nil
				}
				deps.install = func(string, *update.FlipRecorder) error { calls = append(calls, "install"); return nil }
				deps.ensureTimer = func() (update.TimerEnsureResult, error) {
					calls = append(calls, "ensureTimer")
					return update.TimerEnsureResult{Action: update.TimerActionNone}, nil
				}
				deps.preflight = record("preflight")
				deps.hygiene = record("hygiene")
				deps.updateBridge = record("updateBridge")
				deps.drainPending = record("drainPending")
				deps.sweepRemotes = func(string) { calls = append(calls, "sweepRemotes") }
				deps.whatsNew = nil
				var out bytes.Buffer
				deps.out = &out
				code := runUnattendedUpdate(deps)
				closeLog()
				if code != exitUpdateOK {
					t.Fatalf("%q: exit %d, want %d (output %q)", tc.config, code, exitUpdateOK, out.String())
				}
				checked := slices.Contains(calls, "check")
				if checked != tc.wantCheck {
					t.Fatalf("%q: calls=%v, want check=%v (output %q)", tc.config, calls, tc.wantCheck, out.String())
				}
				// Off: the only step is the timer heal, which then only
				// points a timer reading another config.toml here.
				if !tc.wantCheck && !slices.Equal(calls, []string{"ensureTimer"}) {
					t.Fatalf("check_enabled = false: calls=%v, want only the timer heal", calls)
				}
			}
		})
	}
}

// A config.toml that does not parse may hold check_enabled = false: the
// headless installer (web --no-tui, notify-daemon) must not check then.
func TestHeadlessAutoInstaller_UnreadableConfig_NeverChecks(t *testing.T) {
	stubHeadlessSuppression(t, "")
	notBrew := func() bool { return false }
	writeUpdatesConfig(t, "[updates]\ncheck_enabled = false\n\n[ui]\nbroken = = 1\n")
	inst := newHeadlessAutoInstaller("/bin/agent-deck", notBrew)
	if inst == nil {
		t.Fatal("newHeadlessAutoInstaller returned nil; the unreadable case would not be exercised")
	}
	if checks, installs := runHeadlessInstaller(t, inst, 300*time.Millisecond, 0); checks != 0 || installs != 0 {
		t.Fatalf("unreadable config.toml: %d checks, %d installs; want none", checks, installs)
	}
}

// `update --ensure-timer` (the automatic heal, also run on a remote by
// `remote update`) asks the gate; the explicit --install-timer does not.
func TestEnsureTimer_CheckDisabledSkips(t *testing.T) {
	writeUpdatesConfig(t, "[updates]\ncheck_enabled = false\n")
	opts := timerCommandOptions{ManageTimer: true}
	cfg := linuxTestTimerConfig(t)
	r := &cannedRunner{}
	var out bytes.Buffer
	if code := runTimerCommandOpts(cfg, r, "ensure", opts, &out); code != 0 {
		t.Fatalf("ensure: exit %d, want 0 (output %q)", code, out.String())
	}
	if !strings.Contains(out.String(), update.ChecksDisabledReason) || len(r.calls) != 0 {
		t.Fatalf("ensure with check_enabled = false: output %q, calls %v; want a skip naming check_enabled and no init-system calls", out.String(), r.calls)
	}
	if _, err := os.Stat(cfg.TimerPath()); err == nil {
		t.Fatal("ensure with check_enabled = false wrote the timer unit")
	}

	writeUpdatesConfig(t, "[updates]\ncheck_enabled = true\n")
	opts = timerCommandOptions{DryRun: true, ManageTimer: true}
	out.Reset()
	r = &cannedRunner{}
	if code := runTimerCommandOpts(cfg, r, "ensure", opts, &out); code != 0 || !strings.Contains(out.String(), "Dry run") {
		t.Fatalf("ensure with check_enabled = true: exit %d, output %q; want the timer planned", code, out.String())
	}
}

// The daily timer's `update --unattended` with check_enabled = false in a
// config dir it cannot search: it must not check or install (the config
// may say off, so the gate stays closed); it only asks the timer heal.
func TestUnattendedUpdate_UnsearchableConfigDir_DoesNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	writeUpdatesConfig(t, "[updates]\ncheck_enabled = false\n")
	dir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "agent-deck")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	session.ClearUserConfigCache()

	deps, closeLog := realUnattendedDeps("timer")
	var calls []string
	record := func(name string) func() error {
		return func() error { calls = append(calls, name); return nil }
	}
	deps.check = func() (*update.UpdateInfo, error) {
		calls = append(calls, "check")
		return &update.UpdateInfo{Available: true, CurrentVersion: Version, LatestVersion: "99.0.0"}, nil
	}
	deps.install = func(string, *update.FlipRecorder) error { calls = append(calls, "install"); return nil }
	deps.ensureTimer = func() (update.TimerEnsureResult, error) {
		calls = append(calls, "ensureTimer")
		return update.TimerEnsureResult{Action: update.TimerActionNone}, nil
	}
	deps.preflight = record("preflight")
	deps.hygiene = record("hygiene")
	deps.updateBridge = record("updateBridge")
	deps.drainPending = record("drainPending")
	deps.sweepRemotes = func(string) { calls = append(calls, "sweepRemotes") }
	deps.whatsNew = nil
	var out bytes.Buffer
	deps.out = &out
	code := runUnattendedUpdate(deps)
	closeLog()
	// The only step is the timer heal: with the gate closed it only points
	// a timer that reads another, updates-on config.toml here.
	if code != exitUpdateOK || !slices.Equal(calls, []string{"ensureTimer"}) {
		t.Fatalf("unsearchable config dir: exit %d calls=%v (output %q); want exit %d and only the timer heal", code, calls, out.String(), exitUpdateOK)
	}
	if !strings.Contains(out.String(), "config.toml") {
		t.Fatalf("output %q should say config.toml could not be read", out.String())
	}
}
