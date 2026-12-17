package statedb

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// session_substates keeps the last substate a status pass observed for each
// session (issue #3220), so a reader can answer "is this session at an open
// prompt?" without capturing its pane. The TUI and the notify daemon already
// classify the substate on every status pass; they record it here through
// session.SubstateRecorder instead of dropping it.
//
// changed_at is when the substate (or its detail) last changed; observed_at
// is when the pane was last classified (or, for an instance-level verdict,
// the pass that recorded it). Both are Unix milliseconds. A delete
// trigger drops the row with its session; like status_changes, the implicit
// delete of an INSERT OR REPLACE full save fires no trigger, so a save keeps
// the row. Additive (CREATE ... IF NOT EXISTS), so SchemaVersion does not
// move, and a database an older binary created simply has no rows yet.
var sessionSubstateSchemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS session_substates (
		id          TEXT PRIMARY KEY,
		substate    TEXT NOT NULL DEFAULT '',
		detail      TEXT NOT NULL DEFAULT '',
		changed_at  INTEGER NOT NULL,
		observed_at INTEGER NOT NULL
	)`,
	`CREATE TRIGGER IF NOT EXISTS session_substates_after_delete
		AFTER DELETE ON instances
		BEGIN
			DELETE FROM session_substates WHERE id = OLD.id;
		END`,
}

func migrateSessionSubstates(e execer) error {
	for _, stmt := range sessionSubstateSchemaStatements {
		if _, err := e.Exec(stmt); err != nil {
			return fmt.Errorf("statedb: create session_substates: %w", err)
		}
	}
	return nil
}

// SubstateObservation is one session's substate as a status pass saw it.
// Substate "" means the pass saw no refinement (none).
type SubstateObservation struct {
	ID       string
	Substate string
	Detail   string
	At       time.Time
}

// writeSubstateSQL upserts an observation for a session that still exists.
// changed_at moves only when the substate or detail differs from the stored
// one. An observation older than the stored one is dropped: the TUI and the
// notify daemon each record, and a slow pass that finishes after a newer one
// must not move the row back in time.
const writeSubstateSQL = `INSERT INTO session_substates (id, substate, detail, changed_at, observed_at)
	SELECT ?1, ?2, ?3, ?4, ?4 WHERE EXISTS (SELECT 1 FROM instances WHERE id = ?1)
	ON CONFLICT(id) DO UPDATE SET
		changed_at = CASE WHEN session_substates.substate = excluded.substate
			AND session_substates.detail = excluded.detail
			THEN session_substates.changed_at ELSE excluded.changed_at END,
		substate = excluded.substate,
		detail = excluded.detail,
		observed_at = excluded.observed_at
	WHERE excluded.observed_at >= session_substates.observed_at`

// WriteSubstates records a batch of observations in one transaction and
// returns the ids it stored. Observations for sessions that no longer exist,
// and ones older than the stored observation, are skipped.
func (s *StateDB) WriteSubstates(obs []SubstateObservation) (map[string]bool, error) {
	if len(obs) == 0 {
		return nil, nil
	}
	var applied map[string]bool
	err := withBusyRetry(func() error {
		applied = make(map[string]bool, len(obs))
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		stmt, err := tx.Prepare(writeSubstateSQL)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, o := range obs {
			res, err := stmt.Exec(o.ID, o.Substate, o.Detail, o.At.UnixMilli())
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err == nil && n > 0 {
				applied[o.ID] = true
			}
		}
		return tx.Commit()
	})
	if err != nil {
		return nil, err
	}
	return applied, nil
}

// SessionStatusRow is one row of the cached status feed (ReadSessionStatusFeed).
type SessionStatusRow struct {
	ID              string
	Title           string
	Tool            string
	Group           string
	ParentSessionID string
	Status          string
	ArchivedAt      time.Time // zero when not archived
	SupersededBy    string
	// ForkedFrom is the tool_data forked_from (#3639): the id of the session
	// this one was forked from, "" when it is not a fork.
	ForkedFrom string
	// StatusChangedAt is zero when no status change was ever stamped.
	StatusChangedAt time.Time
	// SubstateObserved is false when no status pass has recorded a substate.
	SubstateObserved   bool
	Substate           string
	SubstateDetail     string
	SubstateChangedAt  time.Time
	SubstateObservedAt time.Time
}

// ReadSessionStatusFeed returns every session with its stored status, the
// status-change stamp and the last recorded substate, in sort order, from
// one query. It needs no migration: a database without status_changes or
// session_substates (an older binary wrote it, or a read-only handle) reads
// those columns as absent.
func (s *StateDB) ReadSessionStatusFeed() ([]SessionStatusRow, error) {
	hasChanges, err := s.tableExists("status_changes")
	if err != nil {
		return nil, err
	}
	hasSubstates, err := s.tableExists("session_substates")
	if err != nil {
		return nil, err
	}
	changeCols, changeJoin := "NULL", ""
	if hasChanges {
		changeCols, changeJoin = "c.changed_at", " LEFT JOIN status_changes c ON c.id = i.id"
	}
	subCols, subJoin := "NULL, NULL, NULL, NULL", ""
	if hasSubstates {
		subCols, subJoin = "s.substate, s.detail, s.changed_at, s.observed_at", " LEFT JOIN session_substates s ON s.id = i.id"
	}
	query := `SELECT i.id, i.title, i.tool, i.group_path, i.parent_session_id, i.status, i.archived_at,
		CASE WHEN json_valid(i.tool_data) THEN json_extract(i.tool_data, '$.cross_harness_superseded_by') ELSE NULL END,
		CASE WHEN json_valid(i.tool_data) THEN json_extract(i.tool_data, '$.forked_from') ELSE NULL END,
		` + changeCols + `, ` + subCols + `
		FROM instances i` + changeJoin + subJoin + ` ORDER BY i.sort_order, i.id`
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, fmt.Errorf("statedb: read status feed: %w", err)
	}
	defer rows.Close()
	var out []SessionStatusRow
	for rows.Next() {
		var r SessionStatusRow
		var archivedUnix int64
		var superseded, forkedFrom, substate, detail sql.NullString
		var statusChanged, subChanged, subObserved sql.NullInt64
		if err := rows.Scan(&r.ID, &r.Title, &r.Tool, &r.Group, &r.ParentSessionID, &r.Status, &archivedUnix,
			&superseded, &forkedFrom, &statusChanged, &substate, &detail, &subChanged, &subObserved); err != nil {
			return nil, fmt.Errorf("statedb: read status feed: %w", err)
		}
		if archivedUnix > 0 {
			r.ArchivedAt = time.Unix(archivedUnix, 0).UTC()
		}
		if superseded.Valid {
			r.SupersededBy = superseded.String
		}
		if forkedFrom.Valid {
			r.ForkedFrom = strings.TrimSpace(forkedFrom.String)
		}
		if statusChanged.Valid {
			r.StatusChangedAt = time.UnixMilli(statusChanged.Int64).UTC()
		}
		if subObserved.Valid {
			r.SubstateObserved = true
			r.Substate = substate.String
			r.SubstateDetail = detail.String
			r.SubstateChangedAt = time.UnixMilli(subChanged.Int64).UTC()
			r.SubstateObservedAt = time.UnixMilli(subObserved.Int64).UTC()
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *StateDB) tableExists(name string) (bool, error) {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n); err != nil {
		return false, fmt.Errorf("statedb: read schema: %w", err)
	}
	return n > 0, nil
}
