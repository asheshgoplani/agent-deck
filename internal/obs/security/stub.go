package security

import (
	"context"
	"database/sql"
	"time"
)

// ExecRunner runs probe commands on the host.
type ExecRunner struct{}

// Run is not implemented yet.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return nil, nil
}

// Logins is not implemented yet.
func Logins(ctx context.Context, env Env) ([]Signal, error) { return nil, nil }

// FailedLogins is not implemented yet.
func FailedLogins(ctx context.Context, env Env) ([]Signal, Count, error) { return nil, Count{}, nil }

// AuthorizedKeys is not implemented yet.
func AuthorizedKeys(env Env) ([]Signal, error) { return nil, nil }

// ListeningPorts is not implemented yet.
func ListeningPorts(ctx context.Context, env Env) ([]Signal, error) { return nil, nil }

// SecretFiles is not implemented yet.
func SecretFiles(env Env) ([]Signal, error) { return nil, nil }

// Collect is not implemented yet.
func Collect(ctx context.Context, env Env) Report { return Report{} }

// EnsureSchema is not implemented yet.
func EnsureSchema(db *sql.DB) error { return nil }

// Upsert is not implemented yet.
func Upsert(ctx context.Context, db *sql.DB, now time.Time, signals []Signal) ([]Signal, error) {
	return nil, nil
}

// Prune is not implemented yet.
func Prune(ctx context.Context, db *sql.DB, olderThan time.Time) (int64, error) { return 0, nil }

// List is not implemented yet.
func List(ctx context.Context, db *sql.DB) ([]Signal, error) { return nil, nil }
