package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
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
	if inst := newHeadlessAutoInstaller("/bin/agent-deck", notBrew); inst != nil {
		checks, installs := runHeadlessInstaller(t, inst, 300*time.Millisecond, 0)
		if checks != 0 || installs != 0 {
			t.Fatalf("check_enabled = false: %d checks, %d installs; want none", checks, installs)
		}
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
				deps.install = func(string) error { calls = append(calls, "install"); return nil }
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
				if !tc.wantCheck && len(calls) != 0 {
					t.Fatalf("check_enabled = false: calls=%v, want none", calls)
				}
			}
		})
	}
}
