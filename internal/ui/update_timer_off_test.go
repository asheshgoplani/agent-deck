package ui

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// With [updates] check_enabled = false the TUI starts no update check, but
// a daily timer installed earlier may still read another config.toml that
// allows updates. The TUI asks the timer heal once per process while off;
// in that state the heal (session.AutoEnsureUpdateTimer) only points such a
// timer at this config.toml and never checks or installs.

// offTimerSeams stubs the settings (read through *settings, so a test can
// change them), the heal (counted) and the check and updater (each fails
// the test when called).
func offTimerSeams(t *testing.T, settings *session.UpdateSettings) *int {
	t.Helper()
	prevSettings, prevHeal, prevCheck, prevRun := loadUpdateSettings, ensureUpdateTimer, checkUpdate, runUnattendedUpdate
	prevPending := pendingLaunchAgents
	t.Cleanup(func() {
		loadUpdateSettings, ensureUpdateTimer, checkUpdate, runUnattendedUpdate = prevSettings, prevHeal, prevCheck, prevRun
		pendingLaunchAgents = prevPending
	})
	heals := 0
	loadUpdateSettings = func() session.UpdateSettings { return *settings }
	ensureUpdateTimer = func(*slog.Logger) (update.TimerEnsureResult, error) {
		heals++
		return update.TimerEnsureResult{Action: update.TimerActionRepointed}, nil
	}
	checkUpdate = func(string, bool) (*update.UpdateInfo, error) {
		t.Error("an update check ran with check_enabled = false")
		return nil, nil
	}
	runUnattendedUpdate = func(context.Context, string) (string, error) {
		t.Error("the updater ran with check_enabled = false")
		return "", nil
	}
	pendingLaunchAgents = func() bool { return false }
	return &heals
}

func TestTUI_UpdatesOff_RepointsTheTimerOncePerProcess(t *testing.T) {
	settings := session.UpdateSettings{CheckEnabled: boolPtr(false)}
	heals := offTimerSeams(t, &settings)
	h := newRestartTestHome(t)
	h.autoUpdateSuppressedReason = ""

	// Startup and every tick go through periodicUpdateCheck; installs end
	// in requestUpdateCheck. The first of them starts the heal.
	cmd := h.periodicUpdateCheck(time.Now())
	if cmd == nil {
		t.Fatal("check_enabled = false: the TUI never asked the timer heal")
	}
	msg, ok := cmd().(updateTimerEnsuredMsg)
	if !ok || *heals != 1 || msg.result.Action != update.TimerActionRepointed {
		t.Fatalf("heal msg=%+v ok=%v heals=%d; want one repoint", msg, ok, *heals)
	}
	h.Update(msg)
	if h.updateCheckInFlight {
		t.Fatal("check_enabled = false: an update check is in flight")
	}

	// Once per process: no second heal, still no check.
	now := time.Now()
	for i := 0; i < 5; i++ {
		if c := h.periodicUpdateCheck(now.Add(time.Duration(i+1) * 2 * update.RecheckInterval)); c != nil {
			t.Fatalf("tick %d started more work: %T", i, c())
		}
		if c := h.requestUpdateCheck(now); c != nil {
			t.Fatalf("requestUpdateCheck %d started more work: %T", i, c())
		}
	}
	h.handleUnattendedInstallFinished(unattendedInstallFinishedMsg{version: "1.16.1"})
	if *heals != 1 || h.updateCheckInFlight {
		t.Fatalf("heals=%d inFlight=%v; want one heal and no check", *heals, h.updateCheckInFlight)
	}
}

// Turned back on in the same process: the off heal does not use up the
// normal heal that follows a check.
func TestTUI_UpdatesOffThenOn_StillGetsTheNormalHeal(t *testing.T) {
	settings := session.UpdateSettings{CheckEnabled: boolPtr(false)}
	heals := offTimerSeams(t, &settings)
	h := newRestartTestHome(t)
	h.autoUpdateSuppressedReason = ""
	cmd := h.periodicUpdateCheck(time.Now())
	if cmd == nil {
		t.Fatal("check_enabled = false: the TUI never asked the timer heal")
	}
	h.Update(cmd())

	settings = session.UpdateSettings{CheckEnabled: boolPtr(true), AutoInstall: boolPtr(false)}
	cmd = h.handleUpdateCheck(updateCheckMsg{info: &update.UpdateInfo{CurrentVersion: "1.16.0", LatestVersion: "1.16.0"}})
	if cmd == nil {
		t.Fatal("updates on again: the check result must still start the normal heal")
	}
	if _, ok := cmd().(updateTimerEnsuredMsg); !ok || *heals != 2 {
		t.Fatalf("heals=%d; want the off heal and then the normal one", *heals)
	}
}

// A test-, CI- or script-driven TUI never touches the timer, off or on.
func TestTUI_UpdatesOff_SuppressedNeverTouchesTheTimer(t *testing.T) {
	settings := session.UpdateSettings{CheckEnabled: boolPtr(false)}
	heals := offTimerSeams(t, &settings)
	h := newRestartTestHome(t)
	h.autoUpdateSuppressedReason = "running under go test"
	if cmd := h.periodicUpdateCheck(time.Now()); cmd != nil {
		t.Fatalf("suppressed TUI started work: %T", cmd())
	}
	if cmd := h.requestUpdateCheck(time.Now()); cmd != nil {
		t.Fatalf("suppressed TUI started work: %T", cmd())
	}
	if *heals != 0 || h.updateCheckInFlight {
		t.Fatalf("heals=%d inFlight=%v; want nothing", *heals, h.updateCheckInFlight)
	}
}
