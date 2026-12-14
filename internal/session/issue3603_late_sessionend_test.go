package session

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3603 rework. Claude runs its SessionEnd hook in the background, so
// the record of a /exit can land after the pane is gone. Every test below
// uses only the hook file the handler writes ("status" plus the optional
// "exit_disposition") and APIs that exist on the merge base.

// cleanExitRecord is the hook file a Claude /exit writes: the legacy status
// "waiting" and the disposition "exited", dated to the nanosecond.
func cleanExitRecord(at time.Time) string {
	return fmt.Sprintf(`{"status":"waiting","exit_disposition":"exited","event":"SessionEnd","ts":%d,"received_at_ns":%d}`,
		at.Unix(), at.UnixNano())
}

// absentClaudeRow is a Claude row whose tmux session the (seeded, empty)
// listing lacks, so UpdateStatus judges it without forking tmux.
func absentClaudeRow(t *testing.T, id string, status Status) *Instance {
	t.Helper()
	tmux.SeedSessionCacheForTest(t)
	return &Instance{
		ID:          id,
		Tool:        "claude",
		Status:      status,
		CreatedAt:   time.Now().Add(-time.Hour),
		tmuxSession: &tmux.Session{Name: "agentdeck_" + id, SocketName: tmux.DefaultSocketName()},
	}
}

// Losing order, TUI: the attach return (or any pass) judged the gone pane
// before the background SessionEnd landed, so the row is error. The record
// then arrives through the watcher; the next pass must reopen the verdict
// instead of keeping error for the confirmed-ghost interval.
func TestIssue3603_LateCleanExitThroughWatcherReopensError(t *testing.T) {
	isolatedHomeDir(t)
	id := "issue3603-late-watcher"
	i := absentClaudeRow(t, id, StatusError)
	if err := i.UpdateStatus(); err != nil {
		t.Fatal(err)
	}
	if got := i.GetStatusThreadSafe(); got != StatusError {
		t.Fatalf("before the hook: Status = %q, want %q (no record yet)", got, StatusError)
	}

	now := time.Now()
	writeHookFileForTest(t, id, cleanExitRecord(now))
	hs := readHookStatusFile(id)
	if hs == nil {
		t.Fatal("hook file not readable")
	}
	i.UpdateHookStatus(hs)
	if err := i.UpdateStatus(); err != nil {
		t.Fatal(err)
	}
	if got := i.GetStatusThreadSafe(); got != StatusStopped {
		t.Fatalf("after the late /exit record: Status = %q, want %q", got, StatusStopped)
	}
}

// Losing order, daemon or CLI: nothing delivers the record to the instance
// (the daemon applies hooks only to live rows). The recheck of a confirmed
// ghost reads the file and reopens the verdict.
func TestIssue3603_LateCleanExitOnDiskReopensConfirmedGhost(t *testing.T) {
	isolatedHomeDir(t)
	id := "issue3603-late-disk"
	i := absentClaudeRow(t, id, StatusError)
	i.lastErrorCheck = time.Now().Add(-time.Minute) // confirmed ghost, recheck due
	writeHookFileForTest(t, id, cleanExitRecord(time.Now()))

	if err := i.UpdateStatus(); err != nil {
		t.Fatal(err)
	}
	if got := i.GetStatusThreadSafe(); got != StatusStopped {
		t.Fatalf("confirmed ghost with a clean-exit record on disk: Status = %q, want %q", got, StatusStopped)
	}
}

// The file is read at the decision itself: an instance holding an older
// cached hook ("running", from before /exit) and an instance holding none
// both end stopped when the file holds the clean exit.
func TestIssue3603_AbsentPaneReadsCleanExitFromDisk(t *testing.T) {
	for _, tc := range []struct {
		name       string
		hookStatus string
	}{
		{"older cached running hook", "running"},
		{"no cached hook (file only)", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolatedHomeDir(t)
			id := "issue3603-disk-" + map[string]string{"running": "cached", "": "fileonly"}[tc.hookStatus]
			i := absentClaudeRow(t, id, StatusError)
			if tc.hookStatus != "" {
				i.hookStatus, i.hookEvent, i.hookLastUpdate = tc.hookStatus, "UserPromptSubmit", time.Now().Add(-time.Minute)
			}
			writeHookFileForTest(t, id, cleanExitRecord(time.Now()))
			if err := i.UpdateStatus(); err != nil {
				t.Fatal(err)
			}
			if got := i.GetStatusThreadSafe(); got != StatusStopped {
				t.Fatalf("Status = %q, want %q", got, StatusStopped)
			}
		})
	}
}

// A verdict from a known nonzero exit code is not reopened by a late record.
func TestIssue3603_LateCleanExitDoesNotReopenKnownExitCode(t *testing.T) {
	isolatedHomeDir(t)
	id := "issue3603-known-code"
	i := &Instance{ID: id, Tool: "claude", Status: StatusRunning,
		tmuxSession:               &tmux.Session{Name: "agentdeck_" + id, SocketName: tmux.DefaultSocketName()},
		paneDeadExitStatusForTest: func() (int, bool) { return 3, true }}
	i.mu.Lock()
	i.applyTerminatedPaneStatus()
	i.lastErrorCheck = time.Now()
	i.mu.Unlock()
	if i.Status != StatusError {
		t.Fatalf("exit 3: Status = %q, want error", i.Status)
	}
	writeHookFileForTest(t, id, cleanExitRecord(time.Now()))
	i.UpdateHookStatus(readHookStatusFile(id))
	if i.lastErrorCheck.IsZero() {
		t.Fatal("a late record reopened a verdict that came from exit code 3")
	}
}

// /clear and /resume end the conversation, not the process. A pane gone
// after one is a crash, not a stop, whether the record came through the
// watcher (in memory) or is only on disk next to an older Stop.
func TestIssue3603_CrashAfterClearOrResumeIsError(t *testing.T) {
	t.Run("record in memory", func(t *testing.T) {
		isolatedHomeDir(t)
		i := &Instance{ID: "issue3603-clear-mem", Tool: "claude", Status: StatusWaiting,
			hookStatus: "waiting", hookEvent: "SessionEnd", hookLastUpdate: time.Now()}
		i.mu.Lock()
		i.applyTerminatedPaneStatus()
		got := i.Status
		i.mu.Unlock()
		if got != StatusError {
			t.Fatalf("crash after /clear: Status = %q, want %q", got, StatusError)
		}
	})
	t.Run("record on disk, older Stop in memory", func(t *testing.T) {
		isolatedHomeDir(t)
		id := "issue3603-clear-disk"
		now := time.Now()
		writeHookFileForTest(t, id, fmt.Sprintf(
			`{"status":"dead","exit_disposition":"conversation_switch","event":"SessionEnd","ts":%d,"received_at_ns":%d}`,
			now.Unix(), now.UnixNano()))
		i := &Instance{ID: id, Tool: "claude", Status: StatusWaiting,
			hookStatus: "waiting", hookEvent: "Stop", hookLastUpdate: now.Add(-time.Minute)}
		i.mu.Lock()
		i.applyTerminatedPaneStatus()
		got := i.Status
		i.mu.Unlock()
		if got != StatusError {
			t.Fatalf("crash after /resume: Status = %q, want %q", got, StatusError)
		}
	})
}

// A restart that begins in the same wall-clock second as the previous
// process's /exit: the record's nanosecond receipt time tells the two apart.
// Only a record received after the newest spawn began is this process's
// clean exit; an earlier one, or a same-second one with no receipt time, is
// not proof, and the new process's death stays error.
func TestIssue3603_SameSecondSpawnBindsCleanExitToLaunch(t *testing.T) {
	sec := time.Now().Add(-30 * time.Second).Truncate(time.Second)
	began := sec.Add(800 * time.Millisecond)
	for _, tc := range []struct {
		name string
		body string
		want Status
	}{
		{"received after the spawn began", cleanExitRecord(sec.Add(900 * time.Millisecond)), StatusStopped},
		{"received 600ms before the spawn, same second", cleanExitRecord(sec.Add(200 * time.Millisecond)), StatusError},
		{"same second, no receipt time", fmt.Sprintf(
			`{"status":"waiting","exit_disposition":"exited","event":"SessionEnd","ts":%d}`, sec.Unix()), StatusError},
		{"later second, no receipt time", fmt.Sprintf(
			`{"status":"waiting","exit_disposition":"exited","event":"SessionEnd","ts":%d}`, sec.Unix()+1), StatusStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolatedHomeDir(t)
			id := "issue3603-samesec-" + strings.NewReplacer(" ", "-", ",", "").Replace(tc.name)
			MarkInstanceSpawnedForTest(id, began)
			writeHookFileForTest(t, id, tc.body)
			i := &Instance{ID: id, Tool: "claude", Status: StatusRunning}
			i.mu.Lock()
			i.applyTerminatedPaneStatus()
			got := i.Status
			i.mu.Unlock()
			if got != tc.want {
				t.Fatalf("Status = %q, want %q", got, tc.want)
			}
		})
	}
}

// The new file keeps a status an older reader understands. Merge-base
// readers ignore exit_disposition, so the record is read by its status alone.
func TestIssue3603_HookFileReadBack(t *testing.T) {
	isolatedHomeDir(t)
	now := time.Now()
	writeHookFileForTest(t, "issue3603-rb-exit", cleanExitRecord(now))
	writeHookFileForTest(t, "issue3603-rb-clear", fmt.Sprintf(
		`{"status":"dead","exit_disposition":"conversation_switch","event":"SessionEnd","ts":%d}`, now.Unix()))
	if hs := readHookStatusFile("issue3603-rb-exit"); hs == nil || hs.Status != "exited" {
		t.Fatalf("clean exit read back as %+v, want status exited", hs)
	}
	if hs := readHookStatusFile("issue3603-rb-clear"); hs == nil || hs.Status != "waiting" || hs.Event != "SessionEnd" {
		t.Fatalf("/clear read back as %+v, want waiting from SessionEnd", hs)
	}
}
