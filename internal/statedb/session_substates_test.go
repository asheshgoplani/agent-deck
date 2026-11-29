package statedb

import (
	"path/filepath"
	"testing"
	"time"
)

func seedFeedInstance(t *testing.T, db *StateDB, id string, order int) {
	t.Helper()
	if err := db.SaveInstance(&InstanceRow{
		ID: id, Title: "title " + id, ProjectPath: "/p", GroupPath: "g", Order: order,
		Tool: "claude", Status: "waiting", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("SaveInstance: %v", err)
	}
}

func feedByID(t *testing.T, db *StateDB) map[string]SessionStatusRow {
	t.Helper()
	rows, err := db.ReadSessionStatusFeed()
	if err != nil {
		t.Fatalf("ReadSessionStatusFeed: %v", err)
	}
	out := map[string]SessionStatusRow{}
	for _, r := range rows {
		out[r.ID] = r
	}
	return out
}

// Issue #3220: the last observed substate survives the process that saw it,
// with when it changed and when it was last confirmed.
func TestWriteSubstates_ChangedAtMovesOnlyOnChange(t *testing.T) {
	db := newTestDB(t)
	seedFeedInstance(t, db, "a", 1)
	t0 := time.UnixMilli(1_800_000_000_000)

	write := func(sub, detail string, at time.Time) {
		t.Helper()
		if _, err := db.WriteSubstates([]SubstateObservation{{ID: "a", Substate: sub, Detail: detail, At: at}}); err != nil {
			t.Fatalf("WriteSubstates: %v", err)
		}
	}
	write("interactive-menu", "", t0)
	write("interactive-menu", "", t0.Add(30*time.Second))
	r := feedByID(t, db)["a"]
	if !r.SubstateObserved || r.Substate != "interactive-menu" {
		t.Fatalf("row = %+v", r)
	}
	if !r.SubstateChangedAt.Equal(t0) || !r.SubstateObservedAt.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("changed/observed = %v/%v, want %v/%v", r.SubstateChangedAt, r.SubstateObservedAt, t0, t0.Add(30*time.Second))
	}

	write("interactive-menu", "detail now", t0.Add(40*time.Second))
	if r := feedByID(t, db)["a"]; !r.SubstateChangedAt.Equal(t0.Add(40*time.Second)) || r.SubstateDetail != "detail now" {
		t.Fatalf("detail change: row = %+v", r)
	}
	write("", "", t0.Add(50*time.Second))
	if r := feedByID(t, db)["a"]; !r.SubstateObserved || r.Substate != "" || !r.SubstateChangedAt.Equal(t0.Add(50*time.Second)) {
		t.Fatalf("cleared substate: row = %+v", r)
	}
}

func TestWriteSubstates_SkipsUnknownAndDeleteDropsRow(t *testing.T) {
	db := newTestDB(t)
	seedFeedInstance(t, db, "a", 1)
	now := time.Now()
	if _, err := db.WriteSubstates([]SubstateObservation{
		{ID: "a", Substate: "idle-at-empty-prompt", At: now},
		{ID: "gone", Substate: "idle-at-empty-prompt", At: now},
	}); err != nil {
		t.Fatalf("WriteSubstates: %v", err)
	}
	var n int
	if err := db.DB().QueryRow(`SELECT COUNT(*) FROM session_substates`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows = %d (%v), want 1: an unknown id is not recorded", n, err)
	}
	// A full save keeps the row (INSERT OR REPLACE fires no delete trigger).
	seedFeedInstance(t, db, "a", 1)
	if r := feedByID(t, db)["a"]; !r.SubstateObserved {
		t.Fatal("full save dropped the substate row")
	}
	if err := db.DeleteInstance("a"); err != nil {
		t.Fatalf("DeleteInstance: %v", err)
	}
	if err := db.DB().QueryRow(`SELECT COUNT(*) FROM session_substates`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows after delete = %d (%v), want 0", n, err)
	}
}

// A state.db written by an older binary has neither status_changes nor
// session_substates; the feed still reads it through a read-only handle.
func TestReadSessionStatusFeed_OldSchemaReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	seedFeedInstance(t, db, "a", 1)
	for _, stmt := range []string{"DROP TABLE session_substates", "DROP TABLE status_changes"} {
		if _, err := db.DB().Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnlyLive(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	r := feedByID(t, ro)["a"]
	if r.ID != "a" || r.Status != "waiting" || r.SubstateObserved || !r.StatusChangedAt.IsZero() {
		t.Fatalf("old-schema row = %+v", r)
	}
}

// Two writers (TUI, notify daemon) can overlap: an older observation that
// lands after a newer one is dropped instead of moving the row back in time.
func TestWriteSubstates_OlderObservationDoesNotOverwrite(t *testing.T) {
	db := newTestDB(t)
	seedFeedInstance(t, db, "a", 1)
	t0 := time.UnixMilli(1_800_000_000_000)
	if _, err := db.WriteSubstates([]SubstateObservation{{ID: "a", Substate: "idle-at-empty-prompt", At: t0.Add(10 * time.Second)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.WriteSubstates([]SubstateObservation{{ID: "a", Substate: "interactive-menu", At: t0}}); err != nil {
		t.Fatal(err)
	}
	r := feedByID(t, db)["a"]
	if r.Substate != "idle-at-empty-prompt" || !r.SubstateObservedAt.Equal(t0.Add(10*time.Second)) || !r.SubstateChangedAt.Equal(t0.Add(10*time.Second)) {
		t.Fatalf("row = %+v, want the newer observation kept", r)
	}
}

func TestWriteSubstates_ReportsWhatItStored(t *testing.T) {
	db := newTestDB(t)
	seedFeedInstance(t, db, "a", 1)
	t0 := time.UnixMilli(1_800_000_000_000)
	applied, err := db.WriteSubstates([]SubstateObservation{
		{ID: "a", Substate: "interactive-menu", At: t0},
		{ID: "gone", Substate: "interactive-menu", At: t0},
	})
	if err != nil || !applied["a"] || applied["gone"] {
		t.Fatalf("applied = %v (%v), want only a", applied, err)
	}
	applied, err = db.WriteSubstates([]SubstateObservation{{ID: "a", Substate: "", At: t0.Add(-time.Second)}})
	if err != nil || applied["a"] {
		t.Fatalf("older observation applied = %v (%v), want dropped", applied, err)
	}
}
