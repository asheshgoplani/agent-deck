package session

import (
	"testing"
	"time"
)

// Issue #3603: a Claude session the user quit with /exit ended as error, so
// conductors and the fleet restarted it. The hook records that clean exit as
// "exited"; a pane that vanished after it is stopped. A real crash stays
// error: a nonzero exit code, or a SessionEnd without a clean-exit reason
// ("dead") and no exit code.
func TestClassifyTerminatedPane_Issue3603CleanExitVsCrash(t *testing.T) {
	for _, tc := range []struct {
		name         string
		exitCode     int
		haveExitCode bool
		hookStatus   string
		want         Status
	}{
		{"/exit recorded, pane gone without a code", 0, false, "exited", StatusStopped},
		{"SessionEnd without reason, zero exit", 0, true, "dead", StatusStopped},
		{"SessionEnd without reason, nonzero exit", 1, true, "dead", StatusError},
		{"SessionEnd without reason, no exit code", 0, false, "dead", StatusError},
		{"/exit recorded but the process exited nonzero", 2, true, "exited", StatusError},
		{"turn in flight when the pane vanished", 0, false, "running", StatusError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := classifyTerminatedPane(tc.exitCode, tc.haveExitCode, "claude", tc.hookStatus)
			if got != tc.want {
				t.Fatalf("classifyTerminatedPane(%d, %v, claude, %q) = %q, want %q",
					tc.exitCode, tc.haveExitCode, tc.hookStatus, got, tc.want)
			}
		})
	}
}

// The status path a dead Claude pane takes: with the clean-exit record the row
// ends stopped, which is what keeps the conductor's restart-error step away.
func TestApplyTerminatedPaneStatus_Issue3603ExitedRecordEndsStopped(t *testing.T) {
	i := &Instance{ID: "issue3603-exited", Tool: "claude", Status: StatusWaiting,
		hookStatus: "exited", hookEvent: "SessionEnd", hookLastUpdate: time.Now()}
	i.mu.Lock()
	i.applyTerminatedPaneStatus()
	got := i.Status
	i.mu.Unlock()
	if got != StatusStopped {
		t.Fatalf("Status after /exit = %q, want %q", got, StatusStopped)
	}
}

// A clean-exit record from before the newest spawn is the previous process's
// exit (the #2853 rule for "dead"): it neither decides a live pane nor turns a
// later crash of the new process into stopped.
func TestHookDeadFromEarlierSpawn_Issue3603CoversExited(t *testing.T) {
	id := "issue3603-earlier-spawn"
	began := time.Now().Add(-10 * time.Second)
	MarkInstanceSpawnedForTest(id, began)
	before := began.Add(-time.Minute)
	if !HookDeadFromEarlierSpawn(id, "exited", before) {
		t.Fatal("an exited record from before the newest spawn was taken for the new process")
	}
	if HookDeadFromEarlierSpawn(id, "exited", time.Now()) {
		t.Fatal("an exited record from after the spawn began was set aside")
	}

	i := &Instance{ID: id, Tool: "claude", Status: StatusRunning,
		hookStatus: "exited", hookEvent: "SessionEnd", hookLastUpdate: before}
	i.mu.Lock()
	i.applyTerminatedPaneStatus()
	got := i.Status
	i.mu.Unlock()
	if got != StatusError {
		t.Fatalf("Status after the new process vanished = %q, want %q (an old /exit is no evidence)", got, StatusError)
	}
}
