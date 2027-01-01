package ui

import (
	"fmt"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestPersistPolledStatusesRecordsObservedStopAndRespectsConcurrentStop(t *testing.T) {
	profile := fmt.Sprintf("_test_tui_obs_stop_%d", time.Now().UnixNano())
	h, storage := newHeadlessHomeForTest(t, profile)
	if h.lastPersistedStatus == nil {
		h.lastPersistedStatus = make(map[string]string)
	}

	// Session 1: OpenCode running before reboot; first TUI poll observes dead pane.
	rebooted := session.NewInstance("tui-opencode-reboot", t.TempDir())
	rebooted.Tool = "opencode"
	rebooted.Status = session.StatusRunning
	rebooted.CreatedAt = time.Now().Add(-5 * time.Minute)
	t.Cleanup(rebooted.ClearObservedStop)

	// Session 2: OpenCode running when TUI loads, but CLI stops it before TUI writes.
	racedStop := session.NewInstance("tui-raced-stop", t.TempDir())
	racedStop.Tool = "opencode"
	racedStop.Status = session.StatusRunning
	racedStop.CreatedAt = time.Now().Add(-5 * time.Minute)
	t.Cleanup(racedStop.ClearObservedStop)

	all := []*session.Instance{rebooted, racedStop}
	if err := storage.SaveWithGroups(all, session.NewGroupTree(all)); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}

	// Simulate TUI poll observing both panes gone.
	_ = rebooted.UpdateStatus()
	_ = racedStop.UpdateStatus()

	// Simulate a concurrent CLI `session stop` committing StatusStopped for racedStop
	// before persistPolledStatuses writes.
	if err := storage.GetDB().WriteStatus(racedStop.ID, string(session.StatusStopped), racedStop.Tool); err != nil {
		t.Fatalf("WriteStatus racedStop: %v", err)
	}

	h.persistPolledStatuses(storage.GetDB(), all)

	if obs, allow := rebooted.ObservedStopState(); !obs || allow {
		t.Fatalf("expected TUI persistPolledStatuses to record observed-stop for rebooted OpenCode, got obs=%v allow=%v", obs, allow)
	}
	if obs, _ := racedStop.ObservedStopState(); obs {
		t.Fatal("TUI must NOT record observed-stop when DB row was already stopped by another process")
	}
}

func TestWebMutatorStartPersistsStatusAndClearsObservedStop(t *testing.T) {
	skipIfNoTmuxBinaryUI(t)
	h, storage := newHeadlessHomeForTest(t, fmt.Sprintf("_test_web_start_persist_%d", time.Now().UnixNano()))

	inst := session.NewInstance("web-start-stopped", t.TempDir())
	inst.Command = ""
	inst.Status = session.StatusStopped
	t.Cleanup(inst.ClearObservedStop)
	if err := storage.SaveWithGroups([]*session.Instance{inst}, session.NewGroupTree([]*session.Instance{inst})); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}
	if err := session.AllowAutostartOnStopped(inst.ID); err != nil {
		t.Fatalf("AllowAutostartOnStopped: %v", err)
	}
	killWebSessionOnCleanup(t, h, inst.ID)

	if err := NewWebMutator(h).StartSession(inst.ID); err != nil {
		t.Fatalf("StartSession: %v", err)
	}

	rows, err := storage.GetDB().ReadAllStatuses()
	if err != nil {
		t.Fatalf("ReadAllStatuses: %v", err)
	}
	if got := rows[inst.ID].Status; got == string(session.StatusStopped) || got == "" {
		t.Fatalf("DB status after web StartSession = %q, want non-stopped started status", got)
	}
	if obs, _ := inst.ObservedStopState(); obs {
		t.Fatal("web StartSession must clear observed-stop marker")
	}
}
