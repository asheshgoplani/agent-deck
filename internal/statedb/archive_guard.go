package statedb

import (
	"database/sql"
	"fmt"
	"time"
)

// ArchiveGuard is the part of an instance row that a conditional archive of a
// gone worker (#3135) checked before deciding. ArchiveIfUnchanged writes the
// archive only while every one of these columns still holds the value read
// here, so a restart, a re-parent, a pin, an attach or a send that lands
// between the check and the write makes the archive a no-op instead of
// archiving a worker that is no longer the one that was judged gone.
//
// Tool and ToolData carry the worker's identity and report target (the
// ownership evidence), so a change to either also refuses. Times are the
// stored Unix seconds, compared exactly.
type ArchiveGuard struct {
	ID              string
	Tool            string
	ToolData        string
	Status          string
	TmuxSession     string
	TmuxSocketName  string
	ParentSessionID string
	Pin             string
	CreatedAt       int64
	LastAccessed    int64
	LastSentAt      int64
	ArchivedAt      int64
}

// ReadArchiveGuard reads the guarded columns of one row. found is false when
// the row does not exist.
func (s *StateDB) ReadArchiveGuard(id string) (guard ArchiveGuard, found bool, err error) {
	guard.ID = id
	err = s.db.QueryRow(`
		SELECT tool, tool_data, status, tmux_session, tmux_socket_name, parent_session_id, pin,
		       created_at, last_accessed, last_sent_at, archived_at
		  FROM instances WHERE id = ?`, id).Scan(
		&guard.Tool, &guard.ToolData, &guard.Status, &guard.TmuxSession, &guard.TmuxSocketName, &guard.ParentSessionID, &guard.Pin,
		&guard.CreatedAt, &guard.LastAccessed, &guard.LastSentAt, &guard.ArchivedAt)
	if err == sql.ErrNoRows {
		return guard, false, nil
	}
	if err != nil {
		return guard, false, err
	}
	return guard, true, nil
}

// ArchiveIfUnchanged sets archived_at and status on guard.ID in one UPDATE
// whose WHERE clause is the whole guard. archived reports whether the row was
// still unchanged and is now archived. An error with archived true means the
// archive is committed and only the last_modified change signal failed.
// Nothing else in the row is touched; no row is ever deleted.
func (s *StateDB) ArchiveIfUnchanged(guard ArchiveGuard, at time.Time, status string) (bool, error) {
	var archived bool
	if err := withBusyRetry(func() error {
		res, err := s.db.Exec(`
			UPDATE instances SET archived_at = ?, status = ?
			 WHERE id = ? AND tool = ? AND tool_data = ? AND status = ? AND tmux_session = ? AND tmux_socket_name = ?
			   AND parent_session_id = ? AND pin = ? AND created_at = ?
			   AND last_accessed = ? AND last_sent_at = ? AND archived_at = ?`,
			archivedAtUnix(at), status,
			guard.ID, guard.Tool, guard.ToolData, guard.Status, guard.TmuxSession, guard.TmuxSocketName,
			guard.ParentSessionID, guard.Pin, guard.CreatedAt,
			guard.LastAccessed, guard.LastSentAt, guard.ArchivedAt)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		archived = n == 1
		return nil
	}); err != nil {
		return false, err
	}
	if !archived {
		return false, nil
	}
	if err := s.touchWithRetry(); err != nil {
		return true, fmt.Errorf("signal archive change: %w", err)
	}
	return true, nil
}

// RowArchived reports whether id's row is archived (archived_at non-zero).
// found is false when the row does not exist.
func (s *StateDB) RowArchived(id string) (archived, found bool, err error) {
	var at sql.NullInt64
	err = s.db.QueryRow(`SELECT archived_at FROM instances WHERE id = ?`, id).Scan(&at)
	if err == sql.ErrNoRows {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return at.Valid && at.Int64 != 0, true, nil
}
