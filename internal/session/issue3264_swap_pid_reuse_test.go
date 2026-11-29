package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Issue #3264 follow-up (pid reuse): the swap record lives up to a day, and a
// pid alone does not name a process. Once the process a restart started has
// exited, the OS can hand its pid to an unrelated process; a later real
// SessionEnd must then read as the exit it is, not be explained away by the
// stale record. The record therefore names the new process by pid and start
// time, and a record whose start time does not match the live pid's (or that
// has none, as an older build wrote it) does not suppress the dead hook.
func TestIssue3264_SwapRecordPIDReuseDoesNotSuppressDeadHook(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", "")
	began := time.Now().Add(-30 * time.Second)
	hookAt := began.Add(5 * time.Second)

	for _, tc := range []struct {
		name   string
		record map[string]any
	}{
		{"pid alive with another start time", map[string]any{
			"old_pid": 1 << 22, "new_pid": os.Getpid(), "new_start": "not-this-process-start", "at": began,
		}},
		{"record without a start time", map[string]any{
			"old_pid": 1 << 22, "new_pid": os.Getpid(), "at": began,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "sess-3264-reuse-" + filepath.Base(t.Name())
			MarkInstanceSpawnedForTest(id, began)
			path, err := restartTokenPath(id, ".swap.json")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(tc.record)
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			if HookDeadNotOwnProcess(id, "dead", hookAt) {
				t.Fatalf("%s: a SessionEnd after the restart was explained away by a swap record that does not name the live process", tc.name)
			}
		})
	}
}

// The record the restart writes names the live process by its real start
// time, so the old process's SessionEnd is still explained away.
func TestIssue3264_SwapRecordMatchingStartSuppressesDeadHook(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", "")
	began := time.Now().Add(-30 * time.Second)
	id := "sess-3264-reuse-match"
	MarkInstanceSpawnedForTest(id, began)
	start := restartProcessStart(os.Getpid())
	if start == "" {
		t.Fatal("setup: the test process's start time must be readable")
	}
	writeRestartFile(id, ".swap.json", restartSwap{OldPID: 1 << 22, NewPID: os.Getpid(), NewStart: start, At: began})
	if !HookDeadNotOwnProcess(id, "dead", began.Add(5*time.Second)) {
		t.Fatal("the old process's SessionEnd read as the exit of the live restarted process")
	}
}
