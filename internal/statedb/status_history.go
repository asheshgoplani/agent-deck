package statedb

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// status_history is the append-only audit trail of session status changes:
// one row per change, with the status it left. status_changes keeps only the
// latest stamp per session; this table keeps every transition so stats can
// show "time in each state today" and the last N transitions.
//
// Like status_changes, SQLite triggers on instances fill it, so every write
// path is covered without touching any of them: WriteStatus and
// WriteStatusIfCurrent, PersistInstanceStatusesTx, WriteRestartOutcome, the
// full-row INSERT OR REPLACE save and the snapshot merge.
//
//   - UPDATE that changes status: a row with prev_status = the old status.
//   - INSERT (a new session, or INSERT OR REPLACE of an existing one): a row
//     only when the status differs from the session's newest history row,
//     so a full save of an unchanged row adds nothing. prev_status is that
//     newest row's status (NULL for a session with no history). REPLACE has
//     already deleted the old instances row when the trigger runs, so the
//     history row, not the replaced row, is the reference: after a prune it
//     is the kept anchor; with no history the save records the session's
//     first row (prev NULL) even when the status did not change; a session
//     re-created under a deleted session's id continues that id's history.
//   - DELETE: nothing. History is an audit trail and outlives the session;
//     PruneStatusHistory is the only thing that removes rows.
//
// Only status strings, the session id and a time are stored: no titles,
// paths, prompt text or tool output. Additive (CREATE ... IF NOT EXISTS), so
// SchemaVersion does not move and an older binary sharing the database keeps
// working (its writes fire the triggers too). The one exception is the
// rebuild of the v1.16.44 table shape below, which keeps every row. Readers
// return nothing on a database that predates the table.
//
// changed_at is Unix milliseconds from SQLite's clock (julianday('now')).
//
// Write volume (#3414 disk churn): a status change already writes 3 pages
// (the instances leaf and status_changes with its key index). The history
// must add as few as possible, because every dirty page is a 4 KB WAL frame
// on each change. v1.16.44's shape added 4: a rowid table leaf, two index
// leaves and the sqlite_sequence row AUTOINCREMENT bumps. This shape adds
// one leaf, plus its share of B-tree splits (about 1.5 to 1.65 pages per
// change in status_history_wal_test.go, against 4.1 to 4.6 before):
//
//   - WITHOUT ROWID with PRIMARY KEY (instance_id, changed_at, id): the
//     table is its own per-session index, which every reader, the insert
//     trigger's dedupe lookup and the stats report need. No AUTOINCREMENT,
//     so no sqlite_sequence write.
//   - id is a per-session tie-breaker, not a global row id. The BEFORE
//     INSERT trigger assigns it when an insert leaves it out (the
//     instances triggers and any other writer do): one more than both
//     the session's newest row's id and every id the session has at or
//     after the new row's changed_at, so it grows with each insert and the
//     key stays unique even when the clock steps back.
//   - The two v1.16.44 index names are kept as empty partial indexes
//     (WHERE 0), which a write never touches. A v1.16.44 binary sharing the
//     database runs CREATE INDEX IF NOT EXISTS with those names on every
//     Migrate; with the names taken it creates nothing, so it cannot bring
//     the extra index pages back.
//
// The time-only index is gone: RecentTransitions and PruneStatusHistory
// scan the table instead. Prune runs once per TUI or web start, and the
// stats report reads by session.
var statusHistorySchemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS status_history (
		id          INTEGER NOT NULL,
		instance_id TEXT NOT NULL,
		status      TEXT NOT NULL,
		prev_status TEXT,
		changed_at  INTEGER NOT NULL,
		PRIMARY KEY (instance_id, changed_at, id)
	) WITHOUT ROWID`,
	`CREATE INDEX IF NOT EXISTS idx_status_history_instance_changed
		ON status_history(instance_id, changed_at) WHERE 0`,
	`CREATE INDEX IF NOT EXISTS idx_status_history_changed
		ON status_history(changed_at) WHERE 0`,
	// RAISE(IGNORE) drops the original id-less row after the trigger has
	// inserted it with an id; the statement that inserted it goes on. The
	// inner insert has an id, so it does not fire this trigger again.
	`CREATE TRIGGER IF NOT EXISTS status_history_assign_id
		BEFORE INSERT ON status_history
		WHEN NEW.id IS NULL
		BEGIN
			INSERT INTO status_history (id, instance_id, status, prev_status, changed_at)
			VALUES (1 + COALESCE((SELECT MAX(id) FROM (
					SELECT id FROM (SELECT id FROM status_history WHERE instance_id = NEW.instance_id
						ORDER BY changed_at DESC, id DESC LIMIT 1)
					UNION ALL
					SELECT id FROM status_history WHERE instance_id = NEW.instance_id AND changed_at >= NEW.changed_at)), 0),
				NEW.instance_id, NEW.status, NEW.prev_status, NEW.changed_at);
			SELECT RAISE(IGNORE);
		END`,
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

// migrateStatusHistory creates the table, its placeholder indexes and its
// triggers, first rebuilding a table in an older rowid shape (v1.16.44:
// AUTOINCREMENT ids and two real indexes) into the current one. The
// rebuild keeps every row and its id (v1.16.44 ids are unique, so they are
// unique per session too); dropping the old table drops its indexes and its
// sqlite_sequence row. Rows go back in their old id (insertion) order, so
// the leaves are packed as they would have been: a key-order bulk load
// fills every leaf, and each later status change would then split one. It
// runs inside Migrate's transaction, so another
// process never sees the table missing. The instances triggers are the same
// in both shapes and stay in place.
func migrateStatusHistory(tx *sql.Tx) error {
	var tableSQL string
	err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'status_history'`).Scan(&tableSQL)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("statedb: read status_history schema: %w", err)
	case !strings.Contains(strings.ToUpper(tableSQL), "WITHOUT ROWID"):
		if err := rebuildStatusHistory(tx); err != nil {
			return err
		}
	}
	for _, stmt := range statusHistorySchemaStatements {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("statedb: create status_history: %w", err)
		}
	}
	return nil
}

func rebuildStatusHistory(tx *sql.Tx) error {
	for _, stmt := range []string{
		`DROP TABLE IF EXISTS temp.status_history_rebuild`,
		`CREATE TEMP TABLE status_history_rebuild AS
			SELECT id, instance_id, status, prev_status, changed_at FROM main.status_history`,
		`DROP TABLE main.status_history`,
		statusHistorySchemaStatements[0],
		`INSERT INTO main.status_history (id, instance_id, status, prev_status, changed_at)
			SELECT id, instance_id, status, prev_status, changed_at FROM temp.status_history_rebuild
			ORDER BY id`,
		`DROP TABLE temp.status_history_rebuild`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("statedb: rebuild status_history: %w", err)
		}
	}
	return nil
}

// StatusTransition is one status change of a session.
type StatusTransition struct {
	InstanceID string
	Status     string
	// PrevStatus is the status the session left; "" for its first row.
	PrevStatus string
	At         time.Time
	// Dwell is how long the session stayed in Status: until its next
	// transition, or until now for its newest one, never past now (0 for
	// a row dated in the future).
	Dwell time.Duration
}

// statusHistoryNow is the clock dwell is measured against (a test seam).
var statusHistoryNow = time.Now

// missingStatusHistory reports an error from a database that predates the
// status_history table (an older state.db opened read-only, unmigrated).
func missingStatusHistory(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table: status_history")
}

func scanTransitions(rows *sql.Rows, now time.Time) ([]StatusTransition, error) {
	defer rows.Close()
	var out []StatusTransition
	for rows.Next() {
		var t StatusTransition
		var prev sql.NullString
		var at int64
		var next sql.NullInt64
		if err := rows.Scan(&t.InstanceID, &t.Status, &prev, &at, &next); err != nil {
			return nil, err
		}
		t.PrevStatus = prev.String
		t.At = time.UnixMilli(at).UTC()
		// Capped at now: a next row dated in the future (clock skew) does
		// not stretch this dwell past the present.
		end := now
		if next.Valid {
			if n := time.UnixMilli(next.Int64); n.Before(now) {
				end = n
			}
		}
		if d := end.Sub(t.At); d > 0 {
			t.Dwell = d
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// StatusHistory returns the status transitions of one session at or after
// since, oldest first. A deleted session keeps its history until pruned.
func (s *StateDB) StatusHistory(id string, since time.Time) ([]StatusTransition, error) {
	now := statusHistoryNow()
	rows, err := s.db.Query(`SELECT instance_id, status, prev_status, changed_at,
			LEAD(changed_at) OVER (ORDER BY changed_at, id)
		FROM status_history
		WHERE instance_id = ? AND changed_at >= ?
		ORDER BY changed_at, id`, id, since.UnixMilli())
	if missingStatusHistory(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("statedb: read status_history: %w", err)
	}
	out, err := scanTransitions(rows, now)
	if err != nil {
		return nil, fmt.Errorf("statedb: read status_history: %w", err)
	}
	return out, nil
}

// TimeInStatus sums how long one session spent in each status between since
// and now. The status in effect at since (its last change before since)
// counts from since. Rows dated after now (clock skew) are ignored, so the
// totals never exceed now - since. A session with no history returns an
// empty map.
func (s *StateDB) TimeInStatus(id string, since time.Time) (map[string]time.Duration, error) {
	now := statusHistoryNow()
	sinceMS := since.UnixMilli()
	rows, err := s.db.Query(`SELECT status, changed_at FROM (
			SELECT status, changed_at, id FROM (
				SELECT status, changed_at, id FROM status_history
				WHERE instance_id = ? AND changed_at < ?
				ORDER BY changed_at DESC, id DESC LIMIT 1)
			UNION ALL
			SELECT status, changed_at, id FROM status_history
			WHERE instance_id = ? AND changed_at >= ?)
		ORDER BY changed_at, id`, id, sinceMS, id, sinceMS)
	if missingStatusHistory(err) {
		return map[string]time.Duration{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("statedb: read status_history: %w", err)
	}
	defer rows.Close()
	type point struct {
		status string
		at     time.Time
	}
	var pts []point
	for rows.Next() {
		var p point
		var ms int64
		if err := rows.Scan(&p.status, &ms); err != nil {
			return nil, fmt.Errorf("statedb: read status_history: %w", err)
		}
		p.at = time.UnixMilli(ms)
		if p.at.After(now) {
			continue
		}
		if p.at.Before(since) {
			p.at = since
		}
		pts = append(pts, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("statedb: read status_history: %w", err)
	}
	out := map[string]time.Duration{}
	for i, p := range pts {
		end := now
		if i+1 < len(pts) {
			end = pts[i+1].at
		}
		if d := end.Sub(p.at); d > 0 {
			out[p.status] += d
		}
	}
	return out, nil
}

// RecentTransitions returns the status transitions of every session at or
// after since, newest first, at most limit of them (limit <= 0: no limit).
func (s *StateDB) RecentTransitions(since time.Time, limit int) ([]StatusTransition, error) {
	if limit <= 0 {
		limit = -1 // SQLite: no limit
	}
	now := statusHistoryNow()
	rows, err := s.db.Query(`SELECT instance_id, status, prev_status, changed_at,
			LEAD(changed_at) OVER (PARTITION BY instance_id ORDER BY changed_at, id)
		FROM status_history
		WHERE changed_at >= ?
		ORDER BY changed_at DESC, id DESC
		LIMIT ?`, since.UnixMilli(), limit)
	if missingStatusHistory(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("statedb: read status_history: %w", err)
	}
	out, err := scanTransitions(rows, now)
	if err != nil {
		return nil, fmt.Errorf("statedb: read status_history: %w", err)
	}
	return out, nil
}

// PruneStatusHistory deletes history rows that changed before olderThan and
// returns how many it deleted. A read-only handle deletes nothing. It keeps the newest row of every session that
// still exists, even when old: that row says what the session is in now and
// since when, and the insert trigger dedupes a full save against it.
func (s *StateDB) PruneStatusHistory(olderThan time.Time) (int64, error) {
	if s.readOnly {
		return 0, nil
	}
	var n int64
	err := withBusyRetry(func() error {
		res, err := s.db.Exec(`DELETE FROM status_history
			WHERE changed_at < ?
			AND NOT (
				EXISTS (SELECT 1 FROM instances i WHERE i.id = status_history.instance_id)
				AND NOT EXISTS (SELECT 1 FROM status_history n
					WHERE n.instance_id = status_history.instance_id
					AND (n.changed_at, n.id) > (status_history.changed_at, status_history.id)))`, olderThan.UnixMilli())
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	if missingStatusHistory(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("statedb: prune status_history: %w", err)
	}
	return n, nil
}
