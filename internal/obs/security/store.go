package security

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SchemaDB is what EnsureSchema runs against: a *sql.DB, or a *sql.Tx so
// trace.db can run its migration steps and version bump in one
// transaction.
type SchemaDB interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
}

// schemaSQL is additive only (CREATE ... IF NOT EXISTS) so it can run on
// every open of the per-profile trace.db. Times are unix seconds.
const schemaSQL = `
CREATE TABLE IF NOT EXISTS obs_security_signal (
	kind       TEXT NOT NULL,
	key        TEXT NOT NULL,
	meta_json  TEXT NOT NULL DEFAULT '{}',
	severity   TEXT NOT NULL CHECK (severity IN ('info','warn','high')),
	first_seen INTEGER NOT NULL,
	last_seen  INTEGER NOT NULL,
	last_run   INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (kind, key)
);
CREATE INDEX IF NOT EXISTS obs_security_signal_last_seen ON obs_security_signal(last_seen);
CREATE TABLE IF NOT EXISTS obs_security_state (
	name  TEXT PRIMARY KEY,
	value INTEGER NOT NULL
);
`

// stateRunSeq is the obs_security_state row counting Upserts; each row's
// last_run is the count of the Upsert that last saw it, so a row missing
// from a run is told apart even when runs share a second.
const stateRunSeq = "run_seq"

// reappearKinds are the kinds whose return after a run without them
// alerts again: access and exposure that can be removed and put back.
// Logins and failed-login hours are unique per time; listening ports come
// and go with normal use.
var reappearKinds = map[Kind]bool{
	KindAuthorizedKey:          true,
	KindAuthorizedKeysLink:     true,
	KindAuthorizedKeysOversize: true,
	KindSecretFileMode:         true,
	KindSecretFileLink:         true,
	KindSecretDirOversize:      true,
}

// EnsureSchema creates obs_security_signal in db (the caller's trace.db)
// if it is missing. It is idempotent.
func EnsureSchema(db SchemaDB) error {
	if _, err := db.Exec(schemaSQL); err != nil {
		return fmt.Errorf("creating obs_security_signal: %w", err)
	}
	// A table created before last_run existed keeps its old shape under
	// CREATE TABLE IF NOT EXISTS: add the column.
	has, err := hasColumn(db, "obs_security_signal", "last_run")
	if err != nil {
		return err
	}
	if !has {
		// Another process may add it first: a duplicate column is done.
		if _, err := db.Exec(`ALTER TABLE obs_security_signal ADD COLUMN last_run INTEGER NOT NULL DEFAULT 0`); err != nil &&
			!strings.Contains(err.Error(), "duplicate column name") {
			return fmt.Errorf("adding obs_security_signal.last_run: %w", err)
		}
	}
	return nil
}

// hasColumn reports whether table has column (table is a constant name).
func hasColumn(db SchemaDB, table, column string) (bool, error) {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false, fmt.Errorf("reading %s columns: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, fmt.Errorf("reading %s columns: %w", table, err)
		}
		if name == column {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("reading %s columns: %w", table, err)
	}
	return false, nil
}

// Upsert records signals as seen at now and returns those that were not in
// the table before (new since the last run), with FirstSeen/LastSeen set.
// A signal already present keeps its first_seen; its last_seen and meta
// are refreshed. Its severity only rises: a signal seen again at a higher
// severity (a failed-login hour crossing the warn threshold) is stored at
// that severity and returned too, with its original first_seen; a lower
// severity keeps the stored one. Duplicates within one call count once.
// An authorized_key whose options (Meta.KeyOptions, Meta.KeyLines)
// changed since the last run is returned too: as high when access widened
// (a line grants something no earlier line did: a lost restriction or a
// changed restriction value, a gained grant), as info when it narrowed; the
// stored row keeps its first_seen and severity. A signal of a reappearKinds
// kind whose row was not seen by the previous Upsert (it was gone and is
// back, counted in runs, not seconds) is returned at its own severity. An
// authorized_key collected without a digest key that has option values
// (their changes cannot be seen) is returned as high every run
// (ChangeUnverified). Every returned signal has Change set. On an empty table every signal is
// new: a caller that wants a quiet first run checks List before the first
// Upsert.
func Upsert(ctx context.Context, db *sql.DB, now time.Time, signals []Signal) ([]Signal, error) {
	return upsert(ctx, db, now, signals, nil)
}

// uncheckedKinds stand for keys that were not read (a file past the read
// limit, or linked out of home): what is behind them can change without a
// trace, so they are returned high on every run while they last.
var uncheckedKinds = map[Kind]bool{
	KindAuthorizedKeysOversize: true,
	KindAuthorizedKeysLink:     true,
}

// probeKinds are the lasting kinds each probe lists (not the point-in-time
// logins): when the probe cannot read its source, what it listed before is
// unknown, not cleared, so those rows are carried.
var probeKinds = map[string][]Kind{
	probeAuthorizedKeys: {KindAuthorizedKey, KindAuthorizedKeysLink, KindAuthorizedKeysOversize},
	probeSecretFiles:    {KindSecretFileMode, KindSecretFileLink, KindSecretDirOversize},
	probeListenPorts:    {KindListenPort},
}

// UpsertReport is Upsert for one Collect run. A probe that did not run in
// full (unavailable or skipped; not the no-digest-key case, which still
// lists every key) did not see its rows, so rows of its kinds seen by the
// previous run are carried into this one: a later good run does not call
// them reappeared.
func UpsertReport(ctx context.Context, db *sql.DB, now time.Time, rep Report) ([]Signal, error) {
	var carry []Kind
	for _, p := range rep.Probes {
		if p.Status != ProbeOK && p.Reason != reasonNoDigestKey {
			carry = append(carry, probeKinds[p.Name]...)
		}
	}
	return upsert(ctx, db, now, rep.Signals, carry)
}

func upsert(ctx context.Context, db *sql.DB, now time.Time, signals []Signal, carry []Kind) ([]Signal, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("starting security signal upsert: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	at := now.Unix()
	var prevRun int64
	err = tx.QueryRowContext(ctx, `SELECT value FROM obs_security_state WHERE name = ?`, stateRunSeq).Scan(&prevRun)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("reading the security run count: %w", err)
	}
	run := prevRun + 1
	var fresh []Signal
	inBatch := map[[2]string]bool{}
	for _, s := range signals {
		if s.Kind == "" || s.Key == "" {
			return nil, errors.New("security signal without kind or key")
		}
		id := [2]string{string(s.Kind), s.Key}
		if inBatch[id] {
			continue
		}
		inBatch[id] = true
		meta, err := json.Marshal(s.Meta)
		if err != nil {
			return nil, fmt.Errorf("encoding %s signal meta: %w", s.Kind, err)
		}
		var (
			oldSev, oldMeta string
			first, lastRun  int64
		)
		err = tx.QueryRowContext(ctx,
			`SELECT severity, first_seen, last_run, meta_json FROM obs_security_signal WHERE kind = ? AND key = ?`,
			string(s.Kind), s.Key).Scan(&oldSev, &first, &lastRun, &oldMeta)
		switch {
		case err == nil:
			change, ownSev := "", s.Severity
			if severityRank(s.Severity) > severityRank(Severity(oldSev)) {
				change = ChangeRaised
			}
			if s.Kind == KindAuthorizedKey {
				switch changed, widened := authorizedKeyChange(oldMeta, s.Meta); {
				case widened:
					change, s.Severity = ChangeWidened, SeverityHigh
				case changed && change == "":
					change, s.Severity = ChangeNarrowed, SeverityInfo
				}
			}
			if reappearKinds[s.Kind] && lastRun < prevRun && (change == "" || change == ChangeNarrowed) {
				change, s.Severity = ChangeReappeared, ownSev
			}
			if uncheckedKinds[s.Kind] && change == "" {
				change, s.Severity = ChangeUnchecked, SeverityHigh
			}
			if s.Kind == KindAuthorizedKey && (change == "" || change == ChangeNarrowed) && unkeyedValueOption(s.Meta.KeyLines) {
				change, s.Severity = ChangeUnverified, SeverityHigh
			}
			raised := change != ""
			sev := oldSev
			if severityRank(s.Severity) > severityRank(Severity(oldSev)) {
				sev = string(s.Severity)
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE obs_security_signal SET last_seen = ?, last_run = ?, meta_json = ?, severity = ? WHERE kind = ? AND key = ?`,
				at, run, string(meta), sev, string(s.Kind), s.Key); err != nil {
				return nil, fmt.Errorf("updating %s signal: %w", s.Kind, err)
			}
			if raised {
				s.Change = change
				s.FirstSeen, s.LastSeen = time.Unix(first, 0), time.Unix(at, 0)
				fresh = append(fresh, s)
			}
			continue
		case !errors.Is(err, sql.ErrNoRows):
			return nil, fmt.Errorf("reading %s signal: %w", s.Kind, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO obs_security_signal(kind, key, meta_json, severity, first_seen, last_seen, last_run) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			string(s.Kind), s.Key, string(meta), string(s.Severity), at, at, run); err != nil {
			return nil, fmt.Errorf("inserting %s signal: %w", s.Kind, err)
		}
		s.Change = ChangeNew
		s.FirstSeen, s.LastSeen = time.Unix(at, 0), time.Unix(at, 0)
		fresh = append(fresh, s)
	}
	for _, k := range carry {
		if _, err := tx.ExecContext(ctx,
			`UPDATE obs_security_signal SET last_run = ? WHERE kind = ? AND last_run = ?`,
			run, string(k), prevRun); err != nil {
			return nil, fmt.Errorf("carrying %s signals: %w", k, err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO obs_security_state(name, value) VALUES (?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value`,
		stateRunSeq, run); err != nil {
		return nil, fmt.Errorf("recording the security run: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing security signals: %w", err)
	}
	return fresh, nil
}

// authorizedKeyChange compares a stored authorized_key meta with a new one
// by options class and option lines; widened when either says so. A stored
// meta that cannot be decoded counts as widened, so a damaged row never
// hides a change; a row without option lines (written before they existed,
// or with no lines) is widened by any current line.
func authorizedKeyChange(stored string, now Meta) (changed, widened bool) {
	var old Meta
	if err := json.Unmarshal([]byte(stored), &old); err != nil {
		return true, true
	}
	cc, cw := keyAccessChange(keyOptionsOf(old), keyOptionsOf(now))
	lc, lw := keyLinesChange(old.KeyLines, now.KeyLines)
	return cc || lc, cw || lw
}

// severityRank orders severities; an unknown one ranks below info.
func severityRank(s Severity) int {
	switch s {
	case SeverityInfo:
		return 1
	case SeverityWarn:
		return 2
	case SeverityHigh:
		return 3
	}
	return 0
}

// Prune deletes signals last seen before olderThan (retention: 90 days
// after last_seen) and returns how many rows went.
func Prune(ctx context.Context, db *sql.DB, olderThan time.Time) (int64, error) {
	res, err := db.ExecContext(ctx, `DELETE FROM obs_security_signal WHERE last_seen < ?`, olderThan.Unix())
	if err != nil {
		return 0, fmt.Errorf("pruning security signals: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("pruning security signals: %w", err)
	}
	return n, nil
}

// List returns every stored signal, newest last_seen first.
func List(ctx context.Context, db *sql.DB) ([]Signal, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT kind, key, meta_json, severity, first_seen, last_seen FROM obs_security_signal ORDER BY last_seen DESC, kind, key`)
	if err != nil {
		return nil, fmt.Errorf("listing security signals: %w", err)
	}
	defer rows.Close()
	var out []Signal
	for rows.Next() {
		var (
			s           Signal
			kind, sev   string
			meta        string
			first, last int64
		)
		if err := rows.Scan(&kind, &s.Key, &meta, &sev, &first, &last); err != nil {
			return nil, fmt.Errorf("reading security signal: %w", err)
		}
		if err := json.Unmarshal([]byte(meta), &s.Meta); err != nil {
			return nil, fmt.Errorf("decoding %s signal meta: %w", kind, err)
		}
		s.Kind, s.Severity = Kind(kind), Severity(sev)
		s.FirstSeen, s.LastSeen = time.Unix(first, 0), time.Unix(last, 0)
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing security signals: %w", err)
	}
	return out, nil
}
