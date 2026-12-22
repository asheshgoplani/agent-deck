package fleet

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3603, review round 3: fleet never leaves a crashed session alone
// as the user's clean exit. A nonzero exit code kept for the launch outranks
// the launch's /exit record (the process crashed after the user quit), and
// an exit 0 kept on disk (an earlier build kept every code, and a restart
// window could bind launch 1's 0 to launch 2) never passes for a crash.
func TestFleetCrashNeverReadsCleanExit(t *testing.T) {
	hooksDir := session.GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(t *testing.T, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(hooksDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name   string
		record func(at time.Time, token string) string
		code   string
	}{
		{
			name: "exit 17 after /exit",
			record: func(at time.Time, token string) string {
				return fmt.Sprintf(`{"status":"waiting","exit_disposition":"exited","event":"SessionEnd","ts":%d,"received_at_ns":%d,"launch_token":%q}`,
					at.Unix(), at.UnixNano(), token)
			},
			code: "17",
		},
		{
			name: "stale exit 0, then the launch crashed",
			record: func(at time.Time, token string) string {
				return fmt.Sprintf(`{"status":"dead","event":"SessionEnd","ts":%d,"received_at_ns":%d,"launch_token":%q}`,
					at.Unix(), at.UnixNano(), token)
			},
			code: "0",
		},
	}
	for n, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inst := testInstance(fmt.Sprintf("crash-never-clean-%d", n), session.StatusWaiting)
			token := session.IssueLaunchTokenForTest(inst.ID)
			write(t, inst.ID+".json", tc.record(time.Now(), token))
			write(t, inst.ID+session.HookExitCodeSuffix, tc.code+" "+token)

			if NewDetector().CleanExit(inst) {
				t.Error("Detector reads the crash as the user's clean exit")
			}
			rec := NewRecoverer()
			if rec.CleanExit(inst) {
				t.Error("Recoverer reads the crash as the user's clean exit")
			}
			if got := rec.ExitVerdict(inst); got != session.ExitCrash {
				t.Errorf("ExitVerdict = %v, want ExitCrash (%v)", got, session.ExitCrash)
			}
		})
	}
}
