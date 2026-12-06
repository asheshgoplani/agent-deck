package statedb

import (
	"database/sql"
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
// working (its writes fire the triggers too). Readers return nothing on a
// database that predates the table.
//
// changed_at is Unix milliseconds from SQLite's clock (julianday('now')).
var statusHistorySchemaStatements = []string{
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

func migrateStatusHistory(e execer) error {
	for _, stmt := range statusHistorySchemaStatements {
		if _, err := e.Exec(stmt); err != nil {
			return fmt.Errorf("statedb: create status_history: %w", err)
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
			AND id NOT IN (
				SELECT anchor FROM (
					SELECT (SELECT h.id FROM status_history h
						WHERE h.instance_id = i.id
						ORDER BY h.changed_at DESC, h.id DESC LIMIT 1) AS anchor
					FROM instances i)
				WHERE anchor IS NOT NULL)`, olderThan.UnixMilli())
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
