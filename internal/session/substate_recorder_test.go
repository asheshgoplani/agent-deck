package session

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func newRecorderTestDB(t *testing.T, ids ...string) *statedb.StateDB {
	t.Helper()
	db, err := statedb.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for n, id := range ids {
		if err := db.SaveInstance(&statedb.InstanceRow{ID: id, Title: id, ProjectPath: "/p", GroupPath: "g", Order: n, Tool: "claude", Status: "error", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func recordedSubstates(t *testing.T, db *statedb.StateDB) map[string]statedb.SessionStatusRow {
	t.Helper()
	rows, err := db.ReadSessionStatusFeed()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]statedb.SessionStatusRow{}
	for _, r := range rows {
		if r.SubstateObserved {
			out[r.ID] = r
		}
	}
	return out
}

// Issue #3220: an unchanged substate is re-confirmed at most every
// SubstateRefreshInterval; a change is written on the pass that sees it.
func TestSubstateRecorder_WritesChangesAndRefreshes(t *testing.T) {
	db := newRecorderTestDB(t, "a")
	var rec SubstateRecorder
	t0 := time.UnixMilli(1_800_000_000_000)
	pass := func(sub string, at time.Time) {
		t.Helper()
		if err := rec.Record(db, []statedb.SubstateObservation{{ID: "a", Substate: sub, At: at}}); err != nil {
			t.Fatal(err)
		}
	}
	pass("interactive-menu", t0)
	pass("interactive-menu", t0.Add(2*time.Second)) // not due
	if r := recordedSubstates(t, db)["a"]; !r.SubstateObservedAt.Equal(t0) {
		t.Fatalf("observed_at = %v, want %v (unchanged and not due)", r.SubstateObservedAt, t0)
	}
	pass("interactive-menu", t0.Add(SubstateRefreshInterval))
	if r := recordedSubstates(t, db)["a"]; !r.SubstateObservedAt.Equal(t0.Add(SubstateRefreshInterval)) || !r.SubstateChangedAt.Equal(t0) {
		t.Fatalf("refresh: row = %+v", r)
	}
	pass("idle-at-empty-prompt", t0.Add(SubstateRefreshInterval+time.Second))
	if r := recordedSubstates(t, db)["a"]; r.Substate != "idle-at-empty-prompt" {
		t.Fatalf("change not written on its pass: row = %+v", r)
	}
}

func TestSubstateRecorder_FailedWriteIsRetried(t *testing.T) {
	db := newRecorderTestDB(t, "a")
	var rec SubstateRecorder
	now := time.Now()
	obs := []statedb.SubstateObservation{{ID: "a", Substate: "interactive-menu", At: now}}
	if _, err := db.DB().Exec(`DROP TABLE session_substates`); err != nil {
		t.Fatal(err)
	}
	if err := rec.Record(db, obs); err == nil {
		t.Fatal("Record succeeded without the table")
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	obs[0].At = now.Add(time.Second)
	if err := rec.Record(db, obs); err != nil {
		t.Fatal(err)
	}
	if _, ok := recordedSubstates(t, db)["a"]; !ok {
		t.Fatal("observation lost after a failed write")
	}
}

// The notify daemon's no-TUI pass records the substates it probed, from the
// cached classification (here a terminated-pane verdict), without a capture.
func TestTransitionDaemon_RecordSubstates(t *testing.T) {
	db := newRecorderTestDB(t, "dead", "unprobed")
	dead := &Instance{ID: "dead", Tool: "claude", Status: StatusError}
	dead.terminatedPaneSubstate = SubstateProcessExited
	unprobed := &Instance{ID: "unprobed", Tool: "claude", Status: StatusError}
	d := NewTransitionDaemon()
	d.recordSubstates("default", db, map[string]*Instance{"dead": dead, "unprobed": unprobed},
		map[string]string{"dead": string(SubstateProcessExited)})
	got := recordedSubstates(t, db)
	if r, ok := got["dead"]; !ok || r.Substate != string(SubstateProcessExited) {
		t.Fatalf("dead row = %+v (recorded %v)", r, ok)
	}
	if _, ok := got["unprobed"]; ok {
		t.Fatal("recorded a session this pass did not probe")
	}
}

// F1 of the first review: a pane this process never classified has no
// substate to report, and an instance-level verdict is current as of the pass.
func TestObserveSubstate_TimeComesFromTheVerdict(t *testing.T) {
	now := time.Now()
	paned := &Instance{ID: "paned", Tool: "claude", Status: StatusWaiting}
	paned.SetTmuxSessionForTest(tmux.NewSession("observe-paned", t.TempDir()))
	if o, ok := ObserveSubstate(paned, now); ok {
		t.Fatalf("never-classified pane observed as %+v, want nothing to report", o)
	}

	dead := &Instance{ID: "dead", Tool: "claude", Status: StatusError}
	dead.SetTmuxSessionForTest(tmux.NewSession("observe-dead", t.TempDir()))
	dead.terminatedPaneSubstate = SubstateProcessExited
	if o, ok := ObserveSubstate(dead, now); !ok || o.Substate != string(SubstateProcessExited) || !o.At.Equal(now) {
		t.Fatalf("terminated pane = %+v ok=%v, want process-exited at now", o, ok)
	}

	bare := &Instance{ID: "bare", Tool: "shell", Status: StatusStopped}
	if o, ok := ObserveSubstate(bare, now); !ok || o.Substate != "" || !o.At.Equal(now) {
		t.Fatalf("no tmux session = %+v ok=%v, want none at now", o, ok)
	}
}

// An unchanged substate whose pane was not classified again is not
// re-written: observed_at keeps the classification time, so the feed's age
// grows instead of claiming a fresh look.
func TestSubstateRecorder_UnchangedClassificationIsNotRefreshed(t *testing.T) {
	db := newRecorderTestDB(t, "a")
	var rec SubstateRecorder
	t0 := time.UnixMilli(1_800_000_000_000)
	for range 3 {
		if err := rec.Record(db, []statedb.SubstateObservation{{ID: "a", Substate: "interactive-menu", At: t0}}); err != nil {
			t.Fatal(err)
		}
	}
	if r := recordedSubstates(t, db)["a"]; !r.SubstateObservedAt.Equal(t0) {
		t.Fatalf("observed_at = %v, want the classification time %v", r.SubstateObservedAt, t0)
	}
}

// Second review, F1: when an instance-level verdict (stamped with the pass
// time) clears, the pane verdict can be older and the database drops it. The
// recorder must not remember the dropped write, or the next classification
// of the same value within 30 s would be skipped and the cleared verdict
// would linger in the feed.
func TestSubstateRecorder_DroppedWriteDoesNotSuppressTheNext(t *testing.T) {
	db := newRecorderTestDB(t, "a")
	var rec SubstateRecorder
	t0 := time.UnixMilli(1_800_000_000_000)
	for _, o := range []statedb.SubstateObservation{
		{ID: "a", Substate: string(SubstateAuth401), At: t0.Add(10 * time.Second)}, // auth hold, pass time
		{ID: "a", Substate: "", At: t0},                                            // hold cleared, older pane verdict: dropped
		{ID: "a", Substate: "", At: t0.Add(15 * time.Second)},                      // pane classified again
	} {
		if err := rec.Record(db, []statedb.SubstateObservation{o}); err != nil {
			t.Fatal(err)
		}
	}
	if r := recordedSubstates(t, db)["a"]; r.Substate != "" || !r.SubstateObservedAt.Equal(t0.Add(15*time.Second)) {
		t.Fatalf("row = %+v, want the cleared verdict replaced by the re-classified pane", r)
	}
}
