package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3603, review round 3: the attach return never turns a crash into
// stopped. The pane is gone after the attach; the hook file and the kept
// exit code are all that is left.
//   - exit 17 after /exit: the kept nonzero code outranks the launch's
//     clean-exit record, which the attach return keeps.
//   - a stale exit 0 on disk (a restart window bound launch 1's 0 to launch
//     2), then launch 2 crashed: an exit 0 on disk is never final.
func TestIssue3603_AttachReturnCrashNeverReadsStopped(t *testing.T) {
	cases := []struct {
		name   string
		status string
		disp   string
		code   string
	}{
		{name: "exit 17 after /exit", status: "waiting", disp: "exited", code: "17"},
		{name: "stale exit 0 then crash", status: "dead", code: "0"},
	}
	for n, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("AGENTDECK_PROFILE", "issue3603-test")
			hooksDir := session.GetHooksDir()
			if err := os.MkdirAll(hooksDir, 0o700); err != nil {
				t.Fatal(err)
			}
			instanceID := fmt.Sprintf("issue3603-r3-attach-%d", n)
			// The launch's token, as a spawn stores it (hooks/<id>.launch).
			// Written as files so this test builds on the merge base too.
			token := fmt.Sprintf("%032x", n+1)
			if err := os.WriteFile(filepath.Join(hooksDir, instanceID+".launch"), []byte(token), 0o600); err != nil {
				t.Fatal(err)
			}
			at := time.Now()
			disp := ""
			if tc.disp != "" {
				disp = fmt.Sprintf(`"exit_disposition":%q,`, tc.disp)
			}
			record := fmt.Sprintf(`{"status":%q,%s"event":"SessionEnd","ts":%d,"received_at_ns":%d,"launch_token":%q}`,
				tc.status, disp, at.Unix(), at.UnixNano(), token)
			if err := os.WriteFile(filepath.Join(hooksDir, instanceID+".json"), []byte(record), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(hooksDir, instanceID+".exitcode"), []byte(tc.code+" "+token), 0o600); err != nil {
				t.Fatal(err)
			}

			h := newAttachReturnTestHome()
			inst := session.NewInstanceWithGroupAndTool("claude", "/tmp/claude", "work", "claude")
			inst.ID = instanceID
			inst.CreatedAt = at.Add(-2 * time.Second)
			inst.Status = session.StatusWaiting
			setAttachReturnTestInstances(h, []*session.Instance{inst})
			_, _ = h.Update(statusUpdateMsg{attachedSessionID: inst.ID})
			_ = inst.UpdateStatus()
			if got := inst.GetStatusThreadSafe(); got == session.StatusStopped {
				t.Fatalf("crash read after the attach return: Status = %q, want not stopped", got)
			}
		})
	}
}
