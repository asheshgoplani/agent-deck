package statedb

import "testing"

// A cost_events table made before the token-tracking columns gains them on
// Migrate, keeps its rows, and enforces one row per API message.
func TestMigrate_AddsCostEventTokenColumns(t *testing.T) {
	db := newTestDB(t)
	if _, err := db.db.Exec(`DROP INDEX IF EXISTS idx_cost_events_message`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec(`DROP TABLE cost_events`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec(`CREATE TABLE cost_events (
		id TEXT PRIMARY KEY, session_id TEXT NOT NULL,
		timestamp DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, model TEXT NOT NULL,
		input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
		cache_read_tokens INTEGER NOT NULL DEFAULT 0, cache_write_tokens INTEGER NOT NULL DEFAULT 0,
		cost_microdollars INTEGER NOT NULL DEFAULT 0, budget_stop_triggered INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec(`INSERT INTO cost_events (id, session_id, model, input_tokens) VALUES ('old-1', 's', 'm', 5), ('old-2', 's', 'm', 6)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	var n int
	if err := db.db.QueryRow(`SELECT COUNT(*) FROM cost_events WHERE message_id = '' AND project_path = '' AND account = '' AND source = '' AND harness_session_id = ''`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("legacy rows after migrate: n=%d err=%v", n, err)
	}
	if _, err := db.db.Exec(`INSERT INTO cost_events (id, session_id, model, message_id) VALUES ('a', 's', 'm', 'msg_1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec(`INSERT INTO cost_events (id, session_id, model, message_id) VALUES ('b', 's', 'm', 'msg_1')`); err == nil {
		t.Fatal("a second row for the same message_id was accepted")
	}
	if err := db.Migrate(); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
}

// A row an earlier version stored as "<instance>_<message id>" gets its
// message id, so a transcript sync of the same message does not add a
// second row.
func TestMigrate_BackfillsLegacyCostMessageID(t *testing.T) {
	db := newTestDB(t)
	if _, err := db.db.Exec(`INSERT INTO cost_events (id, session_id, model) VALUES
		('deck-1_msg_01AB', 'deck-1', 'm'), ('deck-2_msg_01AB', 'deck-2', 'm'), ('deck-1_1796157065059755908', 'deck-1', 'm')`); err != nil {
		t.Fatal(err)
	}
	// A database from before this change has no backfill flag.
	if _, err := db.db.Exec(`DELETE FROM metadata WHERE key = ?`, costMessageIDBackfillKey); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	var n int
	if err := db.db.QueryRow(`SELECT COUNT(*) FROM cost_events WHERE message_id = 'msg_01AB'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows with msg_01AB = %d (%v), want exactly 1", n, err)
	}
	if err := db.db.QueryRow(`SELECT COUNT(*) FROM cost_events WHERE id = 'deck-1_1796157065059755908' AND message_id = ''`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("timestamp-keyed hook row changed: %d %v", n, err)
	}
}
