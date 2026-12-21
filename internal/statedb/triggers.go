package statedb

import (
	"database/sql"
	"fmt"
	"path/filepath"

	"strconv"
	"time"
)

// Triggers (issue #2702): everything that wakes a session. A trigger row is
// one sender (a launchd job, a systemd unit, a watcher, a heartbeat, a
// channel, ...) found either by a tagged send (push) or by the unit scan
// (scan). trigger_fires is its bounded fire log. Both tables are additive
// (CREATE TABLE IF NOT EXISTS), so SchemaVersion does not move.
var triggerSchemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS triggers (
		id           TEXT PRIMARY KEY,
		kind         TEXT NOT NULL,
		source       TEXT NOT NULL,
		host         TEXT NOT NULL DEFAULT '',
		config_path  TEXT NOT NULL DEFAULT '',
		verb         TEXT NOT NULL DEFAULT '',
		target       TEXT NOT NULL DEFAULT '',
		target_by    TEXT NOT NULL DEFAULT '',
		target_profile TEXT NOT NULL DEFAULT '',
		schedule     TEXT NOT NULL DEFAULT '',
		unit         TEXT NOT NULL DEFAULT '',
		unit_kind    TEXT NOT NULL DEFAULT '',
		pushed       INTEGER NOT NULL DEFAULT 0,
		scanned      INTEGER NOT NULL DEFAULT 0,
		inferred     INTEGER NOT NULL DEFAULT 0,
		muted_until  INTEGER NOT NULL DEFAULT 0,
		created_at   INTEGER NOT NULL,
		updated_at   INTEGER NOT NULL
	)`,
	// A source ID can represent several units or be reused by a different
	// job. Preserve the individual identities even when no binding is safe.
	`CREATE TABLE IF NOT EXISTS trigger_scan_targets (
		unit_kind TEXT NOT NULL, unit TEXT NOT NULL, target TEXT NOT NULL, target_profile TEXT NOT NULL,
		id TEXT NOT NULL, config_path TEXT NOT NULL, last_seen INTEGER NOT NULL,
		misses INTEGER NOT NULL, muted_until INTEGER NOT NULL,
		PRIMARY KEY (unit_kind, unit, target, target_profile)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_trigger_scan_id ON trigger_scan_targets(id)`,
	`CREATE TABLE IF NOT EXISTS trigger_fires (
		id                INTEGER PRIMARY KEY AUTOINCREMENT,
		trigger_id        TEXT NOT NULL,
		ts                INTEGER NOT NULL,
		target            TEXT NOT NULL DEFAULT '',
		target_session_id TEXT NOT NULL DEFAULT '',
		outcome           TEXT NOT NULL DEFAULT '',
		line              TEXT NOT NULL DEFAULT '',
		text_hash         TEXT NOT NULL DEFAULT '',
		noop              INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS idx_trigger_fires_trigger_ts ON trigger_fires(trigger_id, ts DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_trigger_fires_session_ts ON trigger_fires(target_session_id, ts DESC)`,
}

func migrateTriggerTables(e execer) error {
	for _, stmt := range triggerSchemaStatements {
		if _, err := e.Exec(stmt); err != nil {
			return fmt.Errorf("statedb: create trigger tables: %w", err)
		}
	}
	return nil
}

// Fire log retention: fires older than TriggerFireRetention are dropped and at
// most TriggerFireMaxPerTrigger rows are kept per trigger. Both run on every
// insert, so the log stays bounded without a sweeper.
const (
	TriggerFireRetention     = 7 * 24 * time.Hour
	TriggerFireMaxPerTrigger = 2000
)

// triggersRevKey is the metadata key bumped on every trigger write. Readers
// (the TUI panel) poll it to refresh live without rereading the tables.
const triggersRevKey = "triggers_rev"

// TriggerRow is one trigger as stored.
type TriggerRow struct {
	ID            string
	Kind          string
	Source        string
	Host          string
	ConfigPath    string
	Verb          string
	Target        string
	TargetBy      string
	TargetProfile string
	Schedule      string
	Unit          string
	UnitKind      string // launchd | systemd: the scanned unit behind the trigger
	Pushed        bool
	Scanned       bool
	Inferred      bool
	MutedUntil    time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// TriggerFireRow is one entry of a trigger's fire log.
type TriggerFireRow struct {
	ID              int64
	TriggerID       string
	TS              time.Time
	Target          string
	TargetSessionID string
	Outcome         string
	Line            string
	TextHash        string
	Noop            bool
}

// TriggerStats is the per-trigger aggregate the list view needs.
type TriggerStats struct {
	LastFire *TriggerFireRow
	// LastActive is the newest fire that was not muted: a muted fire says
	// nothing about the trigger's own health.
	LastActive *TriggerFireRow
	Fires24h   int
	Noops24h   int
	FiresByID  map[string]int // target session id -> fires in 24h
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func timeOrZero(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(v, 0).UTC()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// UpsertPushedTrigger records that a tagged send came from this trigger. It
// keeps every scan-owned column (config path, schedule, unit) and the mute.
func (s *StateDB) UpsertPushedTrigger(row TriggerRow) error {
	now := time.Now().Unix()
	return withBusyRetry(func() error {
		_, err := s.db.Exec(`
			INSERT INTO triggers (id, kind, source, host, verb, target, target_by, target_profile, pushed, inferred, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				host = excluded.host,
				verb = CASE WHEN triggers.verb = '' THEN excluded.verb ELSE triggers.verb END,
				target = CASE WHEN triggers.scanned = 1 AND triggers.target != '' THEN triggers.target ELSE excluded.target END,
				target_by = CASE WHEN triggers.scanned = 1 AND triggers.target != '' THEN triggers.target_by ELSE excluded.target_by END,
				target_profile = CASE WHEN triggers.target_profile = '' THEN excluded.target_profile ELSE triggers.target_profile END,
				pushed = 1,
				inferred = excluded.inferred,
				updated_at = excluded.updated_at
		`, row.ID, row.Kind, row.Source, row.Host, row.Verb, row.Target, row.TargetBy, row.TargetProfile,
			boolInt(row.Inferred), now, now)
		return err
	})
}

type scanTarget struct {
	unitKind, unit, target, profile string
}

const (
	TriggerScanStampKey = "triggers_scanned_at"
	// Allow two transient read failures. At the third miss or a week
	// since verification, drop the scan data even if reads keep failing.
	maxScanMisses = 3
	maxScanAge    = 7 * 24 * time.Hour
)

// TriggerScanStatus identifies units that discovery could not verify.
// Probes are failed guesses at script paths, relevant only for known jobs.
type TriggerScanStatus struct {
	Failed, Probes map[string]bool
}

func (r TriggerRow) scanKey() scanTarget {
	kind := r.UnitKind
	if kind == "" {
		kind = r.Kind
		switch filepath.Ext(r.ConfigPath) {
		case ".service":
			kind = "systemd"
		case ".plist":
			kind = "launchd"
		}
	}
	return scanTarget{kind, r.Unit, r.Target, r.TargetProfile}
}

type scanRecord struct {
	id, path    string
	seen, until int64
	misses      int
}

// Snapshot before any upsert replaces the old metadata. Read ordinary
// bindings directly (including pre-upgrade rows). Only ambiguous and
// missing units need separate records between scans. A record with zero
// misses is a member of a shared source and uses that source's live mute.
func scannedMutes(tx *sql.Tx, now int64) (map[scanTarget]scanRecord, error) {
	rows, err := tx.Query(`
		SELECT unit_kind, '', unit, target, target_profile, id, config_path, last_seen, misses,
			CASE WHEN misses=0 THEN COALESCE((SELECT muted_until FROM triggers WHERE id=t.id),0) ELSE muted_until END
		FROM trigger_scan_targets t
		UNION ALL
		SELECT unit_kind, kind, unit, target, target_profile, id, config_path, updated_at, 0, muted_until
		FROM triggers WHERE scanned=1 AND unit!=''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	mutes := make(map[scanTarget]scanRecord)
	for rows.Next() {
		var row TriggerRow
		var r scanRecord
		if err := rows.Scan(&row.UnitKind, &row.Kind, &row.Unit, &row.Target, &row.TargetProfile,
			&r.id, &row.ConfigPath, &r.seen, &r.misses, &r.until); err != nil {
			return nil, err
		}
		k := row.scanKey()
		r.path = row.ConfigPath
		if r.until <= now {
			r.until = 0
		}
		r.until = max(mutes[k].until, r.until)
		mutes[k] = r
	}
	return mutes, rows.Err()
}

// A shared source has no unique runnable unit. Keep its identity and the
// longest applicable mute, but never let scan order choose a job to run.
func scannedByID(rows []TriggerRow, mutes map[scanTarget]scanRecord) map[string]TriggerRow {
	byID := make(map[string]TriggerRow, len(rows))
	for _, r := range rows {
		until := mutes[r.scanKey()].until
		if prev, ok := byID[r.ID]; ok {
			until = max(until, unixOrZero(prev.MutedUntil))
			if prev.UnitKind != r.UnitKind || prev.Unit != r.Unit {
				r = TriggerRow{ID: r.ID, Kind: r.Kind, Source: r.Source, Host: r.Host}
			}
		}
		r.MutedUntil = timeOrZero(until)
		byID[r.ID] = r
	}
	return byID
}

// reconcileTargets consumes matching deadlines, including when a scanner
// upgrade changes the source ID. Only the exact target can reclaim a mute.
func reconcileTargets(tx *sql.Tx, rows []TriggerRow, status TriggerScanStatus, now int64) (map[string]TriggerRow, bool, error) {
	old, err := scannedMutes(tx, now)
	if err != nil {
		return nil, false, err
	}
	byID := scannedByID(rows, old)
	if _, err := tx.Exec(`DELETE FROM trigger_scan_targets`); err != nil {
		return nil, false, err
	}
	save := func(k scanTarget, r scanRecord) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO trigger_scan_targets
			(unit_kind,unit,target,target_profile,id,config_path,last_seen,misses,muted_until)
			VALUES (?,?,?,?,?,?,?,?,?)`, k.unitKind, k.unit, k.target, k.profile, r.id, r.path, r.seen, r.misses, r.until)
		return err
	}
	for _, r := range rows {
		k := r.scanKey()
		delete(old, k)
		if byID[r.ID].Unit == "" && r.Unit != "" {
			if err := save(k, scanRecord{id: r.ID, path: r.ConfigPath, seen: now}); err != nil {
				return nil, false, err
			}
		}
	}
	complete := len(status.Failed) == 0
	for k, r := range old {
		uncertain := status.Failed[r.path] || status.Failed[filepath.Dir(r.path)] || status.Probes[r.path]
		if uncertain {
			complete = false
		}
		r.misses++
		if !uncertain || r.misses >= maxScanMisses || now-r.seen >= int64(maxScanAge/time.Second) {
			if r.until == 0 {
				continue
			}
			// A detached deadline has no runnable metadata or scan history.
			r.path, r.seen, r.misses = "", 0, maxScanMisses
		}
		if err := save(k, r); err != nil {
			return nil, false, err
		}
	}
	return byID, complete, nil
}

// ReplaceScannedTriggers reconciles a complete set of units.
func (s *StateDB) ReplaceScannedTriggers(rows []TriggerRow) error {
	return s.ApplyTriggerScan(rows, nil)
}

// ApplyTriggerScan replaces every binding from current evidence alone.
// An incomplete scan can retain an unbound row, never its run command.
func (s *StateDB) ApplyTriggerScan(rows []TriggerRow, status *TriggerScanStatus) error {
	var report TriggerScanStatus
	if status != nil {
		report = *status
	}
	now := time.Now().Unix()
	return withBusyRetry(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		byID, complete, err := reconcileTargets(tx, rows, report, now)
		if err != nil {
			return fmt.Errorf("reconciling trigger targets: %w", err)
		}
		if _, err := tx.Exec(`UPDATE triggers SET scanned=0,config_path='',schedule='',unit='',unit_kind='',
			muted_until=0, verb=CASE WHEN pushed=1 THEN verb ELSE '' END,
			target=CASE WHEN pushed=1 THEN target ELSE '' END,
			target_by=CASE WHEN pushed=1 THEN target_by ELSE '' END,
			target_profile=CASE WHEN pushed=1 THEN target_profile ELSE '' END
			WHERE scanned=1`); err != nil {
			return fmt.Errorf("clearing trigger bindings: %w", err)
		}
		for _, r := range byID {
			if _, err := tx.Exec(`
				INSERT INTO triggers (id, kind, source, host, config_path, verb, target, target_by, target_profile, schedule, unit, unit_kind, scanned, muted_until, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?)
				ON CONFLICT(id) DO UPDATE SET
					kind = excluded.kind, host = excluded.host, config_path = excluded.config_path,
					verb = excluded.verb, target = excluded.target, target_by = excluded.target_by,
					target_profile = excluded.target_profile, schedule = excluded.schedule,
					muted_until = CASE WHEN triggers.pushed=1 THEN MAX(triggers.muted_until, excluded.muted_until)
						ELSE excluded.muted_until END,
					unit = excluded.unit, unit_kind = excluded.unit_kind, scanned = 1, updated_at = excluded.updated_at
			`, r.ID, r.Kind, r.Source, r.Host, r.ConfigPath, r.Verb, r.Target, r.TargetBy, r.TargetProfile,
				r.Schedule, r.Unit, r.UnitKind, unixOrZero(r.MutedUntil), now, now); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM triggers WHERE scanned=0 AND pushed=0
			AND id NOT IN (SELECT id FROM trigger_scan_targets WHERE misses>0 AND misses<?)`, maxScanMisses); err != nil {
			return fmt.Errorf("pruning absent triggers: %w", err)
		}
		if status != nil && complete {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO metadata (key,value) VALUES (?,?)`, TriggerScanStampKey, strconv.FormatInt(now, 10)); err != nil {
				return fmt.Errorf("recording trigger scan: %w", err)
			}
		}
		if _, err := tx.Exec(`DELETE FROM trigger_fires WHERE trigger_id NOT IN (SELECT id FROM triggers)`); err != nil {
			return err
		}
		return tx.Commit()
	})
}

// RecordTriggerFire appends one fire and applies the retention bounds. The
// fire counts as a no-op when its text hash equals the previous fire's hash
// for the same trigger (the same message again changes nothing).
func (s *StateDB) RecordTriggerFire(f TriggerFireRow) (TriggerFireRow, error) {
	if f.TS.IsZero() {
		f.TS = time.Now()
	}
	err := withBusyRetry(func() error {
		var prev string
		err := s.db.QueryRow(`SELECT text_hash FROM trigger_fires WHERE trigger_id = ? ORDER BY ts DESC, id DESC LIMIT 1`, f.TriggerID).Scan(&prev)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		f.Noop = f.TextHash != "" && prev == f.TextHash
		res, err := s.db.Exec(`
			INSERT INTO trigger_fires (trigger_id, ts, target, target_session_id, outcome, line, text_hash, noop)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`, f.TriggerID, f.TS.Unix(), f.Target, f.TargetSessionID, f.Outcome, f.Line, f.TextHash, boolInt(f.Noop))
		if err != nil {
			return err
		}
		f.ID, _ = res.LastInsertId()
		return nil
	})
	if err != nil {
		return f, err
	}
	if err := s.pruneTriggerFires(f.TriggerID, f.TS); err != nil {
		return f, err
	}
	return f, s.bumpTriggersRev()
}

func (s *StateDB) pruneTriggerFires(triggerID string, now time.Time) error {
	return withBusyRetry(func() error {
		if _, err := s.db.Exec(`DELETE FROM trigger_fires WHERE ts < ?`, now.Add(-TriggerFireRetention).Unix()); err != nil {
			return err
		}
		_, err := s.db.Exec(`
			DELETE FROM trigger_fires WHERE trigger_id = ? AND id NOT IN (
				SELECT id FROM trigger_fires WHERE trigger_id = ? ORDER BY ts DESC, id DESC LIMIT ?
			)`, triggerID, triggerID, TriggerFireMaxPerTrigger)
		return err
	})
}

// SetTriggerMute mutes a trigger until the given time (zero unmutes). It
// reports whether the trigger exists.
func (s *StateDB) SetTriggerMute(id string, until time.Time) (bool, error) {
	var ok bool
	err := withBusyRetry(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		now := time.Now().Unix()
		result, err := tx.Exec(`UPDATE triggers SET muted_until=?,updated_at=? WHERE id=?`, unixOrZero(until), now, id)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		// Explicit unmute clears every outstanding deadline for this
		// source, even if its original trigger row has already been pruned.
		result, err = tx.Exec(`UPDATE trigger_scan_targets SET muted_until=?
			WHERE id=? AND misses>0 AND (muted_until>? OR misses<?)
			AND (?=0 OR NOT EXISTS (SELECT 1 FROM triggers WHERE id=? AND scanned=1))`,
			unixOrZero(until), id, now, maxScanMisses, unixOrZero(until), id)
		if err != nil {
			return err
		}
		m, err := result.RowsAffected()
		if err != nil {
			return err
		}
		ok = n+m > 0
		if until.IsZero() {
			if _, err := tx.Exec(`DELETE FROM trigger_scan_targets WHERE id=? AND misses>=?`, id, maxScanMisses); err != nil {
				return fmt.Errorf("clearing preserved trigger mutes: %w", err)
			}
		}
		return tx.Commit()
	})
	if err != nil || !ok {
		return ok, err
	}
	return true, s.bumpTriggersRev()
}

// BumpTriggersRev marks the trigger tables changed (scan, mute) for live readers.
func (s *StateDB) BumpTriggersRev() error { return s.bumpTriggersRev() }

func (s *StateDB) bumpTriggersRev() error {
	return withBusyRetry(func() error {
		return s.SetMeta(triggersRevKey, strconv.FormatInt(time.Now().UnixNano(), 10))
	})
}

// TriggersRev returns the last trigger write stamp ("" when never written).
func (s *StateDB) TriggersRev() (string, error) { return s.GetMeta(triggersRevKey) }

func scanTriggerRow(sc interface{ Scan(...any) error }) (TriggerRow, error) {
	var r TriggerRow
	var pushed, scanned, inferred int
	var muted, created, updated int64
	err := sc.Scan(&r.ID, &r.Kind, &r.Source, &r.Host, &r.ConfigPath, &r.Verb, &r.Target, &r.TargetBy,
		&r.TargetProfile, &r.Schedule, &r.Unit, &r.UnitKind, &pushed, &scanned, &inferred, &muted, &created, &updated)
	r.Pushed, r.Scanned, r.Inferred = pushed == 1, scanned == 1, inferred == 1
	r.MutedUntil, r.CreatedAt, r.UpdatedAt = timeOrZero(muted), timeOrZero(created), timeOrZero(updated)
	return r, err
}

// Project a pruned job's active mute for receiver lookups and --all.
// A send during absence can create a push row. Show its matching mute
// without copying the deadline into an independent push policy.
const visibleTriggers = `SELECT id, kind, source, host, config_path, verb, target, target_by, target_profile,
		schedule, unit, unit_kind, pushed, scanned, inferred,
		CASE WHEN scanned=1 THEN muted_until ELSE MAX(muted_until, COALESCE((
			SELECT MAX(t.muted_until) FROM trigger_scan_targets t
			WHERE t.id=triggers.id AND t.muted_until>unixepoch()
				AND (triggers.pushed=0 OR (t.target=triggers.target AND t.target_profile=triggers.target_profile))
		),0)) END AS muted_until, created_at, updated_at
	FROM triggers
	UNION ALL
	SELECT id, substr(id,1,instr(id,':')-1), substr(id,instr(id,':')+1),
		'','','','','','','','','',0,0,0,MAX(muted_until),0,0
	FROM trigger_scan_targets t WHERE muted_until>unixepoch()
		AND NOT EXISTS (SELECT 1 FROM triggers WHERE id=t.id)
	GROUP BY id`

// ListTriggers returns every stored trigger, ordered by id.
func (s *StateDB) ListTriggers() ([]TriggerRow, error) {
	rows, err := s.db.Query(visibleTriggers + ` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TriggerRow
	for rows.Next() {
		r, err := scanTriggerRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetTrigger returns one trigger, or (nil, nil) when it does not exist.
func (s *StateDB) GetTrigger(id string) (*TriggerRow, error) {
	r, err := scanTriggerRow(s.db.QueryRow(`SELECT * FROM (`+visibleTriggers+`) WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

const triggerFireColumns = `id, trigger_id, ts, target, target_session_id, outcome, line, text_hash, noop`

func scanTriggerFire(sc interface{ Scan(...any) error }) (TriggerFireRow, error) {
	var f TriggerFireRow
	var ts int64
	var noop int
	err := sc.Scan(&f.ID, &f.TriggerID, &ts, &f.Target, &f.TargetSessionID, &f.Outcome, &f.Line, &f.TextHash, &noop)
	f.TS, f.Noop = time.Unix(ts, 0).UTC(), noop == 1
	return f, err
}

// ListTriggerFires returns the newest fires of one trigger, newest first.
func (s *StateDB) ListTriggerFires(triggerID string, limit int) ([]TriggerFireRow, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT `+triggerFireColumns+` FROM trigger_fires WHERE trigger_id = ? ORDER BY ts DESC, id DESC LIMIT ?`, triggerID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TriggerFireRow
	for rows.Next() {
		f, err := scanTriggerFire(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// TriggerStatsSince aggregates the fire log for every trigger: the last fire,
// and fires / no-op fires since the given time.
func (s *StateDB) TriggerStatsSince(since time.Time) (map[string]*TriggerStats, error) {
	out := map[string]*TriggerStats{}
	get := func(id string) *TriggerStats {
		st := out[id]
		if st == nil {
			st = &TriggerStats{FiresByID: map[string]int{}}
			out[id] = st
		}
		return st
	}
	rows, err := s.db.Query(`
		SELECT trigger_id, target_session_id, COUNT(*), SUM(noop) FROM trigger_fires
		WHERE ts >= ? GROUP BY trigger_id, target_session_id`, since.Unix())
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, sid string
		var n, noops int
		if err := rows.Scan(&id, &sid, &n, &noops); err != nil {
			rows.Close()
			return nil, err
		}
		st := get(id)
		st.Fires24h += n
		st.Noops24h += noops
		if sid != "" {
			st.FiresByID[sid] += n
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	active, err := s.db.Query(`
		SELECT ` + triggerFireColumns + ` FROM trigger_fires f
		WHERE f.id = (SELECT g.id FROM trigger_fires g WHERE g.trigger_id = f.trigger_id AND g.outcome != 'muted' ORDER BY g.ts DESC, g.id DESC LIMIT 1)`)
	if err != nil {
		return nil, err
	}
	for active.Next() {
		f, err := scanTriggerFire(active)
		if err != nil {
			active.Close()
			return nil, err
		}
		fc := f
		get(f.TriggerID).LastActive = &fc
	}
	active.Close()
	if err := active.Err(); err != nil {
		return nil, err
	}
	last, err := s.db.Query(`
		SELECT ` + triggerFireColumns + ` FROM trigger_fires f
		WHERE f.id = (SELECT g.id FROM trigger_fires g WHERE g.trigger_id = f.trigger_id ORDER BY g.ts DESC, g.id DESC LIMIT 1)`)
	if err != nil {
		return nil, err
	}
	defer last.Close()
	for last.Next() {
		f, err := scanTriggerFire(last)
		if err != nil {
			return nil, err
		}
		fc := f
		get(f.TriggerID).LastFire = &fc
	}
	return out, last.Err()
}
