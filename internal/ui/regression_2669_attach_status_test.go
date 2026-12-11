package ui

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Regression for #2669: a CLI `session stop` commits "stopped" to the shared
// status row while this process still holds the pre-stop status in memory. The
// attach-return refresh re-evaluates the vanished pane as "error"; that write
// must not overwrite the deliberate stop (the sweep path is covered by
// TestCLIStopSurvivesHomeStatusWrite, this is the second writer).
func TestRegression_Issue2669_AttachReturnRefreshKeepsCLIStop(t *testing.T) {
	db := newClaimsTestDB(t)
	now := time.Now()
	inst := session.NewInstanceWithTool("worker", t.TempDir(), "shell")
	inst.ID = "worker"
	inst.Status = session.StatusRunning
	inst.CreatedAt = now.Add(-time.Hour)
	if err := db.SaveInstance(&statedb.InstanceRow{
		ID: "worker", Title: "worker", ProjectPath: "/p", GroupPath: "g",
		Tool: "shell", Status: "running", TmuxSession: "worker-pane",
		CreatedAt: now, LastAccessed: now,
	}); err != nil {
		t.Fatalf("SaveInstance: %v", err)
	}
	if err := db.WriteStatus("worker", "stopped", "shell"); err != nil { // the CLI stop
		t.Fatalf("WriteStatus: %v", err)
	}

	h := seamBNewHome()
	h.instances = []*session.Instance{inst}
	h.instanceByID["worker"] = inst

	h.refreshAttachedSessionStatus("worker")

	rows, err := db.ReadAllStatuses()
	if err != nil {
		t.Fatalf("ReadAllStatuses: %v", err)
	}
	if got := rows["worker"].Status; got != "stopped" {
		t.Fatalf("row status = %q, want stopped (CLI stop overwritten by attach refresh; in-memory %q)", got, inst.GetStatusThreadSafe())
	}
	if got := inst.GetStatusThreadSafe(); got != session.StatusStopped {
		t.Fatalf("in-memory status = %q, want stopped", got)
	}
}
