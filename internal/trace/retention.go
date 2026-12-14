package trace

import (
	"database/sql"
	"fmt"
	"os"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// PruneResult counts the rows PruneOlderThan deleted.
type PruneResult struct {
	Traces int64
	Spans  int64
	Events int64
}

// PruneOlderThan deletes spans that started (or, with no start time,
// ended; with neither, always) and events that happened before cutoff, then traces older than cutoff left with neither. Times in
// trace.db are Unix milliseconds. It is idempotent and runs in one
// transaction.
func (s *Store) PruneOlderThan(cutoff time.Time) (PruneResult, error) {
	cut := cutoff.UnixMilli()
	tx, err := s.db.Begin()
	if err != nil {
		return PruneResult{}, fmt.Errorf("trace: starting prune: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var res PruneResult
	for _, step := range []struct {
		query string
		n     *int64
	}{
		{`DELETE FROM spans WHERE COALESCE(started_at, ended_at, 0) < ?`, &res.Spans},
		{`DELETE FROM events WHERE at < ?`, &res.Events},
		{`DELETE FROM traces WHERE COALESCE(ended_at, started_at, 0) < ?
			AND NOT EXISTS (SELECT 1 FROM spans WHERE spans.trace_id = traces.trace_id)
			AND NOT EXISTS (SELECT 1 FROM events WHERE events.trace_id = traces.trace_id)`, &res.Traces},
	} {
		r, err := tx.Exec(step.query, cut)
		if err != nil {
			return PruneResult{}, fmt.Errorf("trace: pruning: %w", err)
		}
		if *step.n, err = r.RowsAffected(); err != nil {
			return PruneResult{}, fmt.Errorf("trace: pruning: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return PruneResult{}, fmt.Errorf("trace: committing prune: %w", err)
	}
	return res, nil
}

// OpenReadOnly opens an existing trace.db read-only (query_only): it never
// creates, migrates or writes the file, so a reader such as `agent-deck
// stats` sees whatever schema version is on disk. A missing file returns an
// error that matches os.ErrNotExist.
func OpenReadOnly(path string) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	// Percent-encoded URI: '%', '#' or '?' in the path cannot change the
	// file SQLite opens or drop mode=ro (see statedb.FileDSN).
	dsn, err := statedb.FileDSN(path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("trace: open read-only: %w", err)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("trace: open read-only: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("trace: open read-only: %w", err)
	}
	return &Store{db: db, path: path, readOnly: true}, nil
}
