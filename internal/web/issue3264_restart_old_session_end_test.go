package web

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3264 parity (review F2): a restart kills the old Claude after its
// spawn began, so the old process's SessionEnd is dated after that spawn and
// the #2853 rule keeps it. The web read path (sessionstatus.Derive) must read
// it as the TUI does: while the process the restart started is alive, it is
// not the live session's exit and does not show error.
func TestRefreshSnapshotHookStatuses_Issue3264RestartOldSessionEndNotError(t *testing.T) {
	now := time.Now()
	began := now.Add(-30 * time.Second)

	exited := exec.Command("true")
	if err := exited.Run(); err != nil {
		t.Fatal(err)
	}
	gone := exited.Process.Pid

	for _, tc := range []struct {
		name   string
		newPID int
		want   session.Status
	}{
		{"restarted process alive", os.Getpid(), session.StatusWaiting},
		{"restarted process gone", gone, session.StatusError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "sess-3264-web-" + filepath.Base(t.Name())
			session.MarkInstanceSpawnedForTest(id, began)
			// The swap the restart records, in the file format it writes.
			path, err := agentpaths.EffectiveDataPath(filepath.Join("runtime", "restart-resume", id+".swap.json"), "runtime")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			// new_start is the start time the restart reads when it writes
			// the record; a pid that is gone has none.
			start, _ := tmux.ProcessStartTime(tc.newPID)
			body, _ := json.Marshal(map[string]any{"old_pid": gone, "new_pid": tc.newPID, "new_start": start, "at": began})
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}

			hooks := map[string]*session.HookStatus{
				id: {Status: "dead", Event: "SessionEnd", UpdatedAt: began.Add(5 * time.Second)},
			}
			snap := snapshotWithSession(id, "claude", session.StatusWaiting)
			refreshSnapshotHookStatusesAt(snap, hooks, now)
			if got := snap.Items[0].Session.Status; got != tc.want {
				t.Fatalf("old SessionEnd after a restart (%s): got %q want %q", tc.name, got, tc.want)
			}
		})
	}
}
