package statedb

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// The status history must not undo the #3414 disk-churn work: release QA
// for v1.16.44 measured about 2.3x the WAL bytes per status change in the
// notify daemon (4 more 4 KB pages per change: the status_history table
// leaf, two index leaves and the sqlite_sequence row AUTOINCREMENT bumps).
// These tests measure the WAL frames a status change appends, with and
// without the history triggers, and hold the history's share to a budget.

// legacyStatusHistorySchema is the status_history schema v1.16.44 shipped,
// verbatim. A v1.16.44 binary sharing the database runs it on every
// Migrate, and a database it created has this shape.
var legacyStatusHistorySchema = []string{
	`CREATE TABLE IF NOT EXISTS status_history (
		id          INTEGER PRIMARY KEY AUTOINCREMENT,
		instance_id TEXT NOT NULL,
		status      TEXT NOT NULL,
		prev_status TEXT,
		changed_at  INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_status_history_instance_changed
		ON status_history(instance_id, changed_at)`,
	`CREATE INDEX IF NOT EXISTS idx_status_history_changed
		ON status_history(changed_at)`,
	`CREATE TRIGGER IF NOT EXISTS status_history_after_update
		AFTER UPDATE OF status ON instances
		WHEN OLD.status IS NOT NEW.status
		BEGIN
			INSERT INTO status_history (instance_id, status, prev_status, changed_at)
			VALUES (NEW.id, NEW.status, OLD.status, CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER));
		END`,
	`CREATE TRIGGER IF NOT EXISTS status_history_after_insert
		AFTER INSERT ON instances
		WHEN NEW.status IS NOT (SELECT status FROM status_history WHERE instance_id = NEW.id ORDER BY changed_at DESC, id DESC LIMIT 1)
		BEGIN
			INSERT INTO status_history (instance_id, status, prev_status, changed_at)
			VALUES (NEW.id, NEW.status,
				(SELECT status FROM status_history WHERE instance_id = NEW.id ORDER BY changed_at DESC, id DESC LIMIT 1),
				CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER));
		END`,
}

// legacyPruneSQL is v1.16.44's PruneStatusHistory statement, verbatim.
const legacyPruneSQL = `DELETE FROM status_history
	WHERE changed_at < ?
	AND id NOT IN (
		SELECT anchor FROM (
			SELECT (SELECT h.id FROM status_history h
				WHERE h.instance_id = i.id
				ORDER BY h.changed_at DESC, h.id DESC LIMIT 1) AS anchor
			FROM instances i)
		WHERE anchor IS NOT NULL)`

// walTestSessions is how many sessions the churn flips, like the notify
// daemon run in release QA (several Claude rows flipped by hooks).
const walTestSessions = 8

func walTestIDs() []string {
	ids := make([]string, walTestSessions)
	for i := range ids {
		// Real session ids are UUID-length.
		ids[i] = fmt.Sprintf("%08d-7c1e-4b5a-9d3f-0a1b2c3d4e5f", i)
	}
	return ids
}

// seedWALSessions saves the sessions and gives each a retained history
// (preload status changes in one transaction), so the history B-trees are
// several levels deep, as after days of use.
func seedWALSessions(t *testing.T, db *StateDB, preload int) []string {
	t.Helper()
	ids := walTestIDs()
	rows := make([]*InstanceRow, len(ids))
	for i, id := range ids {
		rows[i] = ackRow(id)
	}
	if err := db.SaveInstances(rows); err != nil {
		t.Fatalf("SaveInstances: %v", err)
	}
	tx, err := db.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	statuses := [2]string{"running", "waiting"}
	for k := 0; k < preload; k++ {
		if _, err := tx.Exec(`UPDATE instances SET status = ? WHERE id = ?`,
			statuses[(k/len(ids))%2], ids[k%len(ids)]); err != nil {
			_ = tx.Rollback()
			t.Fatalf("preload status change: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return ids
}

// walFramesPerStatusChange flips the sessions' status changes times, one
// WriteStatus (one transaction) each, the way hooks drive the notify
// daemon, and returns the WAL frames appended per change.
func walFramesPerStatusChange(t *testing.T, db *StateDB, ids []string, changes int) float64 {
	t.Helper()
	var pageSize int64
	if err := db.DB().QueryRow(`PRAGMA page_size`).Scan(&pageSize); err != nil {
		t.Fatal(err)
	}
	var cur [walTestSessions]string
	for i, id := range ids {
		if err := db.DB().QueryRow(`SELECT status FROM instances WHERE id = ?`, id).Scan(&cur[i]); err != nil {
			t.Fatal(err)
		}
	}
	meter := newWALWriteMeter(t, db)
	for k := 0; k < changes; k++ {
		i := k % len(ids)
		next := "running"
		if cur[i] == "running" {
			next = "waiting"
		}
		if err := db.WriteStatus(ids[i], next, "claude"); err != nil {
			t.Fatalf("WriteStatus: %v", err)
		}
		cur[i] = next
	}
	walBytes, _ := meter.sample()
	// A WAL frame is a 24-byte header plus one page.
	return float64(walBytes) / float64(pageSize+24) / float64(changes)
}

func dropHistoryTriggers(t *testing.T, db *StateDB) {
	t.Helper()
	for _, stmt := range []string{
		`DROP TRIGGER IF EXISTS status_history_after_update`,
		`DROP TRIGGER IF EXISTS status_history_after_insert`,
	} {
		if _, err := db.DB().Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
}

// statusHistoryWALBudget is how many WAL frames (pages) per status change
// the history may add over the same write without it (3.00 here). One page
// (the history row's leaf) is the floor for any on-disk history; the rest
// is room for B-tree splits (this shape measures about 1.5 to 1.65).
// v1.16.44's shape added 4.1 to 4.6.
const statusHistoryWALBudget = 2.0

const (
	walPreload = 4000
	walChanges = 160
)

func historyWALOverhead(t *testing.T, prepare func(t *testing.T, db *StateDB)) (with, without float64) {
	t.Helper()
	base := newTestDB(t)
	baseIDs := seedWALSessions(t, base, walPreload)
	dropHistoryTriggers(t, base)
	without = walFramesPerStatusChange(t, base, baseIDs, walChanges)

	db := newTestDB(t)
	if prepare != nil {
		prepare(t, db)
	}
	ids := seedWALSessions(t, db, walPreload)
	if prepare != nil {
		// A legacy shape is migrated after it holds rows.
		if err := db.Migrate(); err != nil {
			t.Fatalf("Migrate: %v", err)
		}
	}
	with = walFramesPerStatusChange(t, db, ids, walChanges)
	return with, without
}

func TestStatusHistoryWALFramesPerStatusChangeWithinBudget(t *testing.T) {
	with, without := historyWALOverhead(t, nil)
	t.Logf("WAL frames per status change: %.2f with status_history, %.2f without (history adds %.2f, budget %.2f)",
		with, without, with-without, statusHistoryWALBudget)
	if with-without > statusHistoryWALBudget {
		t.Fatalf("status_history adds %.2f WAL pages per status change (%.2f with, %.2f without); budget %.2f",
			with-without, with, without, statusHistoryWALBudget)
	}
}

// installLegacyStatusHistory turns a migrated database into one a v1.16.44
// binary created: the AUTOINCREMENT table with its two real indexes.
func installLegacyStatusHistory(t *testing.T, db *StateDB) {
	t.Helper()
	for _, stmt := range []string{
		`DROP TRIGGER IF EXISTS status_history_after_update`,
		`DROP TRIGGER IF EXISTS status_history_after_insert`,
		`DROP TABLE IF EXISTS status_history`,
	} {
		if _, err := db.DB().Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, stmt := range legacyStatusHistorySchema {
		if _, err := db.DB().Exec(stmt); err != nil {
			t.Fatalf("legacy schema: %v", err)
		}
	}
}

func statusHistoryTableSQL(t *testing.T, db *StateDB) string {
	t.Helper()
	var sqlText string
	if err := db.DB().QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'status_history'`).Scan(&sqlText); err != nil {
		t.Fatalf("status_history schema: %v", err)
	}
	return sqlText
}

// A database a v1.16.44 binary created (AUTOINCREMENT table, two real
// indexes) is migrated in place: rows, their order and the readers'
// answers are kept, and status changes afterwards stay inside the budget.
func TestStatusHistoryMigratesLegacyAutoincrementTable(t *testing.T) {
	db := newTestDB(t)
	installLegacyStatusHistory(t, db)
	ids := seedWALSessions(t, db, 40)
	if err := db.WriteStatus(ids[0], "error", "claude"); err != nil {
		t.Fatal(err)
	}
	fixNow(t, time.Now().Add(time.Minute))
	beforeHist, err := db.StatusHistory(ids[0], time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	beforeRecent, err := db.RecentTransitions(time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	beforeTime, err := db.TimeInStatus(ids[0], time.Time{})
	if err != nil {
		t.Fatal(err)
	}

	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate over the v1.16.44 table: %v", err)
	}

	if s := statusHistoryTableSQL(t, db); strings.Contains(strings.ToUpper(s), "AUTOINCREMENT") ||
		!strings.Contains(strings.ToUpper(s), "WITHOUT ROWID") {
		t.Fatalf("status_history after Migrate is still the v1.16.44 shape:\n%s", s)
	}
	var seq int
	if err := db.DB().QueryRow(`SELECT COUNT(*) FROM sqlite_sequence WHERE name = 'status_history'`).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	if seq != 0 {
		t.Fatalf("sqlite_sequence still has a status_history row after Migrate")
	}

	afterHist, err := db.StatusHistory(ids[0], time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	afterRecent, err := db.RecentTransitions(time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	afterTime, err := db.TimeInStatus(ids[0], time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(beforeHist) != fmt.Sprint(afterHist) {
		t.Fatalf("StatusHistory changed across Migrate:\nbefore %v\nafter  %v", beforeHist, afterHist)
	}
	if fmt.Sprint(beforeRecent) != fmt.Sprint(afterRecent) {
		t.Fatalf("RecentTransitions changed across Migrate:\nbefore %v\nafter  %v", beforeRecent, afterRecent)
	}
	if fmt.Sprint(beforeTime) != fmt.Sprint(afterTime) {
		t.Fatalf("TimeInStatus changed across Migrate: before %v after %v", beforeTime, afterTime)
	}

	// The next change continues the session's history with the right prev.
	if err := db.WriteStatus(ids[0], "running", "claude"); err != nil {
		t.Fatal(err)
	}
	rows := readHistoryRows(t, db, ids[0])
	if last := rows[len(rows)-1]; last.Status != "running" || last.Prev != "error" || len(rows) != len(beforeHist)+1 {
		t.Fatalf("history after Migrate + WriteStatus: %d rows, last %+v; want %d rows, last running<-error",
			len(rows), last, len(beforeHist)+1)
	}
	// A second Migrate is a no-op.
	if err := db.Migrate(); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if got := readHistoryRows(t, db, ids[0]); len(got) != len(rows) {
		t.Fatalf("second Migrate changed the history: %d rows, want %d", len(got), len(rows))
	}
}

// A migrated legacy database meets the same WAL budget as a new one.
func TestStatusHistoryMigratedLegacyTableWALWithinBudget(t *testing.T) {
	with, without := historyWALOverhead(t, installLegacyStatusHistory)
	t.Logf("migrated v1.16.44 database: WAL frames per status change %.2f with history, %.2f without (adds %.2f, budget %.2f)",
		with, without, with-without, statusHistoryWALBudget)
	if with-without > statusHistoryWALBudget {
		t.Fatalf("after migrating a v1.16.44 table, status_history adds %.2f WAL pages per status change; budget %.2f",
			with-without, statusHistoryWALBudget)
	}
}

// A v1.16.44 binary sharing the migrated database runs its own schema
// statements on every Migrate, writes through the triggers and prunes with
// its own statement. None of that may fail, bring back the real indexes or
// lose a session's newest row.
func TestStatusHistoryLegacyBinaryOnMigratedDatabase(t *testing.T) {
	db := newTestDB(t)
	ids := seedWALSessions(t, db, 40)
	for _, stmt := range legacyStatusHistorySchema {
		if _, err := db.DB().Exec(stmt); err != nil {
			t.Fatalf("v1.16.44 schema statement on the migrated database: %v", err)
		}
	}
	with := walFramesPerStatusChange(t, db, ids, walChanges)
	base := newTestDB(t)
	baseIDs := seedWALSessions(t, base, 40)
	dropHistoryTriggers(t, base)
	without := walFramesPerStatusChange(t, base, baseIDs, walChanges)
	if with-without > statusHistoryWALBudget {
		t.Fatalf("after a v1.16.44 Migrate, status_history adds %.2f WAL pages per status change; budget %.2f",
			with-without, statusHistoryWALBudget)
	}

	// v1.16.44's prune keeps every live session's newest row.
	newest := map[string]historyRow{}
	for _, id := range ids {
		rows := readHistoryRows(t, db, id)
		newest[id] = rows[len(rows)-1]
	}
	if _, err := db.DB().Exec(legacyPruneSQL, time.Now().Add(time.Hour).UnixMilli()); err != nil {
		t.Fatalf("v1.16.44 prune on the migrated database: %v", err)
	}
	for _, id := range ids {
		rows := readHistoryRows(t, db, id)
		if len(rows) == 0 || rows[len(rows)-1] != newest[id] {
			t.Fatalf("v1.16.44 prune lost %s's newest row %+v (left %v)", id, newest[id], rows)
		}
	}
}
