package statedb

import (
	"database/sql"
	"fmt"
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
	// Source-ID mutes live apart from scan rows so rescans, partial scans,
	// and unit removal/return never drop an active mute.
	`CREATE TABLE IF NOT EXISTS trigger_mutes (
		id          TEXT PRIMARY KEY,
		muted_until INTEGER NOT NULL,
		kind        TEXT NOT NULL DEFAULT '',
		source      TEXT NOT NULL DEFAULT ''
	)`,
}

func migrateTriggerTables(tx *sql.Tx) error {
	for _, stmt := range triggerSchemaStatements {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("statedb: create trigger tables: %w", err)
		}
	}
	// One-time migration of existing main DB mutes into trigger_mutes.
	var migrated string
	err := tx.QueryRow(`SELECT value FROM metadata WHERE key = 'trigger_mutes_migrated'`).Scan(&migrated)
	if err == sql.ErrNoRows {
		if _, err := tx.Exec(`
			INSERT OR IGNORE INTO trigger_mutes (id, muted_until, kind, source)
			SELECT id, muted_until, kind, source FROM triggers WHERE muted_until > ?
		`, time.Now().Unix()); err != nil {
			return fmt.Errorf("statedb: migrate trigger mutes: %w", err)
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO metadata (key, value) VALUES ('trigger_mutes_migrated', '1')`); err != nil {
			return fmt.Errorf("statedb: record trigger mutes migration: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("statedb: check trigger mutes migration: %w", err)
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
// keeps every scan-owned column (config path, schedule, unit) and mirrors any
// active mute from trigger_mutes so an older binary sees it too.
func (s *StateDB) UpsertPushedTrigger(row TriggerRow) error {
	now := time.Now().Unix()
	return withBusyRetry(func() error {
		_, err := s.db.Exec(`
			INSERT INTO triggers (id, kind, source, host, verb, target, target_by, target_profile, pushed, inferred, muted_until, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, COALESCE((SELECT muted_until FROM trigger_mutes WHERE id = ? AND muted_until > ?), 0), ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				host = excluded.host,
				verb = CASE WHEN triggers.verb = '' THEN excluded.verb ELSE triggers.verb END,
				target = CASE WHEN triggers.scanned = 1 AND triggers.target != '' THEN triggers.target ELSE excluded.target END,
				target_by = CASE WHEN triggers.scanned = 1 AND triggers.target != '' THEN triggers.target_by ELSE excluded.target_by END,
				target_profile = CASE WHEN triggers.target_profile = '' THEN excluded.target_profile ELSE triggers.target_profile END,
				pushed = 1,
				inferred = excluded.inferred,
				muted_until = MAX(triggers.muted_until, excluded.muted_until),
				updated_at = excluded.updated_at
		`, row.ID, row.Kind, row.Source, row.Host, row.Verb, row.Target, row.TargetBy, row.TargetProfile,
			boolInt(row.Inferred), row.ID, now, now, now)
		return err
	})
}

const TriggerScanStampKey = "triggers_scanned_at"

// TriggerScanStatus identifies paths that discovery could not verify.
// Failed holds definite read errors; Probes holds non-XML plists or script
// read errors that only mark the scan incomplete if the unit was previously listed.
type TriggerScanStatus struct {
	Failed, Probes map[string]bool
	// OnMuteMove reports changes to an unmuted shared source after commit.
	OnMuteMove func(unit, previous, current string)
}

func triggerUnitID(unitKind, unit string) string {
	if (unitKind == "systemd" || unitKind == "launchd") && unit != "" {
		return unitKind + ":" + unit
	}
	return ""
}

type unitKey struct {
	kind, unit string
}

type unitMute struct {
	id    string
	until int64
}

// A shared source has no unique runnable unit. Keep its identity, but never
// let scan order choose a job to run.
func scannedByID(rows []TriggerRow) map[string]TriggerRow {
	byID := make(map[string]TriggerRow, len(rows))
	for _, r := range rows {
		if prev, ok := byID[r.ID]; ok && (prev.UnitKind != r.UnitKind || prev.Unit != r.Unit) {
			r = TriggerRow{ID: r.ID, Kind: r.Kind, Source: r.Source, Host: r.Host}
		}
		byID[r.ID] = r
	}
	return byID
}

// ReplaceScannedTriggers reconciles a complete set of units.
func (s *StateDB) ReplaceScannedTriggers(rows []TriggerRow) error {
	return s.ApplyTriggerScan(rows, nil)
}

// ApplyTriggerScan replaces every scan binding from current evidence alone.
// Unverified bindings are never runnable, expired mutes are pruned, and a scan
// never deletes or moves an active mute. When a certain unique unit changes
// from one named source id to another, its active mute is copied once to the
// new source (later deadline wins) while keeping the old source muted.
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
		if _, err := tx.Exec(`DELETE FROM trigger_mutes WHERE muted_until <= ?`, now); err != nil {
			return err
		}
		complete := len(report.Failed) == 0
		if complete && len(report.Probes) > 0 {
			pathRows, err := tx.Query(`SELECT config_path FROM triggers WHERE scanned = 1 AND config_path != ''`)
			if err != nil {
				return err
			}
			for pathRows.Next() {
				var p string
				if err := pathRows.Scan(&p); err != nil {
					pathRows.Close()
					return err
				}
				if report.Probes[p] {
					complete = false
				}
			}
			pathRows.Close()
			if err := pathRows.Err(); err != nil {
				return err
			}
		}
		oldByUnit := map[unitKey]unitMute{}
		unitRows, err := tx.Query(`
			SELECT COALESCE(NULLIF(t.unit_kind, ''), t.kind), t.unit, t.id,
				MAX(COALESCE(m.muted_until, 0), CASE WHEN t.muted_until > ? THEN t.muted_until ELSE 0 END)
			FROM triggers t
			LEFT JOIN trigger_mutes m ON m.id = t.id AND m.muted_until > ?
			WHERE t.scanned = 1 AND t.unit != ''
				AND (m.muted_until > ? OR t.muted_until > ?)`, now, now, now, now)
		if err != nil {
			return err
		}
		for unitRows.Next() {
			var k unitKey
			var m unitMute
			if err := unitRows.Scan(&k.kind, &k.unit, &m.id, &m.until); err != nil {
				unitRows.Close()
				return err
			}
			if prev, ok := oldByUnit[k]; !ok || m.until > prev.until {
				oldByUnit[k] = m
			}
		}
		unitRows.Close()
		if err := unitRows.Err(); err != nil {
			return err
		}
		byID := scannedByID(rows)
		for _, r := range byID {
			if r.Unit == "" {
				continue
			}
			kind := r.UnitKind
			if kind == "" {
				kind = r.Kind
			}
			old, ok := oldByUnit[unitKey{kind, r.Unit}]
			// Unit-id to source-id: no carry (send checks both, list shows max).
			// Named source a to b: copy once (later deadline wins), keep a.
			if !ok || old.id == r.ID || old.id == triggerUnitID(kind, r.Unit) {
				continue
			}
			if _, err := tx.Exec(`
				INSERT INTO trigger_mutes (id, muted_until, kind, source) VALUES (?, ?, ?, ?)
				ON CONFLICT(id) DO UPDATE SET
					muted_until = MAX(trigger_mutes.muted_until, excluded.muted_until),
					kind = excluded.kind, source = excluded.source
			`, r.ID, old.until, r.Kind, r.Source); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE triggers SET scanned = 2 WHERE scanned = 1`); err != nil {
			return err
		}
		for _, r := range byID {
			if _, err := tx.Exec(`
				INSERT INTO triggers (id, kind, source, host, config_path, verb, target, target_by, target_profile, schedule, unit, unit_kind, scanned, muted_until, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, COALESCE((SELECT muted_until FROM trigger_mutes WHERE id = ? AND muted_until > ?), 0), ?, ?)
				ON CONFLICT(id) DO UPDATE SET
					kind = excluded.kind, host = excluded.host, config_path = excluded.config_path,
					verb = excluded.verb, target = excluded.target, target_by = excluded.target_by,
					target_profile = excluded.target_profile, schedule = excluded.schedule,
					muted_until = MAX(CASE WHEN triggers.muted_until > ? THEN triggers.muted_until ELSE 0 END, excluded.muted_until),
					unit = excluded.unit, unit_kind = excluded.unit_kind, scanned = 1, updated_at = excluded.updated_at
			`, r.ID, r.Kind, r.Source, r.Host, r.ConfigPath, r.Verb, r.Target, r.TargetBy, r.TargetProfile,
				r.Schedule, r.Unit, r.UnitKind, r.ID, now, now, now, now); err != nil {
				return err
			}
		}
		// A previous version can still write a mute to the discovery row
		// after migration. Preserve its deadline before removing that row.
		if _, err := tx.Exec(`
            INSERT INTO trigger_mutes (id, kind, source, muted_until)
            SELECT id, kind, source, muted_until FROM triggers
            WHERE scanned = 2 AND pushed = 0 AND muted_until > ?
            ON CONFLICT(id) DO UPDATE SET muted_until = excluded.muted_until
            WHERE excluded.muted_until > trigger_mutes.muted_until`, now); err != nil {
			return fmt.Errorf("saving mutes from removed triggers: %w", err)
		}
		if _, err := tx.Exec(`DELETE FROM triggers WHERE scanned = 2 AND pushed = 0`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE triggers SET scanned = 0, config_path = '', schedule = '', unit = '', unit_kind = '' WHERE scanned = 2`); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM trigger_fires WHERE trigger_id NOT IN (SELECT id FROM triggers)`); err != nil {
			return err
		}
		if status != nil && complete {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO metadata (key, value) VALUES (?, ?)`, TriggerScanStampKey, strconv.FormatInt(now, 10)); err != nil {
				return fmt.Errorf("recording trigger scan: %w", err)
			}
		}
		// A shared source has no unit on its stored row. Check the original
		// discoveries before losing the old association on the next scan.
		type move struct{ unit, previous, current string }
		var moves []move
		if report.OnMuteMove != nil {
			seen := make(map[move]bool)
			for _, r := range rows {
				if r.Unit == "" || byID[r.ID].Unit != "" {
					continue
				}
				kind := r.UnitKind
				if kind == "" {
					kind = r.Kind
				}
				old, ok := oldByUnit[unitKey{kind, r.Unit}]
				unit := triggerUnitID(kind, r.Unit)
				if !ok || old.id == r.ID || old.id == unit {
					continue
				}
				change := move{unit, old.id, r.ID}
				if seen[change] {
					continue
				}
				seen[change] = true
				var deadline int64
				if err := tx.QueryRow("SELECT muted_until FROM triggers WHERE id = ?", r.ID).Scan(&deadline); err != nil {
					return err
				}
				if deadline <= now {
					moves = append(moves, change)
				}
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		for _, m := range moves {
			report.OnMuteMove(m.unit, m.previous, m.current)
		}
		return nil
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

// TriggerMuteUntil returns the active mute deadline for id (later of
// trigger_mutes and triggers.muted_until so older-binary mutes count), or
// zero when not muted. Retries on SQLITE_BUSY like other reads and writes.
func (s *StateDB) TriggerMuteUntil(id string, now time.Time) (time.Time, error) {
	var until int64
	nowUnix := now.Unix()
	err := withBusyRetry(func() error {
		return s.db.QueryRow(`SELECT MAX(
			COALESCE((SELECT muted_until FROM trigger_mutes WHERE id = ? AND muted_until > ?), 0),
			COALESCE((SELECT muted_until FROM triggers WHERE id = ? AND muted_until > ?), 0)
		)`, id, nowUnix, id, nowUnix).Scan(&until)
	})
	if err != nil {
		return time.Time{}, err
	}
	return timeOrZero(until), nil
}

// SetTriggerMute mutes a trigger source ID until the given time (zero unmutes),
// writing both trigger_mutes and triggers.muted_until. For a uniquely bound
// scanned unit, muting replaces any older unit-id mute and unmuting clears both.
func (s *StateDB) SetTriggerMute(id string, until time.Time) (bool, error) {
	var ok bool
	err := withBusyRetry(func() error {
		ok = false
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		now := time.Now().Unix()
		if _, err := tx.Exec(`DELETE FROM trigger_mutes WHERE muted_until <= ?`, now); err != nil {
			return err
		}
		var kind, source, unit, unitKind string
		var scanned int
		err = tx.QueryRow(`SELECT kind, source, scanned, unit, unit_kind FROM triggers WHERE id = ?`, id).
			Scan(&kind, &source, &scanned, &unit, &unitKind)
		if err == sql.ErrNoRows {
			err = tx.QueryRow(`SELECT kind, source FROM trigger_mutes WHERE id = ? AND muted_until > ?`, id, now).
				Scan(&kind, &source)
		}
		if err == sql.ErrNoRows {
			err = tx.QueryRow(`
				SELECT COALESCE(NULLIF(unit_kind, ''), kind), unit FROM triggers
				WHERE scanned = 1 AND unit != ''
					AND COALESCE(NULLIF(unit_kind, ''), kind) || ':' || unit = ?
				LIMIT 1`, id).Scan(&kind, &source)
		}
		if err == sql.ErrNoRows {
			return tx.Commit()
		}
		if err != nil {
			return err
		}
		ok = true
		var unitID, unitKindResolved string
		if scanned == 1 && unit != "" {
			unitKindResolved = unitKind
			if unitKindResolved == "" {
				unitKindResolved = kind
			}
			if uid := triggerUnitID(unitKindResolved, unit); uid != "" && uid != id {
				unitID = uid
			}
		}
		untilUnix := unixOrZero(until)
		if until.IsZero() || untilUnix <= now {
			if _, err := tx.Exec(`DELETE FROM trigger_mutes WHERE id = ?`, id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE triggers SET muted_until = 0, updated_at = ? WHERE id = ?`, now, id); err != nil {
				return err
			}
			if unitID != "" {
				if _, err := tx.Exec(`DELETE FROM trigger_mutes WHERE id = ?`, unitID); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE triggers SET muted_until = 0, updated_at = ? WHERE id = ?`, now, unitID); err != nil {
					return err
				}
			}
		} else {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO trigger_mutes (id, muted_until, kind, source) VALUES (?, ?, ?, ?)`,
				id, untilUnix, kind, source); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE triggers SET muted_until = ?, updated_at = ? WHERE id = ?`, untilUnix, now, id); err != nil {
				return err
			}
			if unitID != "" {
				var oldUnitMute int64
				if err := tx.QueryRow(`SELECT MAX(
					COALESCE((SELECT muted_until FROM trigger_mutes WHERE id = ? AND muted_until > ?), 0),
					COALESCE((SELECT muted_until FROM triggers WHERE id = ? AND muted_until > ?), 0)
				)`, unitID, now, unitID, now).Scan(&oldUnitMute); err != nil {
					return err
				}
				if oldUnitMute > now {
					if _, err := tx.Exec(`INSERT OR REPLACE INTO trigger_mutes (id, muted_until, kind, source) VALUES (?, ?, ?, ?)`,
						unitID, untilUnix, unitKindResolved, unit); err != nil {
						return err
					}
					if _, err := tx.Exec(`UPDATE triggers SET muted_until = ?, updated_at = ? WHERE id = ?`, untilUnix, now, unitID); err != nil {
						return err
					}
				}
			}
		}
		return tx.Commit()
	})
	if err != nil || !ok {
		return false, err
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

const visibleTriggers = `
	SELECT t.id, t.kind, t.source, t.host, t.config_path, t.verb, t.target, t.target_by, t.target_profile,
		t.schedule, t.unit, t.unit_kind, t.pushed, t.scanned, t.inferred,
		MAX(
			COALESCE(m.muted_until, 0),
			CASE WHEN t.muted_until > ? THEN t.muted_until ELSE 0 END,
			CASE WHEN t.scanned = 1 AND t.unit != '' THEN COALESCE(um.muted_until, 0) ELSE 0 END,
			CASE WHEN t.scanned = 1 AND t.unit != '' AND ut.muted_until > ? THEN ut.muted_until ELSE 0 END
		) AS muted_until, t.created_at, t.updated_at
	FROM triggers t
	LEFT JOIN trigger_mutes m ON m.id = t.id AND m.muted_until > ?
	LEFT JOIN trigger_mutes um ON t.scanned = 1 AND t.unit != '' AND um.id = COALESCE(NULLIF(t.unit_kind, ''), t.kind) || ':' || t.unit AND um.muted_until > ?
	LEFT JOIN triggers ut ON t.scanned = 1 AND t.unit != '' AND ut.id = COALESCE(NULLIF(t.unit_kind, ''), t.kind) || ':' || t.unit
	UNION ALL
	SELECT m.id,
		CASE WHEN m.kind != '' THEN m.kind ELSE substr(m.id, 1, instr(m.id, ':') - 1) END,
		CASE WHEN m.source != '' THEN m.source ELSE substr(m.id, instr(m.id, ':') + 1) END,
		'', '', '', '', '', '', '', '', '', 0, 0, 0, m.muted_until, 0, 0
	FROM trigger_mutes m
	WHERE m.muted_until > ?
		AND NOT EXISTS (SELECT 1 FROM triggers t WHERE t.id = m.id)
		AND NOT EXISTS (SELECT 1 FROM triggers t WHERE t.scanned = 1 AND t.unit != '' AND COALESCE(NULLIF(t.unit_kind, ''), t.kind) || ':' || t.unit = m.id)`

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

// ListTriggers returns every stored trigger (and active absent mutes), ordered by id.
func (s *StateDB) ListTriggers() ([]TriggerRow, error) {
	now := time.Now().Unix()
	rows, err := s.db.Query(`SELECT * FROM (`+visibleTriggers+`) ORDER BY id`, now, now, now, now, now)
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

// GetTrigger returns one trigger (or active absent mute), also matching a live
// scanned unit by its own unit id when it runs under a named source, or
// (nil, nil) when it does not exist.
func (s *StateDB) GetTrigger(id string) (*TriggerRow, error) {
	now := time.Now().Unix()
	r, err := scanTriggerRow(s.db.QueryRow(`SELECT * FROM (`+visibleTriggers+`) WHERE id = ?`, now, now, now, now, now, id))
	if err == sql.ErrNoRows {
		r, err = scanTriggerRow(s.db.QueryRow(`
			SELECT * FROM (`+visibleTriggers+`)
			WHERE scanned = 1 AND unit != ''
				AND COALESCE(NULLIF(unit_kind, ''), kind) || ':' || unit = ?
			ORDER BY id LIMIT 1`, now, now, now, now, now, id))
	}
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
