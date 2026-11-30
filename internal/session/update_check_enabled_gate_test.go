package session

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/update"
)

// [updates] check_enabled = false turns off every automatic update path.
// These cover the two that live in this package: the timer install/heal
// (run by the notify daemon at start, the TUI and `update --unattended`)
// and the remote sweep at TUI startup.

func TestAutoEnsureUpdateTimer_CheckDisabledSkips(t *testing.T) {
	ran := 0
	prevSettings, prevSuppressed, prevEnsure := updateTimerSettings, updateTimerSuppressed, ensureUpdateTimerOnHost
	t.Cleanup(func() {
		updateTimerSettings, updateTimerSuppressed, ensureUpdateTimerOnHost = prevSettings, prevSuppressed, prevEnsure
	})
	ensureUpdateTimerOnHost = func(*slog.Logger) (update.TimerEnsureResult, error) {
		ran++
		return update.TimerEnsureResult{Action: update.TimerActionInstalled}, nil
	}
	updateTimerSuppressed = func() string { return "" }
	on := true
	updateTimerSettings = func() UpdateSettings {
		return UpdateSettings{CheckEnabled: boolPtr(false), ManageTimer: &on}
	}
	res, err := AutoEnsureUpdateTimer(nil)
	if err != nil || ran != 0 || res.Action != update.TimerActionSkipped || !strings.Contains(res.Reason, "check_enabled = false") {
		t.Fatalf("check_enabled = false: res=%+v err=%v ran=%d, want a skip naming check_enabled and no timer work", res, err, ran)
	}

	updateTimerSettings = func() UpdateSettings { return UpdateSettings{CheckEnabled: boolPtr(true), ManageTimer: &on} }
	if res, _ := AutoEnsureUpdateTimer(nil); res.Action != update.TimerActionInstalled || ran != 1 {
		t.Fatalf("check_enabled = true: res=%+v ran=%d, want the timer ensured", res, ran)
	}
}

func TestShouldAutoUpdateRemotes_CheckDisabled(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	off := UpdateSettings{AutoUpdateRemotes: boolPtr(true), CheckEnabled: boolPtr(false), CheckIntervalHours: 24}
	if ShouldAutoUpdateRemotes(off, 3, time.Time{}, "", "1.16.42", now) {
		t.Fatal("check_enabled = false must stop the unattended remote sweep")
	}
	on := UpdateSettings{AutoUpdateRemotes: boolPtr(true), CheckEnabled: boolPtr(true), CheckIntervalHours: 24}
	if !ShouldAutoUpdateRemotes(on, 3, time.Time{}, "", "1.16.42", now) {
		t.Fatal("check_enabled = true keeps the sweep")
	}
}

// writeGateConfig points HOME at a fresh temp dir; body == "" leaves
// config.toml missing.
func writeGateConfig(t *testing.T, body string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	if body != "" {
		dir := filepath.Join(home, ".config", "agent-deck")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
}

// A config.toml that does not parse may hold check_enabled = false, so the
// gate fails closed: no automatic check or install until it parses again.
// A missing file is the default (checks on).
func TestAutomaticUpdatesOff_UnreadableConfigFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		wantOff    bool
	}{
		{"broken elsewhere", "[updates]\ncheck_enabled = false\n\n[ui]\nbroken = = 1\n", true},
		{"quoted false", "[updates]\ncheck_enabled = \"false\"\n", true},
		{"capital False", "[updates]\ncheck_enabled = False\n", true},
		{"zero", "[updates]\ncheck_enabled = 0\n", true},
		{"missing file", "", false},
		{"valid true", "[updates]\ncheck_enabled = true\n", false},
		{"valid false", "[updates]\ncheck_enabled = false\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeGateConfig(t, tc.body)
			reason := AutomaticUpdatesOff()
			if (reason != "") != tc.wantOff {
				t.Fatalf("gate = %q, want off=%v", reason, tc.wantOff)
			}
			if got := GetUpdateSettings().AutomaticUpdatesOff(); got != reason {
				t.Fatalf("settings gate = %q, package gate = %q; want the same", got, reason)
			}
			if _, err := LoadUserConfig(); err != nil && !strings.Contains(reason, "config.toml") {
				t.Fatalf("unreadable config: reason %q should name config.toml", reason)
			}
		})
	}
}
