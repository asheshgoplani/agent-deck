package statedb

import (
	"path/filepath"
	"testing"
	"time"
)

// status_history is the append-only audit trail of every session status
// change (observability slice S2). Triggers on instances fill it from every
// write path; deleting a session keeps its rows; PruneStatusHistory drops
// rows past the retention window.

type historyRow struct {
	Status string
	Prev   string
	At     time.Time
}

func readHistoryRows(t *testing.T, db *StateDB, id string) []historyRow {
	t.Helper()
	rows, err := db.db.Query(`SELECT status, COALESCE(prev_status, ''), changed_at
		FROM status_history WHERE instance_id = ? ORDER BY changed_at, id`, id)
	if err != nil {
		t.Fatalf("read status_history: %v", err)
	}
	defer rows.Close()
	var out []historyRow
	for rows.Next() {
		var r historyRow
		var ms int64
		if err := rows.Scan(&r.Status, &r.Prev, &ms); err != nil {
			t.Fatalf("scan status_history: %v", err)
		}
		r.At = time.UnixMilli(ms).UTC()
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func insertHistory(t *testing.T, db *StateDB, id, status, prev string, at time.Time) {
	t.Helper()
	var p any
	if prev != "" {
		p = prev
	}
	if _, err := db.db.Exec(`INSERT INTO status_history (instance_id, status, prev_status, changed_at)
		VALUES (?, ?, ?, ?)`, id, status, p, at.UnixMilli()); err != nil {
		t.Fatalf("insert status_history fixture: %v", err)
	}
}

func clearHistory(t *testing.T, db *StateDB) {
	t.Helper()
	if _, err := db.db.Exec(`DELETE FROM status_history`); err != nil {
		t.Fatalf("clear status_history: %v", err)
	}
}

func fixNow(t *testing.T, now time.Time) {
	t.Helper()
	prev := statusHistoryNow
	statusHistoryNow = func() time.Time { return now }
	t.Cleanup(func() { statusHistoryNow = prev })
}

func TestStatusHistoryTwoChangesTwoRowsWithPrev(t *testing.T) {
	db := newTestDB(t)
	before := time.Now()
	if err := db.SaveInstances([]*InstanceRow{ackRow("s1")}); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteStatus("s1", "running", "claude"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(15 * time.Millisecond)
	if err := db.WriteStatus("s1", "waiting", "claude"); err != nil {
		t.Fatal(err)
	}
	after := time.Now()

	got := readHistoryRows(t, db, "s1")
	want := []historyRow{
		{Status: "idle", Prev: ""},
		{Status: "running", Prev: "idle"},
		{Status: "waiting", Prev: "running"},
	}
	if len(got) != len(want) {
		t.Fatalf("history rows = %+v, want %d rows", got, len(want))
	}
	for i := range want {
		if got[i].Status != want[i].Status || got[i].Prev != want[i].Prev {
			t.Fatalf("row %d = %+v, want status %q prev %q", i, got[i], want[i].Status, want[i].Prev)
		}
		within(t, got[i].At, before, after)
	}

	hist, err := db.StatusHistory("s1", before.Add(-time.Second))
	if err != nil {
		t.Fatalf("StatusHistory: %v", err)
	}
	if len(hist) != 3 {
		t.Fatalf("StatusHistory = %+v, want 3 transitions", hist)
	}
	if hist[1].Status != "running" || hist[1].PrevStatus != "idle" || hist[1].InstanceID != "s1" {
		t.Fatalf("transition 1 = %+v", hist[1])
	}
	if d := hist[2].At.Sub(hist[1].At); hist[1].Dwell != d {
		t.Fatalf("running dwell = %v, want %v (until the next transition)", hist[1].Dwell, d)
	}
	if hist[1].Dwell < 10*time.Millisecond {
		t.Fatalf("running dwell = %v, want >= the 15ms sleep", hist[1].Dwell)
	}
	if hist[2].Dwell < 0 {
		t.Fatalf("last dwell = %v, want >= 0 (until now)", hist[2].Dwell)
	}
}

func TestStatusHistoryEveryWritePathAppendsARow(t *testing.T) {
	writers := map[string]func(db *StateDB, id string) error{
		"WriteStatus": func(db *StateDB, id string) error { return db.WriteStatus(id, "waiting", "claude") },
		"WriteStatusIfCurrent": func(db *StateDB, id string) error {
			_, err := db.WriteStatusIfCurrent(id, "idle", "waiting", "claude")
			return err
		},
		"PersistInstanceStatusesTx": func(db *StateDB, id string) error {
			return db.PersistInstanceStatusesTx([]InstanceStatusUpdate{{ID: id, Status: "waiting"}})
		},
		"SaveInstances": func(db *StateDB, id string) error {
			r := ackRow(id)
			r.Status = "waiting"
			return db.SaveInstances([]*InstanceRow{r})
		},
		"SaveInstance": func(db *StateDB, id string) error {
			r := ackRow(id)
			r.Status = "waiting"
			return db.SaveInstance(r)
		},
	}
	for name, write := range writers {
		t.Run(name, func(t *testing.T) {
			db := newTestDB(t)
			if err := db.SaveInstances([]*InstanceRow{ackRow("s1")}); err != nil {
				t.Fatal(err)
			}
			if err := write(db, "s1"); err != nil {
				t.Fatal(err)
			}
			got := readHistoryRows(t, db, "s1")
			if len(got) != 2 || got[1].Status != "waiting" || got[1].Prev != "idle" {
				t.Fatalf("history = %+v, want idle then waiting (prev idle)", got)
			}
		})
	}
}

func TestStatusHistorySameStatusWriteAddsNoRow(t *testing.T) {
	db := newTestDB(t)
	r := ackRow("s1")
	r.Status = "waiting"
	if err := db.SaveInstances([]*InstanceRow{r}); err != nil {
		t.Fatal(err)
	}
	if n := len(readHistoryRows(t, db, "s1")); n != 1 {
		t.Fatalf("new waiting row: %d history rows, want 1", n)
	}
	// Same status through every writer, including the full-row
	// INSERT OR REPLACE save: no new history row.
	if err := db.WriteStatus("s1", "waiting", "claude"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.WriteStatusIfCurrent("s1", "waiting", "waiting", "claude"); err != nil {
		t.Fatal(err)
	}
	if err := db.PersistInstanceStatusesTx([]InstanceStatusUpdate{{ID: "s1", Status: "waiting"}}); err != nil {
		t.Fatal(err)
	}
	r.Title = "renamed"
	if err := db.SaveInstances([]*InstanceRow{r}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveInstance(r); err != nil {
		t.Fatal(err)
	}
	if got := readHistoryRows(t, db, "s1"); len(got) != 1 {
		t.Fatalf("same-status writes added rows: %+v", got)
	}
}

func TestStatusHistoryDeleteKeepsRows(t *testing.T) {
	db := newTestDB(t)
	if err := db.SaveInstances([]*InstanceRow{ackRow("s1")}); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteStatus("s1", "running", "claude"); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteInstance("s1"); err != nil {
		t.Fatal(err)
	}
	got := readHistoryRows(t, db, "s1")
	if len(got) != 2 {
		t.Fatalf("history after delete = %+v, want both rows kept", got)
	}
	hist, err := db.StatusHistory("s1", time.Time{})
	if err != nil || len(hist) != 2 {
		t.Fatalf("StatusHistory after delete = %+v, %v; want 2 rows", hist, err)
	}
}

func TestStatusHistoryPrune(t *testing.T) {
	db := newTestDB(t)
	live := ackRow("s1")
	live.Status = "waiting"
	idle := ackRow("s2")
	idle.Status = "running"
	if err := db.SaveInstances([]*InstanceRow{live, idle}); err != nil {
		t.Fatal(err)
	}
	clearHistory(t, db)
	now := time.Now()
	day := 24 * time.Hour
	insertHistory(t, db, "s1", "idle", "", now.Add(-40*day))
	insertHistory(t, db, "s1", "running", "idle", now.Add(-35*day))
	insertHistory(t, db, "s1", "waiting", "running", now.Add(-1*day))
	// s2 has been running for 45 days: its newest row is old but anchors
	// the current status, so prune keeps it.
	insertHistory(t, db, "s2", "idle", "", now.Add(-50*day))
	insertHistory(t, db, "s2", "running", "idle", now.Add(-45*day))
	// gone was deleted: every old row goes.
	insertHistory(t, db, "gone", "idle", "", now.Add(-40*day))

	n, err := db.PruneStatusHistory(now.Add(-30 * day))
	if err != nil {
		t.Fatalf("PruneStatusHistory: %v", err)
	}
	if n != 4 {
		t.Fatalf("pruned %d rows, want 4", n)
	}
	if got := readHistoryRows(t, db, "s1"); len(got) != 1 || got[0].Status != "waiting" {
		t.Fatalf("s1 after prune = %+v, want only the recent waiting row", got)
	}
	if got := readHistoryRows(t, db, "s2"); len(got) != 1 || got[0].Status != "running" {
		t.Fatalf("s2 after prune = %+v, want its current running row kept", got)
	}
	if got := readHistoryRows(t, db, "gone"); len(got) != 0 {
		t.Fatalf("deleted session after prune = %+v, want none", got)
	}
	// The kept anchor still dedupes a same-status full save.
	idle.Title = "renamed"
	if err := db.SaveInstances([]*InstanceRow{live, idle}); err != nil {
		t.Fatal(err)
	}
	if got := readHistoryRows(t, db, "s2"); len(got) != 1 {
		t.Fatalf("same-status save after prune added rows: %+v", got)
	}
	// A second prune finds nothing.
	if n, err := db.PruneStatusHistory(now.Add(-30 * day)); err != nil || n != 0 {
		t.Fatalf("second prune = %d, %v; want 0", n, err)
	}
}

func TestStatusHistoryTimeInStatusMath(t *testing.T) {
	db := newTestDB(t)
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	fixNow(t, t0.Add(30*time.Minute))
	insertHistory(t, db, "s1", "starting", "", t0.Add(-20*time.Minute))
	insertHistory(t, db, "s1", "idle", "starting", t0.Add(-10*time.Minute))
	insertHistory(t, db, "s1", "running", "idle", t0.Add(10*time.Minute))
	insertHistory(t, db, "s1", "waiting", "running", t0.Add(25*time.Minute))
	insertHistory(t, db, "other", "running", "", t0.Add(-time.Hour))

	got, err := db.TimeInStatus("s1", t0)
	if err != nil {
		t.Fatalf("TimeInStatus: %v", err)
	}
	want := map[string]time.Duration{
		"idle":    10 * time.Minute, // in effect at since, clipped to since
		"running": 15 * time.Minute,
		"waiting": 5 * time.Minute, // until now
	}
	if len(got) != len(want) {
		t.Fatalf("TimeInStatus = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("TimeInStatus[%q] = %v, want %v (all: %v)", k, got[k], v, got)
		}
	}

	hist, err := db.StatusHistory("s1", t0)
	if err != nil {
		t.Fatalf("StatusHistory: %v", err)
	}
	if len(hist) != 2 || hist[0].Status != "running" || hist[0].Dwell != 15*time.Minute ||
		hist[1].Status != "waiting" || hist[1].Dwell != 5*time.Minute {
		t.Fatalf("StatusHistory since t0 = %+v", hist)
	}

	// A session with no history has no time in any status.
	empty, err := db.TimeInStatus("nobody", t0)
	if err != nil || len(empty) != 0 {
		t.Fatalf("TimeInStatus(nobody) = %v, %v", empty, err)
	}
}

func TestStatusHistoryRecentTransitions(t *testing.T) {
	db := newTestDB(t)
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	fixNow(t, t0.Add(10*time.Minute))
	insertHistory(t, db, "s1", "idle", "", t0.Add(-time.Hour))
	insertHistory(t, db, "s1", "running", "idle", t0.Add(1*time.Minute))
	insertHistory(t, db, "s2", "waiting", "", t0.Add(2*time.Minute))
	insertHistory(t, db, "s1", "waiting", "running", t0.Add(3*time.Minute))

	got, err := db.RecentTransitions(t0, 2)
	if err != nil {
		t.Fatalf("RecentTransitions: %v", err)
	}
	if len(got) != 2 || got[0].InstanceID != "s1" || got[0].Status != "waiting" ||
		got[1].InstanceID != "s2" || got[1].Status != "waiting" {
		t.Fatalf("RecentTransitions(limit 2) = %+v, want s1 waiting then s2 waiting", got)
	}
	if got[0].Dwell != 7*time.Minute || got[0].PrevStatus != "running" {
		t.Fatalf("newest transition = %+v, want dwell 7m prev running", got[0])
	}

	all, err := db.RecentTransitions(t0, 0)
	if err != nil {
		t.Fatalf("RecentTransitions(no limit): %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("RecentTransitions(no limit) = %+v, want 3 since t0", all)
	}
	if all[2].InstanceID != "s1" || all[2].Status != "running" || all[2].Dwell != 2*time.Minute {
		t.Fatalf("oldest transition = %+v, want s1 running dwell 2m", all[2])
	}
}

// An older state.db (or a read-only open that never migrated) has no
// status_history table: readers return nothing instead of failing.
func TestStatusHistoryReadersTolerateMissingTable(t *testing.T) {
	db := newTestDB(t)
	for _, stmt := range []string{
		`DROP TRIGGER IF EXISTS status_history_after_update`,
		`DROP TRIGGER IF EXISTS status_history_after_insert`,
		`DROP TABLE IF EXISTS status_history`,
	} {
		if _, err := db.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if h, err := db.StatusHistory("s1", time.Time{}); err != nil || len(h) != 0 {
		t.Fatalf("StatusHistory without table = %v, %v", h, err)
	}
	if m, err := db.TimeInStatus("s1", time.Time{}); err != nil || len(m) != 0 {
		t.Fatalf("TimeInStatus without table = %v, %v", m, err)
	}
	if r, err := db.RecentTransitions(time.Time{}, 10); err != nil || len(r) != 0 {
		t.Fatalf("RecentTransitions without table = %v, %v", r, err)
	}
	if n, err := db.PruneStatusHistory(time.Now()); err != nil || n != 0 {
		t.Fatalf("PruneStatusHistory without table = %d, %v", n, err)
	}
	// Writes on the old schema keep working.
	if err := db.SaveInstances([]*InstanceRow{ackRow("s1")}); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteStatus("s1", "running", "claude"); err != nil {
		t.Fatal(err)
	}
}

// A transition dated after now (clock skew between writers, or a clock that
// stepped back) must not stretch the time before it past now: TimeInStatus
// covers since..now only, and no Dwell runs past now.
func TestStatusHistoryFutureRowsCappedAtNow(t *testing.T) {
	db := newTestDB(t)
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	now := t0.Add(30 * time.Minute)
	fixNow(t, now)
	insertHistory(t, db, "s1", "idle", "", t0.Add(-10*time.Minute))
	insertHistory(t, db, "s1", "running", "idle", t0.Add(10*time.Minute))
	insertHistory(t, db, "s1", "waiting", "running", t0.Add(time.Hour)) // future

	got, err := db.TimeInStatus("s1", t0)
	if err != nil {
		t.Fatalf("TimeInStatus: %v", err)
	}
	want := map[string]time.Duration{
		"idle":    10 * time.Minute,
		"running": 20 * time.Minute, // until now, not until the future row
	}
	var total time.Duration
	for _, d := range got {
		total += d
	}
	if total > now.Sub(t0) {
		t.Fatalf("TimeInStatus total %v exceeds the %v since..now interval: %v", total, now.Sub(t0), got)
	}
	if len(got) != len(want) {
		t.Fatalf("TimeInStatus = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("TimeInStatus[%q] = %v, want %v (all: %v)", k, got[k], v, got)
		}
	}

	hist, err := db.StatusHistory("s1", t0)
	if err != nil {
		t.Fatalf("StatusHistory: %v", err)
	}
	if len(hist) != 2 || hist[0].Status != "running" || hist[0].Dwell != 20*time.Minute || hist[1].Dwell != 0 {
		t.Fatalf("StatusHistory = %+v, want running dwell 20m (capped at now), future row dwell 0", hist)
	}
	recent, err := db.RecentTransitions(t0, 0)
	if err != nil {
		t.Fatalf("RecentTransitions: %v", err)
	}
	if len(recent) != 2 || recent[1].Status != "running" || recent[1].Dwell != 20*time.Minute {
		t.Fatalf("RecentTransitions = %+v, want running dwell 20m (capped at now)", recent)
	}
}

// INSERT OR REPLACE deletes the old instances row before the AFTER INSERT
// trigger runs, so prev_status comes from the session's newest history row,
// not from the replaced row. After a prune that row is the kept anchor; with
// no history at all (a session older than the table, or every row lost) the
// save records the session's first row with no prev_status.
func TestStatusHistoryReplaceSavePrevStatus(t *testing.T) {
	t.Run("after prune", func(t *testing.T) {
		db := newTestDB(t)
		r := ackRow("s1")
		r.Status = "running"
		if err := db.SaveInstances([]*InstanceRow{r}); err != nil {
			t.Fatal(err)
		}
		clearHistory(t, db)
		now := time.Now()
		insertHistory(t, db, "s1", "idle", "", now.Add(-50*24*time.Hour))
		insertHistory(t, db, "s1", "running", "idle", now.Add(-45*24*time.Hour))
		if _, err := db.PruneStatusHistory(now.Add(-30 * 24 * time.Hour)); err != nil {
			t.Fatal(err)
		}
		r.Status = "waiting"
		if err := db.SaveInstances([]*InstanceRow{r}); err != nil {
			t.Fatal(err)
		}
		got := readHistoryRows(t, db, "s1")
		if len(got) != 2 || got[1].Status != "waiting" || got[1].Prev != "running" {
			t.Fatalf("history = %+v, want the kept running anchor then waiting (prev running)", got)
		}
	})
	t.Run("no history", func(t *testing.T) {
		db := newTestDB(t)
		r := ackRow("s1")
		if err := db.SaveInstances([]*InstanceRow{r}); err != nil {
			t.Fatal(err)
		}
		clearHistory(t, db)
		r.Status = "waiting"
		if err := db.SaveInstances([]*InstanceRow{r}); err != nil {
			t.Fatal(err)
		}
		got := readHistoryRows(t, db, "s1")
		if len(got) != 1 || got[0].Status != "waiting" || got[0].Prev != "" {
			t.Fatalf("history = %+v, want one waiting row with no prev_status", got)
		}
		// The next same-status save dedupes against that first row.
		if err := db.SaveInstances([]*InstanceRow{r}); err != nil {
			t.Fatal(err)
		}
		if got := readHistoryRows(t, db, "s1"); len(got) != 1 {
			t.Fatalf("same-status save added rows: %+v", got)
		}
	})
	t.Run("re-created id", func(t *testing.T) {
		db := newTestDB(t)
		r := ackRow("s1")
		r.Status = "running"
		if err := db.SaveInstances([]*InstanceRow{r}); err != nil {
			t.Fatal(err)
		}
		if err := db.DeleteInstance("s1"); err != nil {
			t.Fatal(err)
		}
		r.Status = "idle"
		if err := db.SaveInstances([]*InstanceRow{r}); err != nil {
			t.Fatal(err)
		}
		got := readHistoryRows(t, db, "s1")
		if len(got) != 2 || got[1].Status != "idle" || got[1].Prev != "running" {
			t.Fatalf("history = %+v, want the old session's running row then idle (prev running)", got)
		}
	})
}

// An older state.db opened read-only (OpenReadOnly, never migrated) has no
// status_history table: every reader and the startup prune return nothing
// and no error. A read-only handle on a current database never prunes.
func TestStatusHistoryReadOnlyDatabase(t *testing.T) {
	for _, tc := range []struct {
		name     string
		oldTable bool
	}{{"old schema", false}, {"current schema", true}} {
		t.Run(tc.name, func(t *testing.T) {
			db, path := newTestDBAtPath(t)
			if err := db.SaveInstances([]*InstanceRow{ackRow("s1")}); err != nil {
				t.Fatal(err)
			}
			if !tc.oldTable {
				for _, stmt := range []string{
					`DROP TRIGGER IF EXISTS status_history_after_update`,
					`DROP TRIGGER IF EXISTS status_history_after_insert`,
					`DROP TABLE IF EXISTS status_history`,
				} {
					if _, err := db.db.Exec(stmt); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				clearHistory(t, db)
				insertHistory(t, db, "gone", "idle", "", time.Now().Add(-90*24*time.Hour))
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			ro, err := OpenReadOnly(path)
			if err != nil {
				t.Fatalf("OpenReadOnly: %v", err)
			}
			defer ro.Close()
			if _, err := ro.StatusHistory("s1", time.Time{}); err != nil {
				t.Fatalf("StatusHistory read-only: %v", err)
			}
			if _, err := ro.TimeInStatus("s1", time.Time{}); err != nil {
				t.Fatalf("TimeInStatus read-only: %v", err)
			}
			if _, err := ro.RecentTransitions(time.Time{}, 10); err != nil {
				t.Fatalf("RecentTransitions read-only: %v", err)
			}
			if n, err := ro.PruneStatusHistory(time.Now()); err != nil || n != 0 {
				t.Fatalf("PruneStatusHistory read-only = %d, %v; want 0, nil", n, err)
			}
		})
	}
}

func TestStatusHistoryMigrateIsIdempotent(t *testing.T) {
	db := newTestDB(t)
	if err := db.SaveInstances([]*InstanceRow{ackRow("s1")}); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if err := db.WriteStatus("s1", "running", "claude"); err != nil {
		t.Fatal(err)
	}
	// One trigger set, so one row per change even after a second Migrate.
	if got := readHistoryRows(t, db, "s1"); len(got) != 2 {
		t.Fatalf("history after a second Migrate = %+v, want 2 rows", got)
	}
}

// BenchmarkWriteStatusStatusHistory measures what the history triggers add
// to a status-changing WriteStatus: compare history/ with no_history/
// (the same database with the status_history triggers dropped).
func BenchmarkWriteStatusStatusHistory(b *testing.B) {
	for _, tc := range []struct {
		name    string
		history bool
	}{{"history", true}, {"no_history", false}} {
		b.Run(tc.name, func(b *testing.B) {
			db, err := Open(filepath.Join(b.TempDir(), "state.db"))
			if err != nil {
				b.Fatal(err)
			}
			defer db.Close()
			if err := db.Migrate(); err != nil {
				b.Fatal(err)
			}
			if !tc.history {
				for _, stmt := range []string{
					`DROP TRIGGER IF EXISTS status_history_after_update`,
					`DROP TRIGGER IF EXISTS status_history_after_insert`,
				} {
					if _, err := db.db.Exec(stmt); err != nil {
						b.Fatal(err)
					}
				}
			}
			if err := db.SaveInstances([]*InstanceRow{ackRow("s1")}); err != nil {
				b.Fatal(err)
			}
			statuses := [2]string{"running", "waiting"}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := db.WriteStatus("s1", statuses[i%2], "claude"); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
