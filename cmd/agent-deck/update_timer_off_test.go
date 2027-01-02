package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// With [updates] check_enabled = false nothing checks or installs, but a
// daily timer installed earlier may read another config.toml that allows
// updates (one installed before the timer carried XDG_CONFIG_HOME reads
// ~/.config/agent-deck/config.toml). Every entry point that runs while
// updates are off asks the timer heal, which then only points that timer
// at this config.toml: the TUI (internal/ui), web --no-tui, the timer's
// own run, notify-daemon start and --ensure-timer.

// offRepoint is the heal session.AutoEnsureUpdateTimer runs while updates
// are off, against the temp host (cfg, r) instead of the real init system.
func offRepoint(t *testing.T, cfg update.TimerConfig, r update.Runner, off string) func() (update.TimerEnsureResult, error) {
	t.Helper()
	return func() (update.TimerEnsureResult, error) {
		plan, err := session.PlanUpdateTimerRepoint(cfg, r, off)
		if err != nil {
			return plan.Result, err
		}
		return update.RunEnsurePlan(cfg, r, plan, slog.Default())
	}
}

// offUnattendedDeps builds the real unattended deps for trigger and
// replaces every step that could check, install or touch the host with a
// recorder. ensureTimer is left for the caller.
func offUnattendedDeps(t *testing.T, trigger string) (unattendedDeps, *[]string, *bytes.Buffer) {
	t.Helper()
	deps, closeLog := realUnattendedDeps(trigger)
	t.Cleanup(closeLog)
	calls := &[]string{}
	record := func(name string) func() error {
		return func() error { *calls = append(*calls, name); return nil }
	}
	deps.check = func() (*update.UpdateInfo, error) {
		*calls = append(*calls, "check")
		return &update.UpdateInfo{Available: true, CurrentVersion: Version, LatestVersion: "99.0.0"}, nil
	}
	deps.install = func(string, *update.FlipRecorder) error { *calls = append(*calls, "install"); return nil }
	deps.preflight = record("preflight")
	deps.hygiene = record("hygiene")
	deps.updateBridge = record("updateBridge")
	deps.drainPending = record("drainPending")
	deps.sweepRemotes = func(string) { *calls = append(*calls, "sweepRemotes") }
	deps.whatsNew = nil
	out := &bytes.Buffer{}
	deps.out = out
	return deps, calls, out
}

// The timer's own run (`update --unattended --trigger timer`) with updates
// off points the stale timer at this config.toml before it returns, and
// checks and installs nothing (before this, heals=0 and the service
// was unchanged).
func TestUnattendedUpdate_CheckDisabled_RepointsTheTimer(t *testing.T) {
	xdg, cfg, r := xdgRepointHost(t, "[updates]\ncheck_enabled = false\n")
	stale, _ := os.ReadFile(cfg.ServicePath())
	if session.TimerConfigUpdatesOff("", cfg.Home) {
		t.Fatal("setup: the stale timer's run should find updates on")
	}
	deps, calls, out := offUnattendedDeps(t, "timer")
	if deps.off == "" {
		t.Fatal("setup: check_enabled = false not seen")
	}
	heals := 0
	repoint := offRepoint(t, cfg, r, deps.off)
	deps.ensureTimer = func() (update.TimerEnsureResult, error) { heals++; return repoint() }

	if code := runUnattendedUpdate(deps); code != exitUpdateOK {
		t.Fatalf("exit %d, output %q", code, out.String())
	}
	if heals != 1 || len(*calls) != 0 {
		t.Fatalf("heals=%d calls=%v; want one heal and no check, install or other step", heals, *calls)
	}
	svc, _ := os.ReadFile(cfg.ServicePath())
	if bytes.Equal(svc, stale) || !bytes.Contains(svc, []byte(`Environment="XDG_CONFIG_HOME=`+xdg+`"`)) {
		t.Fatalf("service not pointed at %s:\n%s", xdg, svc)
	}
	if c := changingCalls(r.calls); !slices.Equal(c, []string{"systemctl --user daemon-reload"}) {
		t.Fatalf("calls %v; want only a daemon-reload", c)
	}
	if !session.TimerConfigUpdatesOff(xdg, cfg.Home) {
		t.Fatal("the timer's config.toml should now turn updates off")
	}
	if !strings.Contains(out.String(), "Automatic updates are off") || !strings.Contains(out.String(), "now reads this run's config.toml") {
		t.Fatalf("output %q; want the off line and the repoint line", out.String())
	}

	// Done: the next run leaves the unit alone.
	r.calls = nil
	deps2, calls2, _ := offUnattendedDeps(t, "timer")
	deps2.ensureTimer = offRepoint(t, cfg, r, deps2.off)
	if code := runUnattendedUpdate(deps2); code != exitUpdateOK || len(changingCalls(r.calls)) != 0 || len(*calls2) != 0 {
		t.Fatalf("second run: exit %d, host calls %v, steps %v", code, r.calls, *calls2)
	}
}

// macOS: the timer's run inside its own launchd job never rewrites or
// reloads its own plist (a bootout would kill the run itself); it leaves
// the plist as it is and the next run outside the job (TUI, web --no-tui,
// notify-daemon start, --ensure-timer) rewrites it. The same run outside
// the job does rewrite it.
func TestUnattendedUpdate_CheckDisabled_InsideTheLaunchdJobLeavesThePlist(t *testing.T) {
	for _, inTimer := range []bool{true, false} {
		name := "outside the job"
		if inTimer {
			name = "inside the job"
		}
		t.Run(name, func(t *testing.T) {
			xdg := filepath.Join(t.TempDir(), "custom-cfg")
			t.Setenv("XDG_CONFIG_HOME", xdg)
			if err := os.MkdirAll(filepath.Join(xdg, "agent-deck"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(xdg, "agent-deck", "config.toml"), []byte("[updates]\ncheck_enabled = false\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			session.ClearUserConfigCache()
			t.Cleanup(session.ClearUserConfigCache)

			cfg := testTimerConfig(t)
			t.Setenv("HOME", cfg.Home)
			if err := os.MkdirAll(cfg.LaunchAgentsDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfg.PlistPath(), cfg.LaunchdPlist(), 0o644); err != nil {
				t.Fatal(err)
			}
			stale, _ := os.ReadFile(cfg.PlistPath())
			cfg.ConfigHome = xdg
			cfg.InTimer = inTimer
			r := &cannedRunner{}

			deps, calls, out := offUnattendedDeps(t, "timer")
			deps.ensureTimer = offRepoint(t, cfg, r, deps.off)
			if code := runUnattendedUpdate(deps); code != exitUpdateOK || len(*calls) != 0 {
				t.Fatalf("exit %d steps %v output %q", code, *calls, out.String())
			}
			plist, _ := os.ReadFile(cfg.PlistPath())
			var launchctl []string
			for _, c := range r.calls {
				if strings.Contains(c, "bootout") || strings.Contains(c, "bootstrap") {
					launchctl = append(launchctl, c)
				}
			}
			backups, _ := filepath.Glob(cfg.PlistPath() + ".bak-agentdeck-*")
			if inTimer {
				if !bytes.Equal(plist, stale) || len(launchctl) != 0 || len(backups) != 0 {
					t.Fatalf("inside the job: plist changed=%v launchctl=%v backups=%v", !bytes.Equal(plist, stale), launchctl, backups)
				}
				return
			}
			if !bytes.Contains(plist, []byte(xdg)) || len(launchctl) != 2 || len(backups) != 1 {
				t.Fatalf("outside the job: plist carries %s=%v launchctl=%v backups=%v", xdg, bytes.Contains(plist, []byte(xdg)), launchctl, backups)
			}
		})
	}
}

// notify-daemon start with updates off: one heal, which with the real
// repoint points the stale timer at this config.toml; the daemon's
// installer (asked separately) never checks while off.
func TestNotifyDaemonStart_UpdatesOffRepointsOnce(t *testing.T) {
	xdg, cfg, r := xdgRepointHost(t, "[updates]\ncheck_enabled = false\n")
	off := session.AutomaticUpdatesOff()
	if off == "" {
		t.Fatal("setup: check_enabled = false not seen")
	}
	repoint := offRepoint(t, cfg, r, off)
	var calls atomic.Int32
	healed := make(chan struct{}, 4)
	prev := daemonEnsureUpdateTimer
	daemonEnsureUpdateTimer = func(*slog.Logger) (update.TimerEnsureResult, error) {
		calls.Add(1)
		defer func() { healed <- struct{}{} }()
		return repoint()
	}
	t.Cleanup(func() { daemonEnsureUpdateTimer = prev })

	// The real timer heal only. The start is built from the parts named
	// here, so the settle and the queued-send recovery, which works on the
	// process environment, do not run.
	start := notifyDaemonStart{
		watchVersion:        func(context.Context, context.CancelFunc) {},
		headlessAutoInstall: func(context.Context) {},
		healUpdateTimer:     realNotifyDaemonStart().healUpdateTimer,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start.begin(ctx, cancel)
	select {
	case <-healed:
	case <-time.After(5 * time.Second):
		t.Fatal("the daemon start never asked the timer heal")
	}
	time.Sleep(100 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("heals=%d; want one per daemon start", n)
	}
	svc, _ := os.ReadFile(cfg.ServicePath())
	if !bytes.Contains(svc, []byte(`Environment="XDG_CONFIG_HOME=`+xdg+`"`)) {
		t.Fatalf("service not pointed at %s:\n%s", xdg, svc)
	}
}
