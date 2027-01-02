package session

import (
	"testing"
	"time"
)

func TestObservedStop_RoundTripAndGenerationBinding(t *testing.T) {
	inst := &Instance{ID: "observed-stop-roundtrip", Title: "opencode-desk", Tool: "opencode", Status: StatusRunning}
	t.Cleanup(inst.ClearObservedStop)

	if obs, allow := inst.ObservedStopState(); obs || allow {
		t.Fatalf("fresh instance must fail closed: obs=%v allow=%v", obs, allow)
	}

	gen := SpawnGeneration(inst.ID)
	inst.RecordObservedStop(gen)

	// Separate Instance struct models a fresh CLI process reading the sidecar.
	other := &Instance{ID: inst.ID, Tool: "opencode", Status: StatusStopped}
	obs, allow := other.ObservedStopState()
	if !obs || allow {
		t.Fatalf("expected observed=true allowCleanExit=false across processes, got obs=%v allow=%v", obs, allow)
	}

	// Advancing the spawn generation invalidates any prior start's record and
	// clears the sidecar, so a later stop — even from an older binary — stays off.
	recordInstanceSpawn(inst.ID)
	if obs, allow := other.ObservedStopState(); obs || allow {
		t.Fatalf("expected spawn generation advance to invalidate observed-stop, got obs=%v allow=%v", obs, allow)
	}

	// A stale probe from the old generation cannot write a valid marker.
	inst.RecordObservedStop(gen)
	if obs, _ := other.ObservedStopState(); obs {
		t.Fatal("stale-generation RecordObservedStop must be ignored")
	}

	// A stale record written directly on disk for an old generation fails closed.
	if err := writeObservedStopRecord(ObservedStopRecord{
		InstanceID: inst.ID,
		SpawnGen:   gen,
		Timestamp:  time.Now().Unix(),
	}); err != nil {
		t.Fatalf("writeObservedStopRecord: %v", err)
	}
	if obs, _ := other.ObservedStopState(); obs {
		t.Fatal("stale-generation record on disk must fail closed")
	}
}

func TestObservedStop_KillMarkStoppedAndLaunchClear(t *testing.T) {
	inst := &Instance{ID: "observed-stop-clear", Title: "desk", Tool: "opencode", Status: StatusStopped}
	t.Cleanup(inst.ClearObservedStop)

	if err := AllowAutostartOnStopped(inst.ID); err != nil {
		t.Fatalf("AllowAutostartOnStopped: %v", err)
	}
	if obs, allow := inst.ObservedStopState(); !obs || !allow {
		t.Fatalf("expected obs=true allow=true after AllowAutostartOnStopped, got %v %v", obs, allow)
	}
	if err := inst.Kill(); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if obs, _ := inst.ObservedStopState(); obs {
		t.Fatal("Kill must clear observed-stop / enable-override marker")
	}

	if err := AllowAutostartOnStopped(inst.ID); err != nil {
		t.Fatalf("AllowAutostartOnStopped (2): %v", err)
	}
	inst.MarkStopped()
	if obs, _ := inst.ObservedStopState(); obs {
		t.Fatal("MarkStopped must clear observed-stop / enable-override marker")
	}

	inst.RecordObservedStop(SpawnGeneration(inst.ID))
	inst.commitLaunchToken()
	if obs, _ := inst.ObservedStopState(); obs {
		t.Fatal("commitLaunchToken must clear observed-stop marker")
	}
}

func TestObservedStop_RejectsInvalidIDs(t *testing.T) {
	for _, id := range []string{"", "   ", ".", "..", "a/b", `a\b`} {
		inst := &Instance{ID: id}
		inst.RecordObservedStop(0)
		if obs, allow := inst.ObservedStopState(); obs || allow {
			t.Fatalf("invalid id %q must fail closed: obs=%v allow=%v", id, obs, allow)
		}
		if err := AllowAutostartOnStopped(id); err == nil {
			t.Fatalf("AllowAutostartOnStopped(%q) unexpectedly succeeded", id)
		}
		inst.ClearObservedStop()
	}
	var nilInst *Instance
	nilInst.RecordObservedStop(0)
	if obs, allow := nilInst.ObservedStopState(); obs || allow {
		t.Fatalf("nil instance must fail closed: obs=%v allow=%v", obs, allow)
	}
}

func TestTransitionDaemonRecordsObservedStopOnlyOnObservedTransition(t *testing.T) {
	profile := "observed-stop-daemon"
	storage, err := OpenStorage(profile, MayCreateProfile)
	if err != nil {
		t.Fatalf("OpenStorage: %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })

	// 1. OpenCode session running before reboot (pane gone): daemon observes end
	//    and writes StatusStopped + observed-stop mark.
	rebooted := NewInstance("opencode-rebooted", t.TempDir())
	rebooted.Tool = "opencode"
	rebooted.Status = StatusRunning
	rebooted.CreatedAt = time.Now().Add(-5 * time.Minute)
	t.Cleanup(rebooted.ClearObservedStop)

	// 2. Session already StatusStopped in DB (e.g. stopped by an older binary):
	//    daemon must NOT write an observed-stop mark.
	olderStopped := NewInstance("older-binary-stop", t.TempDir())
	olderStopped.Tool = "opencode"
	olderStopped.Status = StatusStopped
	olderStopped.CreatedAt = time.Now().Add(-5 * time.Minute)
	t.Cleanup(olderStopped.ClearObservedStop)

	all := []*Instance{rebooted, olderStopped}
	if err := storage.SaveWithGroups(all, NewGroupTree(all)); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}

	d := NewTransitionDaemon()
	_ = d.syncProfile(profile)

	rows, err := storage.GetDB().ReadAllStatuses()
	if err != nil {
		t.Fatalf("ReadAllStatuses: %v", err)
	}
	if got := rows[rebooted.ID].Status; got != string(StatusStopped) {
		t.Fatalf("rebooted DB status = %q, want %q", got, StatusStopped)
	}
	if obs, allow := rebooted.ObservedStopState(); !obs || allow {
		t.Fatalf("expected daemon to record observed-stop for rebooted OpenCode, got obs=%v allow=%v", obs, allow)
	}
	if obs, _ := olderStopped.ObservedStopState(); obs {
		t.Fatal("daemon must NOT write observed-stop for session already stopped in DB")
	}
}
