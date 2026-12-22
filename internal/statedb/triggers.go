package statedb

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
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
		source_muted_until INTEGER NOT NULL DEFAULT 0,
		verified_at  INTEGER NOT NULL DEFAULT 0,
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
	`CREATE TABLE IF NOT EXISTS trigger_failed_probes (config_path TEXT PRIMARY KEY)`,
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
	MuteTargets   []TriggerMuteTarget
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
				target = CASE WHEN triggers.scanned = 1 THEN triggers.target ELSE excluded.target END,
				target_by = CASE WHEN triggers.scanned = 1 THEN triggers.target_by ELSE excluded.target_by END,
				target_profile = CASE WHEN triggers.scanned = 0 AND triggers.target_profile = '' THEN excluded.target_profile ELSE triggers.target_profile END,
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
	maxScanMisses         = 3
	maxScanAge            = 7 * 24 * time.Hour
	defaultTriggerProfile = "default"
)

// SetDefaultProfile records the host's configured default profile so trigger
// scan keys and receiver lookups canonicalize implicit (empty) profiles to the
// same effective profile.
func (s *StateDB) SetDefaultProfile(profile string) {
	if s == nil {
		return
	}
	s.defaultProfile = strings.TrimSpace(profile)
}

func (s *StateDB) effectiveDefaultProfile() string {
	if s != nil && s.defaultProfile != "" {
		return s.defaultProfile
	}
	return defaultTriggerProfile
}

func (s *StateDB) canonicalProfile(profile string) string {
	if p := strings.TrimSpace(profile); p != "" {
		return p
	}
	return s.effectiveDefaultProfile()
}

// TriggerScanStatus identifies units that discovery could not verify.
// Probes are failed guesses at script paths, relevant only for known jobs.
type TriggerScanStatus struct {
	Failed, Probes map[string]bool
}

func (r TriggerRow) scanKey(defaultProfile string) scanTarget {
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
	profile := strings.TrimSpace(r.TargetProfile)
	if profile == "" {
		profile = defaultProfile
	}
	return scanTarget{kind, r.Unit, r.Target, profile}
}

type scanRecord struct {
	id, path    string
	seen, until int64
	misses      int
	bound       bool // stored on a unique scanned row, including legacy bindings
}

// A unique binding owns its deadline directly. Shared and absent bindings
// own theirs in trigger_scan_targets. Never read a shared source aggregate
// back as the policy of any member. An empty id selects all sources.
func scannedMutes(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, id string, now int64, defaultProfile string) (map[scanTarget]scanRecord, error) {
	const policies = `
		SELECT unit_kind, '', unit, target, target_profile, id, config_path, last_seen, misses, muted_until, 0
		FROM trigger_scan_targets WHERE misses<? OR muted_until>?
		UNION ALL
		SELECT unit_kind, kind, unit, target, target_profile, id, config_path,
			CASE WHEN verified_at>0 THEN verified_at ELSE updated_at END, 0, muted_until, 1
		FROM triggers WHERE scanned=1 AND unit!=''`
	query, args := policies, []any{maxScanMisses, now}
	if id != "" {
		// Keep receiver lookups indexed by source.
		query = "SELECT * FROM (" + policies + ") WHERE id=?"
		args = append(args, id)
	}
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	mutes := make(map[scanTarget]scanRecord)
	for rows.Next() {
		var row TriggerRow
		var r scanRecord
		if err := rows.Scan(&row.UnitKind, &row.Kind, &row.Unit, &row.Target, &row.TargetProfile,
			&r.id, &row.ConfigPath, &r.seen, &r.misses, &r.until, &r.bound); err != nil {
			return nil, err
		}
		k := row.scanKey(defaultProfile)
		r.path = row.ConfigPath
		if r.until <= now {
			r.until = 0
		}
		r.until = max(mutes[k].until, r.until)
		mutes[k] = r
	}
	return mutes, rows.Err()
}

// A shared source has no unique runnable binding. Its receiver deadline
// is derived at read time, so changing one member takes effect immediately.
func scannedByID(rows []TriggerRow, mutes map[scanTarget]scanRecord, defaultProfile string) map[string]TriggerRow {
	byID := make(map[string]TriggerRow, len(rows))
	for _, r := range rows {
		r.MutedUntil = timeOrZero(mutes[r.scanKey(defaultProfile)].until)
		if prev, ok := byID[r.ID]; ok && prev.scanKey(defaultProfile) != r.scanKey(defaultProfile) {
			r = TriggerRow{ID: r.ID, Kind: r.Kind, Source: r.Source, Host: r.Host}
		}
		byID[r.ID] = r
	}
	return byID
}

func (s TriggerScanStatus) unresolved(path string) bool {
	return path != "" && (s.Failed[path] || s.Failed[filepath.Dir(path)] || s.Probes[path])
}

// Remember only unresolved paths of previously discovered jobs. This has
// its own bound, independent of the lifetime of bindings and mute policies.
// A successful read or confirmed removal forgets the path immediately.
func reconcileProbes(tx *sql.Tx, status TriggerScanStatus, old map[scanTarget]scanRecord) (bool, error) {
	const maxFailedProbes = 500 // one full discovery budget
	pending := make(map[string]bool)
	for _, r := range old {
		if status.unresolved(r.path) {
			pending[r.path] = true
		}
	}
	rows, err := tx.Query(`SELECT config_path FROM trigger_failed_probes`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return false, err
		}
		if status.unresolved(path) || path == "" && (len(status.Failed) > 0 || len(status.Probes) > 0) {
			pending[path] = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`DELETE FROM trigger_failed_probes`); err != nil {
		return false, err
	}
	// A shifting scan budget can leave more than one batch unresolved.
	// In overflow, stay partial until a scan has no failures or probes.
	if len(pending) > maxFailedProbes || pending[""] {
		pending = map[string]bool{"": true}
	}
	for path := range pending {
		if _, err := tx.Exec(`INSERT INTO trigger_failed_probes VALUES (?)`, path); err != nil {
			return false, err
		}
	}
	return len(status.Failed) == 0 && len(pending) == 0, nil
}

// reconcileTargets consumes matching deadlines, including when a scanner
// upgrade changes the source ID. Only the exact target can reclaim a mute.
func reconcileTargets(tx *sql.Tx, rows []TriggerRow, status TriggerScanStatus, now int64, defaultProfile string) (map[string]TriggerRow, bool, error) {
	old, err := scannedMutes(tx, "", now, defaultProfile)
	if err != nil {
		return nil, false, err
	}
	byID := scannedByID(rows, old, defaultProfile)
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
		k := r.scanKey(defaultProfile)
		if byID[r.ID].Unit == "" && r.Unit != "" {
			if err := save(k, scanRecord{id: r.ID, path: r.ConfigPath, seen: now, until: old[k].until}); err != nil {
				return nil, false, err
			}
		}
	}
	for _, r := range rows {
		delete(old, r.scanKey(defaultProfile))
	}
	complete, err := reconcileProbes(tx, status, old)
	if err != nil {
		return nil, false, err
	}
	for k, r := range old {
		uncertain := status.unresolved(r.path)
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
	return s.applyTriggerScanAt(rows, status, time.Now().Unix())
}

func (s *StateDB) applyTriggerScanAt(rows []TriggerRow, status *TriggerScanStatus, now int64) error {
	var report TriggerScanStatus
	if status != nil {
		report = *status
	}
	defaultProfile := s.effectiveDefaultProfile()
	return withBusyRetry(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		byID, complete, err := reconcileTargets(tx, rows, report, now, defaultProfile)
		if err != nil {
			return fmt.Errorf("reconciling trigger targets: %w", err)
		}
		// Preserve any push-only mute as an independent source-level policy
		// before clearing or updating scanned bindings, without copying it
		// into individual unit policies.
		if _, err := tx.Exec(`UPDATE triggers
			SET source_muted_until = CASE WHEN muted_until > ? THEN muted_until ELSE 0 END
			WHERE scanned = 0 AND pushed = 1`, now); err != nil {
			return fmt.Errorf("preserving source-level mutes: %w", err)
		}
		if _, err := tx.Exec(`UPDATE triggers SET scanned=0,config_path='',schedule='',unit='',unit_kind='',
			verified_at=0,
			source_muted_until=CASE WHEN source_muted_until>? THEN source_muted_until ELSE 0 END,
			muted_until=CASE WHEN pushed=1 AND source_muted_until>? THEN source_muted_until ELSE 0 END,
			verb=CASE WHEN pushed=1 THEN verb ELSE '' END,
			target=CASE WHEN pushed=1 THEN target ELSE '' END,
			target_by=CASE WHEN pushed=1 THEN target_by ELSE '' END,
			target_profile=CASE WHEN pushed=1 THEN target_profile ELSE '' END
			WHERE scanned=1`, now, now); err != nil {
			return fmt.Errorf("clearing trigger bindings: %w", err)
		}
		for _, r := range byID {
			if _, err := tx.Exec(`
				INSERT INTO triggers (id, kind, source, host, config_path, verb, target, target_by, target_profile, schedule, unit, unit_kind, scanned, muted_until, verified_at, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?)
				ON CONFLICT(id) DO UPDATE SET
					kind = excluded.kind, host = excluded.host, config_path = excluded.config_path,
					verb = excluded.verb, target = excluded.target, target_by = excluded.target_by,
					target_profile = excluded.target_profile, schedule = excluded.schedule,
					muted_until = CASE WHEN excluded.unit = '' THEN triggers.source_muted_until ELSE excluded.muted_until END,
					unit = excluded.unit, unit_kind = excluded.unit_kind, scanned = 1,
					verified_at = excluded.verified_at, updated_at = excluded.updated_at
			`, r.ID, r.Kind, r.Source, r.Host, r.ConfigPath, r.Verb, r.Target, r.TargetBy, r.TargetProfile,
				r.Schedule, r.Unit, r.UnitKind, unixOrZero(r.MutedUntil), now, now, now); err != nil {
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

// TriggerMuteTarget describes one policy, never a runnable command.
type TriggerMuteTarget struct {
	MuteID     string     `json:"mute_id"`
	UnitKind   string     `json:"unit_kind"`
	Unit       string     `json:"unit"`
	Target     string     `json:"target"`
	Profile    string     `json:"target_profile"`
	Present    bool       `json:"present"`
	MutedUntil *time.Time `json:"muted_until,omitempty"`
}

// Escape each component separately so slashes and empty fields round-trip.
// The prefix cannot collide with a normal kind:name trigger ID.
func (k scanTarget) muteID(id string) string {
	return "@mute/" + url.QueryEscape(id) + "/" + url.QueryEscape(k.unitKind) + "/" +
		url.QueryEscape(k.unit) + "/" + url.QueryEscape(k.target) + "/" + url.QueryEscape(k.profile)
}

// TriggerMuteSource returns the source to look up before a mute operation.
// The full selector is checked against the current keys inside the write.
func TriggerMuteSource(selector string) string {
	if rest, ok := strings.CutPrefix(selector, "@mute/"); ok {
		part, _, _ := strings.Cut(rest, "/")
		id, err := url.QueryUnescape(part)
		if err != nil {
			return ""
		}
		return id
	}
	return selector
}

// TriggerMuteForSend narrows a source to the scheduler identity when it
// is known. Without a unit, aggregate matching current members, falling
// back to retained policies only while the whole source is absent. A
// source-level policy (from a prior push-only mute) applies independently
// alongside unit-level deadlines, and the later deadline wins.
func (s *StateDB) TriggerMuteForSend(id, kind, unit, target, profile string, now time.Time) (time.Time, error) {
	nowUnix := now.Unix()
	defaultProfile := s.effectiveDefaultProfile()
	profile = s.canonicalProfile(profile)

	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = tx.Rollback() }()

	targets, err := scannedMutes(tx, id, nowUnix, defaultProfile)
	if err != nil {
		return time.Time{}, err
	}
	s.runTriggerMuteReadHook()

	var sourceUntil int64
	var scanned, pushed int
	var mutedUntil, srcMuted int64
	err = tx.QueryRow(`SELECT scanned, pushed, muted_until, source_muted_until FROM triggers WHERE id=?`, id).
		Scan(&scanned, &pushed, &mutedUntil, &srcMuted)
	if err != nil && err != sql.ErrNoRows {
		return time.Time{}, err
	}
	if err == nil {
		if scanned == 0 && pushed == 1 {
			sourceUntil = mutedUntil
		} else if scanned == 1 {
			sourceUntil = srcMuted
		}
		if sourceUntil <= nowUnix {
			sourceUntil = 0
		}
	}

	if len(targets) == 0 {
		return timeOrZero(sourceUntil), nil
	}
	if unit != "" {
		return timeOrZero(max(sourceUntil, targets[scanTarget{kind, unit, target, profile}].until)), nil
	}
	var current, retained int64
	var present bool
	for k, r := range targets {
		present = present || r.misses == 0
		if k.target != target || k.profile != profile {
			continue
		}
		if r.misses == 0 {
			current = max(current, r.until)
		} else {
			retained = max(retained, r.until)
		}
	}
	if present {
		return timeOrZero(max(sourceUntil, current)), nil
	}
	return timeOrZero(max(sourceUntil, retained)), nil
}

// SetTriggerMute accepts a bare ID only when there is at most one scan
// identity. Otherwise use the exact mute_id printed by triggers --all.
func (s *StateDB) SetTriggerMute(selector string, until time.Time) (bool, error) {
	id := TriggerMuteSource(selector)
	if id == "" {
		return false, nil
	}
	defaultProfile := s.effectiveDefaultProfile()
	sourceSelector := (scanTarget{}).muteID(id)
	var ok bool
	err := withBusyRetry(func() error {
		ok = false
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		now := time.Now().Unix()
		if selector == sourceSelector {
			result, err := tx.Exec(`UPDATE triggers
				SET source_muted_until=?,
					muted_until=CASE WHEN scanned=0 OR unit='' THEN ? ELSE muted_until END,
					updated_at=?
				WHERE id=? AND (source_muted_until>? OR (scanned=0 AND pushed=1 AND muted_until>?))`,
				unixOrZero(until), unixOrZero(until), now, id, now, now)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			ok = n > 0
			return tx.Commit()
		}
		targets, err := scannedMutes(tx, id, now, defaultProfile)
		if err != nil {
			return err
		}
		if selector == id && len(targets) > 1 {
			return fmt.Errorf("multiple identities for %q, use a mute_id from agent-deck triggers --all", id)
		}
		for k, r := range targets {
			matchesSelector := selector == id || selector == k.muteID(id) ||
				(k.profile == defaultProfile && selector == (scanTarget{k.unitKind, k.unit, k.target, ""}).muteID(id))
			if !matchesSelector {
				continue
			}
			ok = true
			if r.bound {
				break
			}
			// Match either canonical or legacy empty profile in trigger_scan_targets.
			match := " WHERE id=? AND unit_kind=? AND unit=? AND target=? AND (target_profile=? OR (? AND target_profile=''))"
			args := []any{id, k.unitKind, k.unit, k.target, k.profile, k.profile == defaultProfile}
			if until.IsZero() && r.misses >= maxScanMisses {
				_, err = tx.Exec("DELETE FROM trigger_scan_targets"+match, args...)
			} else {
				_, err = tx.Exec("UPDATE trigger_scan_targets SET muted_until=?"+match, append([]any{unixOrZero(until)}, args...)...)
			}
			if err != nil {
				return err
			}
			if selector == id && until.IsZero() {
				if _, err := tx.Exec(`UPDATE triggers
					SET source_muted_until=0,
						muted_until=CASE WHEN scanned=0 OR unit='' THEN 0 ELSE muted_until END,
						updated_at=?
					WHERE id=?`, now, id); err != nil {
					return err
				}
			}
			return tx.Commit()
		}
		if !ok && selector != id {
			return nil // stale or invalid selector, never fall back to the source
		}
		result, err := tx.Exec(`UPDATE triggers
			SET muted_until=?,
				source_muted_until=CASE WHEN scanned=0 AND pushed=1 THEN ? WHEN ? THEN 0 ELSE source_muted_until END,
				updated_at=?
			WHERE id=?`, unixOrZero(until), unixOrZero(until), selector == id, now, id)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		ok = n > 0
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
		CASE WHEN scanned=1 AND unit!='' THEN MAX(muted_until, source_muted_until)
		WHEN scanned=1 THEN MAX(source_muted_until, COALESCE((SELECT MAX(t.muted_until) FROM trigger_scan_targets t
			WHERE t.id=triggers.id AND t.misses=0),0))
		ELSE MAX(muted_until, COALESCE((
			SELECT MAX(t.muted_until) FROM trigger_scan_targets t
			WHERE t.id=triggers.id AND t.muted_until>unixepoch()
				AND (triggers.pushed=0 OR (t.target=triggers.target
					AND COALESCE(NULLIF(t.target_profile,''),?)=COALESCE(NULLIF(triggers.target_profile,''),?)))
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
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().Unix()
	defaultProfile := s.effectiveDefaultProfile()
	targets, err := scannedMutes(tx, "", now, defaultProfile)
	if err != nil {
		return nil, err
	}
	byID := make(map[string][]TriggerMuteTarget)
	for k, record := range targets {
		m := TriggerMuteTarget{MuteID: k.muteID(record.id), UnitKind: k.unitKind, Unit: k.unit,
			Target: k.target, Profile: k.profile, Present: record.misses == 0}
		if record.until != 0 {
			until := timeOrZero(record.until)
			m.MutedUntil = &until
		}
		byID[record.id] = append(byID[record.id], m)
	}
	sourceRows, err := tx.Query(`SELECT id,
		CASE WHEN scanned=0 AND pushed=1 THEN muted_until ELSE source_muted_until END
		FROM triggers
		WHERE (scanned=0 AND pushed=1 AND muted_until>?) OR (scanned=1 AND source_muted_until>?)`, now, now)
	if err != nil {
		return nil, err
	}
	for sourceRows.Next() {
		var id string
		var until int64
		if err := sourceRows.Scan(&id, &until); err != nil {
			sourceRows.Close()
			return nil, err
		}
		if len(byID[id]) == 0 {
			continue
		}
		mu := timeOrZero(until)
		byID[id] = append(byID[id], TriggerMuteTarget{
			MuteID:     (scanTarget{}).muteID(id),
			Present:    true,
			MutedUntil: &mu,
		})
	}
	sourceRows.Close()
	if err := sourceRows.Err(); err != nil {
		return nil, err
	}
	rows, err := tx.Query(visibleTriggers+` ORDER BY id`, defaultProfile, defaultProfile)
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
		if members := byID[r.ID]; len(members) > 1 || len(members) == 1 && !members[0].Present {
			sort.Slice(members, func(i, j int) bool { return members[i].MuteID < members[j].MuteID })
			r.MuteTargets = members
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetTrigger returns one trigger, or (nil, nil) when it does not exist.
func (s *StateDB) GetTrigger(id string) (*TriggerRow, error) {
	defaultProfile := s.effectiveDefaultProfile()
	r, err := scanTriggerRow(s.db.QueryRow(`SELECT * FROM (`+visibleTriggers+`) WHERE id = ?`, defaultProfile, defaultProfile, id))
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
