package session

import (
	"log/slog"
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
