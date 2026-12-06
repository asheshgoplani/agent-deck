package security

import (
	"context"
	"database/sql"
	"time"
)

// Snapshot is what the stored signals say after the latest run. (red stub)
type Snapshot struct {
	Available  bool
	RunSeq     int64
	LastRunAt  time.Time
	BaselineAt time.Time
	Latest     []Signal
	Unsafe     []Signal
}

// StoreRun stores one Collect run. (red stub)
func StoreRun(ctx context.Context, db *sql.DB, now time.Time, rep Report) ([]Signal, error) {
	return nil, nil
}

// LastRunAt is when StoreRun last ran. (red stub)
func LastRunAt(ctx context.Context, db *sql.DB) (time.Time, error) {
	return time.Time{}, nil
}

// ReadSnapshot reads the stored signals. (red stub)
func ReadSnapshot(ctx context.Context, db *sql.DB, alertSince time.Time) (Snapshot, error) {
	return Snapshot{}, nil
}
