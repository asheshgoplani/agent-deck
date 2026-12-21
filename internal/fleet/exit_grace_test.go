package fleet

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Review round 2 (finding 2): Claude publishes SessionEnd in the background,
// so the /exit record of a session the sweep reaches first may still be on
// its way after the last pre-restart check. The recoverer waits for an
// unresolved Claude exit (no record of this launch's end yet), bounded by
// ExitGrace, and leaves the session alone once the clean exit lands. The
// publication here happens 200 ms in, or as soon as a restart is attempted.
func TestRecoverWaitsForLateCleanExitBeforeRestart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	assessment := downAssessment("user-exit")
	inst := assessment.Candidates[0].Instance
	hooksDir := session.GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	recordPath := filepath.Join(hooksDir, inst.ID+".json")

	restart := make(chan struct{})
	published := make(chan error, 1)
	go func() {
		select {
		case <-restart:
		case <-time.After(200 * time.Millisecond):
		}
		now := time.Now()
		record := fmt.Sprintf(`{"status":"waiting","exit_disposition":"exited","event":"SessionEnd","ts":%d,"received_at_ns":%d}`, now.Unix(), now.UnixNano())
		published <- os.WriteFile(recordPath, []byte(record), 0o600)
	}()

	rec := NewRecoverer()
	rec.StillDown = func(*session.Instance) bool { return true }
	restarted := false
	rec.Restart = func(*session.Instance) error {
		if !restarted {
			restarted = true
			close(restart)
		}
		return nil
	}
	rec.Persist = func([]*session.Instance) error { return nil }
	rec.Verify = func(*session.Instance) VerifyReport { return bootedReport() }

	sum := rec.Recover(assessment)
	if err := <-published; err != nil {
		t.Fatal(err)
	}
	if sum.Attempted != 0 || restarted {
		t.Fatalf("Attempted = %d (restart called: %v); a queued clean exit must settle before an automatic restart", sum.Attempted, restarted)
	}
	if sum.Skipped != 1 {
		t.Fatalf("Skipped = %d, want 1", sum.Skipped)
	}
}

// The wait never holds back a crash: one with a crash record is restarted
// without waiting, and one that never writes a record is restarted once the
// sweep's grace runs out.
func TestRecoverExitGraceStillRecoversCrashes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	assessment := downAssessment("crash-recorded", "crash-silent")
	hooksDir := session.GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	crashed := assessment.Candidates[0].Instance
	if err := os.WriteFile(filepath.Join(hooksDir, crashed.ID+".json"),
		[]byte(fmt.Sprintf(`{"status":"dead","event":"SessionEnd","ts":%d}`, now.Unix())), 0o600); err != nil {
		t.Fatal(err)
	}

	rec := NewRecoverer()
	rec.Spacing, rec.Jitter = 0, 0
	rec.StillDown = func(*session.Instance) bool { return true }
	// Only the grace wait sleeps in steps of exitGracePoll or less; count
	// those.
	sleptBeforeRestart := map[string]time.Duration{}
	var total time.Duration
	rec.Sleep = func(d time.Duration) {
		if d <= exitGracePoll {
			total += d
		}
	}
	var restarted []string
	rec.Restart = func(inst *session.Instance) error {
		restarted = append(restarted, inst.Title)
		sleptBeforeRestart[inst.Title] = total
		return nil
	}
	rec.Persist = func([]*session.Instance) error { return nil }
	rec.Verify = func(*session.Instance) VerifyReport { return bootedReport() }

	sum := rec.Recover(assessment)
	if sum.Attempted != 2 || len(restarted) != 2 {
		t.Fatalf("Attempted = %d, restarted %v; both crashes must be recovered", sum.Attempted, restarted)
	}
	if got := sleptBeforeRestart["crash-recorded"]; got != 0 {
		t.Fatalf("waited %v before restarting a recorded crash, want 0", got)
	}
	if got := sleptBeforeRestart["crash-silent"]; got != DefaultExitGrace {
		t.Fatalf("waited %v before restarting a crash with no record, want the grace %v", got, DefaultExitGrace)
	}
}

// A session that comes back on its own while the sweep waits for its exit
// record is not restarted: liveness is checked again after the wait.
func TestRecoverExitGraceRechecksLiveness(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	assessment := downAssessment("came-back")
	rec := NewRecoverer()
	rec.Spacing, rec.Jitter = 0, 0
	waited := false
	rec.Sleep = func(time.Duration) { waited = true }
	rec.StillDown = func(*session.Instance) bool { return !waited }
	restarted := false
	rec.Restart = func(*session.Instance) error { restarted = true; return nil }
	rec.Persist = func([]*session.Instance) error { return nil }
	rec.Verify = func(*session.Instance) VerifyReport { return bootedReport() }

	sum := rec.Recover(assessment)
	if restarted || sum.Attempted != 0 || sum.Skipped != 1 {
		t.Fatalf("restarted %v, Attempted %d, Skipped %d; a session live after the wait must be left alone", restarted, sum.Attempted, sum.Skipped)
	}
}
