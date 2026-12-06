package security

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// obs_security_state rows StoreRun keeps next to the run count: when the
// probes last ran and when the first (baseline) run was. Unix seconds.
const (
	stateLastRunAt  = "last_run_at"
	stateBaselineAt = "baseline_at"
)

// Snapshot is what the stored signals say after the latest run. It is read
// without probing anything: `agent-deck stats` shows it on every run.
type Snapshot struct {
	// Available is false when the database has no signal table (no run
	// yet, or a trace.db from before schema v2).
	Available bool
	// RunSeq counts the runs; 0 when none was recorded.
	RunSeq int64
	// LastRunAt is when StoreRun last ran; zero when unknown.
	LastRunAt time.Time
	// BaselineAt is when the first run was; what it
	// found is the box as it was, not a change. Zero when unknown.
	BaselineAt time.Time
	// Latest are the signals the latest run saw (or carried, for a probe
	// that did not run in full), highest severity first.
	Latest []Signal
	// Unsafe are the high signals first seen after the baseline and at or
	// after the alert bound that the latest run still sees; a login or a
	// failed-login hour (one point in time, seen by one run only) counts
	// while it is inside the bound. Highest first, newest first. Each has
	// Change set to ChangeNew (first seen after the baseline).
	Unsafe []Signal
}

// StoreRun stores one Collect run: the signals go through UpsertReport,
// and the run time is recorded (LastRunAt, Env.Since of the next run).
// The first run records the baseline (an obs_security_state marker, set
// once): its signals are still returned as new, but ReadSnapshot never
// counts them as unsafe.
func StoreRun(ctx context.Context, db *sql.DB, now time.Time, rep Report) ([]Signal, error) {
	if err := EnsureSchema(db); err != nil {
		return nil, err
	}
	fresh, err := UpsertReport(ctx, db, now, rep)
	if err != nil {
		return nil, err
	}
	at := now.Unix()
	// The baseline marker alone says whether a baseline exists: the first
	// run sets it, even when it found nothing, and no later run moves it
	// (an empty signal table after a clean run or a prune is not a new
	// baseline).
	if _, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO obs_security_state(name, value) VALUES (?, ?)`, stateBaselineAt, at); err != nil {
		return nil, fmt.Errorf("recording the security baseline: %w", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO obs_security_state(name, value) VALUES (?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value`,
		stateLastRunAt, at); err != nil {
		return nil, fmt.Errorf("recording the security run time: %w", err)
	}
	return fresh, nil
}

// LastRunAt is when StoreRun last ran, zero when it never did. Pass it as
// Env.Since so logins are read from the last run on.
func LastRunAt(ctx context.Context, db *sql.DB) (time.Time, error) {
	st, ok, err := readState(ctx, db)
	if err != nil || !ok {
		return time.Time{}, err
	}
	return st[stateLastRunAt], nil
}

// readState returns the obs_security_state rows as times (run_seq as a
// count in its Unix seconds), and false when the table is missing.
func readState(ctx context.Context, db *sql.DB) (map[string]time.Time, bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT name, value FROM obs_security_state`)
	if err != nil {
		if missingTable(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("reading security state: %w", err)
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var name string
		var v int64
		if err := rows.Scan(&name, &v); err != nil {
			return nil, false, fmt.Errorf("reading security state: %w", err)
		}
		if v > 0 {
			out[name] = time.Unix(v, 0)
		}
	}
	return out, true, rows.Err()
}

// missingTable reports a query against a database without the signal
// tables (a trace.db from before schema v2, opened read-only).
func missingTable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table")
}

// pointInTime are the kinds whose rows each describe one moment: a later
// run does not see them again, yet they stay alerting for the window.
var pointInTime = map[Kind]bool{KindLogin: true, KindLoginFailures: true}

// ReadSnapshot reads the stored signals; it only reads. alertSince bounds
// Snapshot.Unsafe (now minus the alert window).
func ReadSnapshot(ctx context.Context, db *sql.DB, alertSince time.Time) (Snapshot, error) {
	state, ok, err := readState(ctx, db)
	if err != nil || !ok {
		return Snapshot{}, err
	}
	var snap Snapshot
	var seq int64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(value), 0) FROM obs_security_state WHERE name = ?`, stateRunSeq).Scan(&seq); err != nil {
		if missingTable(err) {
			return Snapshot{}, nil
		}
		return Snapshot{}, fmt.Errorf("reading the security run count: %w", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT kind, key, meta_json, severity, first_seen, last_seen, last_run
		FROM obs_security_signal
		WHERE last_run = ?1 OR (severity = 'high' AND first_seen >= ?2)`, seq, alertSince.Unix())
	if err != nil {
		if missingTable(err) {
			return Snapshot{}, nil
		}
		return Snapshot{}, fmt.Errorf("reading security signals: %w", err)
	}
	defer rows.Close()
	snap.Available, snap.RunSeq = true, seq
	snap.LastRunAt, snap.BaselineAt = state[stateLastRunAt], state[stateBaselineAt]
	for rows.Next() {
		var (
			s                    Signal
			kind, sev, meta      string
			first, last, lastRun int64
		)
		if err := rows.Scan(&kind, &s.Key, &meta, &sev, &first, &last, &lastRun); err != nil {
			return Snapshot{}, fmt.Errorf("reading security signal: %w", err)
		}
		if err := json.Unmarshal([]byte(meta), &s.Meta); err != nil {
			return Snapshot{}, fmt.Errorf("decoding %s signal meta: %w", kind, err)
		}
		s.Kind, s.Severity = Kind(kind), Severity(sev)
		s.FirstSeen, s.LastSeen = time.Unix(first, 0), time.Unix(last, 0)
		current := seq > 0 && lastRun == seq
		if current {
			snap.Latest = append(snap.Latest, s)
		}
		afterBaseline := snap.BaselineAt.IsZero() || s.FirstSeen.After(snap.BaselineAt)
		if s.Severity == SeverityHigh && afterBaseline && !s.FirstSeen.Before(alertSince) && (current || pointInTime[s.Kind]) {
			// First seen after the baseline: not in the table before, so
			// new. Stats and the fleet snapshot show it as the change.
			u := s
			u.Change = ChangeNew
			snap.Unsafe = append(snap.Unsafe, u)
		}
	}
	if err := rows.Err(); err != nil {
		return Snapshot{}, fmt.Errorf("reading security signals: %w", err)
	}
	sortSignals(snap.Latest)
	sortSignals(snap.Unsafe)
	return snap, nil
}

// sortSignals orders highest severity first, then newest first, then by
// kind and key.
func sortSignals(sigs []Signal) {
	sort.SliceStable(sigs, func(i, j int) bool {
		a, b := sigs[i], sigs[j]
		if ra, rb := severityRank(a.Severity), severityRank(b.Severity); ra != rb {
			return ra > rb
		}
		if !a.FirstSeen.Equal(b.FirstSeen) {
			return a.FirstSeen.After(b.FirstSeen)
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Key < b.Key
	})
}
