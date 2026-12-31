package statedb

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func fireRow(id, hash string, ts time.Time) TriggerFireRow {
	return TriggerFireRow{TriggerID: id, TS: ts, Target: "inbox", Outcome: "delivered", Line: "tick", TextHash: hash}
}

// Fires older than the retention window are dropped on the next insert.
func TestTriggerFiresRetentionByAge(t *testing.T) {
	db := openTestDB(t)
	now := time.Now()
	if _, err := db.RecordTriggerFire(fireRow("systemd:poll", "a", now.Add(-TriggerFireRetention-time.Hour))); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordTriggerFire(fireRow("launchd:other", "b", now.Add(-8*24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordTriggerFire(fireRow("systemd:poll", "c", now)); err != nil {
		t.Fatal(err)
	}
	fires, err := db.ListTriggerFires("systemd:poll", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(fires) != 1 || fires[0].TextHash != "c" {
		t.Fatalf("fires after age prune = %+v, want only the fresh one", fires)
	}
	// The age bound is global: another trigger's stale fire goes too.
	if other, _ := db.ListTriggerFires("launchd:other", 100); len(other) != 0 {
		t.Fatalf("stale fire of another trigger kept: %+v", other)
	}
}

// At most TriggerFireMaxPerTrigger fires are kept per trigger, newest first;
// another trigger's log is not touched by the count bound.
func TestTriggerFiresRetentionByCount(t *testing.T) {
	db := openTestDB(t)
	base := time.Now().Add(-time.Hour)
	tx, err := db.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < TriggerFireMaxPerTrigger+5; i++ {
		if _, err := tx.Exec(`INSERT INTO trigger_fires (trigger_id, ts, outcome, text_hash) VALUES (?, ?, 'delivered', ?)`,
			"systemd:busy", base.Add(time.Duration(i)*time.Second).Unix(), fmt.Sprintf("h%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(`INSERT INTO trigger_fires (trigger_id, ts, outcome) VALUES ('systemd:quiet', ?, 'delivered')`, base.Unix()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordTriggerFire(fireRow("systemd:busy", "last", time.Now())); err != nil {
		t.Fatal(err)
	}
	fires, err := db.ListTriggerFires("systemd:busy", 5000)
	if err != nil {
		t.Fatal(err)
	}
	if len(fires) != TriggerFireMaxPerTrigger {
		t.Fatalf("kept %d fires, want %d", len(fires), TriggerFireMaxPerTrigger)
	}
	if fires[0].TextHash != "last" || fires[len(fires)-1].TextHash != "h6" {
		t.Fatalf("kept the wrong fires: newest %q oldest %q", fires[0].TextHash, fires[len(fires)-1].TextHash)
	}
	if quiet, _ := db.ListTriggerFires("systemd:quiet", 10); len(quiet) != 1 {
		t.Fatalf("count bound pruned another trigger: %d", len(quiet))
	}
}

// A fire repeating the previous fire's text hash of the same trigger is a
// no-op; an empty hash never is; another trigger's hash does not count.
func TestTriggerFireNoopDetection(t *testing.T) {
	db := openTestDB(t)
	now := time.Now()
	steps := []struct {
		id, hash string
		want     bool
	}{
		{"systemd:poll", "x", false},
		{"systemd:poll", "x", true},
		{"systemd:poll", "y", false},
		{"launchd:other", "y", false},
		{"systemd:poll", "y", true},
		{"systemd:poll", "", false},
		{"systemd:poll", "", false},
	}
	for i, s := range steps {
		got, err := db.RecordTriggerFire(fireRow(s.id, s.hash, now.Add(time.Duration(i)*time.Second)))
		if err != nil {
			t.Fatal(err)
		}
		if got.Noop != s.want {
			t.Fatalf("step %d (%s %q): noop=%v want %v", i, s.id, s.hash, got.Noop, s.want)
		}
	}
	stats, err := db.TriggerStatsSince(now.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if st := stats["systemd:poll"]; st == nil || st.Fires24h != 6 || st.Noops24h != 2 || st.LastFire == nil {
		t.Fatalf("stats = %+v", st)
	}
}

// A rescan keeps rows that were pushed (only losing their scan columns),
// drops scan-only rows that vanished, and never clears a mute.
func TestReplaceScannedTriggersKeepsPushedRowsAndMutes(t *testing.T) {
	db := openTestDB(t)
	scan := func(rows ...TriggerRow) {
		t.Helper()
		if err := db.ReplaceScannedTriggers(rows); err != nil {
			t.Fatal(err)
		}
	}
	scan(
		TriggerRow{ID: "systemd:both", Kind: "systemd", Source: "both", ConfigPath: "/u/both.service", Schedule: "every 5m", Unit: "both", Target: "inbox", TargetBy: "title"},
		TriggerRow{ID: "systemd:scanonly", Kind: "systemd", Source: "scanonly", Unit: "scanonly"},
		TriggerRow{ID: "launchd:kept", Kind: "launchd", Source: "kept", Unit: "kept"},
	)
	if err := db.UpsertPushedTrigger(TriggerRow{ID: "systemd:both", Kind: "systemd", Source: "both", Target: "other", TargetBy: "title", Verb: "send"}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertPushedTrigger(TriggerRow{ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", Target: "conductor-ops", Verb: "send"}); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	for _, id := range []string{"systemd:both", "launchd:kept"} {
		if ok, err := db.SetTriggerMute(id, until); err != nil || !ok {
			t.Fatalf("mute %s: %v %v", id, ok, err)
		}
	}
	if _, err := db.RecordTriggerFire(fireRow("systemd:scanonly", "z", time.Now())); err != nil {
		t.Fatal(err)
	}

	both, _ := db.GetTrigger("systemd:both")
	if both == nil || both.Target != "inbox" || !both.Pushed || !both.Scanned {
		t.Fatalf("push over a scanned row must keep the scanned target: %+v", both)
	}

	// Second scan: "both" is gone from disk, "scanonly" too, "kept" stays.
	scan(TriggerRow{ID: "launchd:kept", Kind: "launchd", Source: "kept", Unit: "kept", Schedule: "daily 07:00"})

	both, _ = db.GetTrigger("systemd:both")
	if both == nil || both.Scanned || !both.Pushed || both.ConfigPath != "" || both.Schedule != "" || both.Unit != "" {
		t.Fatalf("pushed row after its unit vanished: %+v", both)
	}
	if !both.MutedUntil.Equal(until) {
		t.Fatalf("rescan cleared the mute of a pushed row: %v", both.MutedUntil)
	}
	if gone, _ := db.GetTrigger("systemd:scanonly"); gone != nil {
		t.Fatalf("scan-only row that vanished was kept: %+v", gone)
	}
	if fires, _ := db.ListTriggerFires("systemd:scanonly", 10); len(fires) != 0 {
		t.Fatalf("fires of a deleted trigger kept: %d", len(fires))
	}
	kept, _ := db.GetTrigger("launchd:kept")
	if kept == nil || !kept.Scanned || kept.Schedule != "daily 07:00" || !kept.MutedUntil.Equal(until) {
		t.Fatalf("rescanned row: %+v", kept)
	}
	if hb, _ := db.GetTrigger("heartbeat:ops"); hb == nil || !hb.Pushed {
		t.Fatalf("push-only row dropped by a scan: %+v", hb)
	}
}

func TestSetTriggerMute(t *testing.T) {
	db := openTestDB(t)
	if ok, err := db.SetTriggerMute("systemd:missing", time.Now().Add(time.Hour)); err != nil || ok {
		t.Fatalf("mute of an unknown trigger: ok=%v err=%v", ok, err)
	}
	if err := db.UpsertPushedTrigger(TriggerRow{ID: "cron:poll.sh", Kind: "cron", Source: "poll.sh"}); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	if ok, err := db.SetTriggerMute("cron:poll.sh", until); err != nil || !ok {
		t.Fatalf("mute: %v %v", ok, err)
	}
	row, _ := db.GetTrigger("cron:poll.sh")
	if !row.MutedUntil.Equal(until) {
		t.Fatalf("muted_until = %v, want %v", row.MutedUntil, until)
	}
	// A later push does not unmute.
	if err := db.UpsertPushedTrigger(TriggerRow{ID: "cron:poll.sh", Kind: "cron", Source: "poll.sh"}); err != nil {
		t.Fatal(err)
	}
	if row, _ = db.GetTrigger("cron:poll.sh"); !row.MutedUntil.Equal(until) {
		t.Fatalf("push cleared the mute: %v", row.MutedUntil)
	}
	if ok, err := db.SetTriggerMute("cron:poll.sh", time.Time{}); err != nil || !ok {
		t.Fatalf("unmute: %v %v", ok, err)
	}
	if row, _ = db.GetTrigger("cron:poll.sh"); !row.MutedUntil.IsZero() {
		t.Fatalf("unmute left %v", row.MutedUntil)
	}
}

// Every trigger write moves triggers_rev so live readers refresh.
func TestTriggersRevBumps(t *testing.T) {
	db := openTestDB(t)
	rev := func() string {
		t.Helper()
		v, err := db.TriggersRev()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if rev() != "" {
		t.Fatal("fresh database has a triggers_rev")
	}
	seen := map[string]bool{"": true}
	step := func(name string, fn func() error) {
		t.Helper()
		time.Sleep(2 * time.Millisecond)
		if err := fn(); err != nil {
			t.Fatal(err)
		}
		r := rev()
		if seen[r] {
			t.Fatalf("%s did not bump triggers_rev (%q)", name, r)
		}
		seen[r] = true
	}
	_ = db.UpsertPushedTrigger(TriggerRow{ID: "watcher:gh", Kind: "watcher", Source: "gh"})
	step("fire", func() error { _, err := db.RecordTriggerFire(fireRow("watcher:gh", "a", time.Now())); return err })
	step("mute", func() error { _, err := db.SetTriggerMute("watcher:gh", time.Now().Add(time.Hour)); return err })
	step("unmute", func() error { _, err := db.SetTriggerMute("watcher:gh", time.Time{}); return err })
	step("scan", db.BumpTriggersRev)
}

// A DB made by the first triggers build (#2738 @ 92556636) has a triggers
// table without unit_kind. Migrate adds it, and the old row stays readable.
func TestTriggersMigrateAddsUnitKindToFirstBuildTable(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.db.Exec(`CREATE TABLE triggers (
		id TEXT PRIMARY KEY, kind TEXT NOT NULL, source TEXT NOT NULL,
		host TEXT NOT NULL DEFAULT '', config_path TEXT NOT NULL DEFAULT '', verb TEXT NOT NULL DEFAULT '',
		target TEXT NOT NULL DEFAULT '', target_by TEXT NOT NULL DEFAULT '', target_profile TEXT NOT NULL DEFAULT '',
		schedule TEXT NOT NULL DEFAULT '', unit TEXT NOT NULL DEFAULT '',
		pushed INTEGER NOT NULL DEFAULT 0, scanned INTEGER NOT NULL DEFAULT 0, inferred INTEGER NOT NULL DEFAULT 0,
		muted_until INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec(`INSERT INTO triggers (id, kind, source, unit, scanned, created_at, updated_at)
		VALUES ('systemd:poll', 'systemd', 'poll', 'poll', 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate on a first-build triggers table: %v", err)
	}
	rows, err := db.ListTriggers()
	if err != nil {
		t.Fatalf("ListTriggers after migrate: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != "systemd:poll" || rows[0].UnitKind != "" {
		t.Fatalf("rows = %+v", rows)
	}
	if err := db.ReplaceScannedTriggers([]TriggerRow{{ID: "systemd:poll", Kind: "systemd", Source: "poll", Unit: "poll", UnitKind: "systemd"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil { // idempotent on the next open
		t.Fatal(err)
	}
	if r, err := db.GetTrigger("systemd:poll"); err != nil || r == nil || r.UnitKind != "systemd" {
		t.Fatalf("row after rescan = %+v %v", r, err)
	}
}

func TestReplaceScannedTriggersRekeyedMutes(t *testing.T) {
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	later := until.Add(time.Hour)
	for _, tc := range []struct {
		kind, unit, target, profile string
		existing, want              time.Time
	}{
		{"systemd", "poll", "ops", "work", time.Time{}, until},
		{"systemd", "poll", "ops", "work", later, later},
		{"systemd", "other", "ops", "work", time.Time{}, time.Time{}},
		{"launchd", "poll", "ops", "work", time.Time{}, time.Time{}},
		{"systemd", "poll", "inbox", "work", time.Time{}, until},
		{"systemd", "poll", "ops", "home", time.Time{}, until},
	} {
		db := openTestDB(t)
		old := TriggerRow{ID: "heartbeat:old", Kind: "heartbeat", Source: "old", UnitKind: "systemd", Unit: "poll", Target: "ops", TargetProfile: "work"}
		if err := db.ReplaceScannedTriggers([]TriggerRow{old}); err != nil {
			t.Fatal(err)
		}
		// A send may already have created the destination row before the rename.
		next := TriggerRow{ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", UnitKind: tc.kind, Unit: tc.unit, Target: tc.target, TargetProfile: tc.profile}
		if err := db.UpsertPushedTrigger(next); err != nil {
			t.Fatal(err)
		}
		for id, deadline := range map[string]time.Time{old.ID: until, next.ID: tc.existing} {
			if ok, err := db.SetTriggerMute(id, deadline); !ok || err != nil {
				t.Fatalf("mute %s: %v, %v", id, ok, err)
			}
		}
		if err := db.ReplaceScannedTriggers([]TriggerRow{next}); err != nil {
			t.Fatal(err)
		}
		if row, err := db.GetTrigger(next.ID); err != nil || row == nil || !row.Pushed || !row.MutedUntil.Equal(tc.want) {
			t.Errorf("case %+v: row = %+v, %v, want pushed with mute %v", tc, row, err, tc.want)
		}
		// Original source mute is never deleted by a scan.
		if got, err := db.TriggerMuteUntil(old.ID, time.Now()); err != nil || !got.Equal(until) {
			t.Errorf("case %+v: old source mute = %v (%v), want %v", tc, got, err, until)
		}
	}
}

func TestTriggerMutesLifecycleAndCleanup(t *testing.T) {
	db := openTestDB(t)
	now := time.Now().Truncate(time.Second)
	until := now.Add(time.Hour)

	unit := TriggerRow{
		ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops",
		UnitKind: "systemd", Unit: "poll", ConfigPath: "/u/poll.service", Target: "ops",
	}
	if err := db.ReplaceScannedTriggers([]TriggerRow{unit}); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.SetTriggerMute(unit.ID, until); err != nil || !ok {
		t.Fatalf("mute: ok=%v err=%v", ok, err)
	}
	// Remove unit: trigger row vanishes, mute survives in trigger_mutes.
	if err := db.ReplaceScannedTriggers(nil); err != nil {
		t.Fatal(err)
	}
	if got, err := db.TriggerMuteUntil(unit.ID, now); err != nil || !got.Equal(until) {
		t.Fatalf("absent TriggerMuteUntil = %v (%v), want %v", got, err, until)
	}
	if row, err := db.GetTrigger(unit.ID); err != nil || row == nil || row.Scanned || row.Pushed || !row.MutedUntil.Equal(until) || row.Kind != "heartbeat" || row.Source != "ops" {
		t.Fatalf("absent GetTrigger = %+v (%v)", row, err)
	}
	// Unmute absent trigger by plain ID really removes it.
	if ok, err := db.SetTriggerMute(unit.ID, time.Time{}); err != nil || !ok {
		t.Fatalf("unmute absent: ok=%v err=%v", ok, err)
	}
	if row, err := db.GetTrigger(unit.ID); err != nil || row != nil {
		t.Fatalf("after unmute absent, GetTrigger = %+v (%v), want nil", row, err)
	}
	if got, err := db.TriggerMuteUntil(unit.ID, now); err != nil || !got.IsZero() {
		t.Fatalf("after unmute absent, TriggerMuteUntil = %v (%v), want zero", got, err)
	}

	// Expired mutes are hidden immediately and cleaned up on the next scan.
	if _, err := db.db.Exec(`INSERT INTO trigger_mutes (id, muted_until, kind, source) VALUES ('heartbeat:expired', ?, 'heartbeat', 'expired')`, now.Add(-time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	if row, err := db.GetTrigger("heartbeat:expired"); err != nil || row != nil {
		t.Fatalf("expired mute returned by GetTrigger: %+v (%v)", row, err)
	}
	if err := db.ReplaceScannedTriggers(nil); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.db.QueryRow(`SELECT COUNT(*) FROM trigger_mutes WHERE id = 'heartbeat:expired'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expired mute not pruned: count=%d err=%v", count, err)
	}
}

func TestTriggerMutesMigrationAndCompatibility(t *testing.T) {
	t.Run("migrates main DB once and older binary queries keep working", func(t *testing.T) {
		db, err := Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		// Pre-change main schema: triggers + metadata, no trigger_mutes table.
		if _, err := db.db.Exec(`CREATE TABLE metadata (key TEXT PRIMARY KEY, value TEXT)`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.db.Exec(`CREATE TABLE triggers (
			id TEXT PRIMARY KEY, kind TEXT NOT NULL, source TEXT NOT NULL,
			host TEXT NOT NULL DEFAULT '', config_path TEXT NOT NULL DEFAULT '', verb TEXT NOT NULL DEFAULT '',
			target TEXT NOT NULL DEFAULT '', target_by TEXT NOT NULL DEFAULT '', target_profile TEXT NOT NULL DEFAULT '',
			schedule TEXT NOT NULL DEFAULT '', unit TEXT NOT NULL DEFAULT '', unit_kind TEXT NOT NULL DEFAULT '',
			pushed INTEGER NOT NULL DEFAULT 0, scanned INTEGER NOT NULL DEFAULT 0, inferred INTEGER NOT NULL DEFAULT 0,
			muted_until INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`); err != nil {
			t.Fatal(err)
		}
		now := time.Now().Truncate(time.Second)
		until := now.Add(2 * time.Hour)
		if _, err := db.db.Exec(`INSERT INTO triggers (id, kind, source, unit, unit_kind, scanned, muted_until, created_at, updated_at)
			VALUES ('heartbeat:old', 'heartbeat', 'old', 'poll', 'systemd', 1, ?, ?, ?)`,
			until.Unix(), now.Unix(), now.Unix()); err != nil {
			t.Fatal(err)
		}
		if _, err := db.db.Exec(`INSERT INTO triggers (id, kind, source, unit, unit_kind, scanned, muted_until, created_at, updated_at)
			VALUES ('heartbeat:past', 'heartbeat', 'past', 'past', 'systemd', 1, ?, ?, ?)`,
			now.Add(-time.Hour).Unix(), now.Unix(), now.Unix()); err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(); err != nil {
			t.Fatalf("Migrate 1: %v", err)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:old", now); err != nil || !got.Equal(until) {
			t.Fatalf("migrated mute = %v (%v), want %v", got, err, until)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:past", now); err != nil || !got.IsZero() {
			t.Fatalf("expired mute migrated = %v (%v), want zero", got, err)
		}
		// Unmute, then simulate an older binary writing triggers.muted_until and re-run Migrate:
		// one-time migration must NOT re-insert into trigger_mutes, while lookup still honors the older binary mute.
		if ok, err := db.SetTriggerMute("heartbeat:old", time.Time{}); err != nil || !ok {
			t.Fatalf("unmute: ok=%v err=%v", ok, err)
		}
		if _, err := db.db.Exec(`UPDATE triggers SET muted_until = ? WHERE id = 'heartbeat:old'`, until.Unix()); err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(); err != nil {
			t.Fatalf("Migrate 2: %v", err)
		}
		var tmCount int
		if err := db.db.QueryRow(`SELECT COUNT(*) FROM trigger_mutes WHERE id = 'heartbeat:old'`).Scan(&tmCount); err != nil || tmCount != 0 {
			t.Fatalf("second Migrate re-imported into trigger_mutes: count=%d err=%v", tmCount, err)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:old", now); err != nil || !got.Equal(until) {
			t.Fatalf("older binary mute not honored by TriggerMuteUntil: %v (%v), want %v", got, err, until)
		}
		// Re-mute and verify older main binary SELECT/INSERT still work against triggers.
		if ok, err := db.SetTriggerMute("heartbeat:old", until); err != nil || !ok {
			t.Fatalf("remute: ok=%v err=%v", ok, err)
		}
		var legacyMuted int64
		if err := db.db.QueryRow(`SELECT muted_until FROM triggers WHERE id = 'heartbeat:old'`).Scan(&legacyMuted); err != nil || legacyMuted != until.Unix() {
			t.Fatalf("legacy triggers.muted_until = %d (%v), want %d", legacyMuted, err, until.Unix())
		}
		// Survives unit removal on rescan.
		if err := db.ReplaceScannedTriggers(nil); err != nil {
			t.Fatal(err)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:old", now); err != nil || !got.Equal(until) {
			t.Fatalf("migrated mute lost after removal: %v (%v)", got, err)
		}
	})

	t.Run("unreleased 3751 database opens and runs without crashing", func(t *testing.T) {
		db, err := Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if _, err := db.db.Exec(`CREATE TABLE triggers (
			id TEXT PRIMARY KEY, kind TEXT NOT NULL, source TEXT NOT NULL,
			host TEXT NOT NULL DEFAULT '', config_path TEXT NOT NULL DEFAULT '', verb TEXT NOT NULL DEFAULT '',
			target TEXT NOT NULL DEFAULT '', target_by TEXT NOT NULL DEFAULT '', target_profile TEXT NOT NULL DEFAULT '',
			schedule TEXT NOT NULL DEFAULT '', unit TEXT NOT NULL DEFAULT '', unit_kind TEXT NOT NULL DEFAULT '',
			pushed INTEGER NOT NULL DEFAULT 0, scanned INTEGER NOT NULL DEFAULT 0, inferred INTEGER NOT NULL DEFAULT 0,
			muted_until INTEGER NOT NULL DEFAULT 0, source_muted_until INTEGER NOT NULL DEFAULT 0,
			verified_at INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.db.Exec(`CREATE TABLE trigger_scan_targets (
			unit_kind TEXT NOT NULL, unit TEXT NOT NULL, target TEXT NOT NULL, target_profile TEXT NOT NULL,
			id TEXT NOT NULL, config_path TEXT NOT NULL, last_seen INTEGER NOT NULL,
			misses INTEGER NOT NULL, muted_until INTEGER NOT NULL,
			PRIMARY KEY (unit_kind, unit, target, target_profile))`); err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(); err != nil {
			t.Fatalf("Migrate on 3751 DB: %v", err)
		}
		row := TriggerRow{ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", UnitKind: "systemd", Unit: "a", Target: "ops"}
		if err := db.ReplaceScannedTriggers([]TriggerRow{row}); err != nil {
			t.Fatalf("scan on 3751 DB: %v", err)
		}
		until := time.Now().Add(time.Hour).Truncate(time.Second)
		if ok, err := db.SetTriggerMute("heartbeat:ops", until); err != nil || !ok {
			t.Fatalf("mute on 3751 DB: ok=%v err=%v", ok, err)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:ops", time.Now()); err != nil || !got.Equal(until) {
			t.Fatalf("lookup on 3751 DB: %v (%v)", got, err)
		}
	})
}

func TestTriggerMuteConcurrentScanAndLookup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	writer, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })

	now := time.Now().Truncate(time.Second)
	until := now.Add(time.Hour)
	a := TriggerRow{ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", UnitKind: "systemd", Unit: "a", Target: "ops", TargetProfile: "work"}
	b := TriggerRow{ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", UnitKind: "systemd", Unit: "b", Target: "ops", TargetProfile: "work"}
	if err := db.ReplaceScannedTriggers([]TriggerRow{a}); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.SetTriggerMute("heartbeat:ops", until); err != nil || !ok {
		t.Fatalf("mute: ok=%v err=%v", ok, err)
	}

	done := make(chan error, 3)
	// Writer 1: scans cycling single, shared, source-rename copy, and absent.
	bCopy := TriggerRow{ID: "heartbeat:copied", Kind: "heartbeat", Source: "copied", UnitKind: "systemd", Unit: "a", Target: "ops", TargetProfile: "work"}
	go func() {
		for i := 0; i < 30; i++ {
			var rows []TriggerRow
			switch i % 4 {
			case 0:
				rows = []TriggerRow{a}
			case 1:
				rows = []TriggerRow{a, b}
			case 2:
				rows = []TriggerRow{bCopy}
			case 3:
				rows = nil
			}
			if err := writer.ReplaceScannedTriggers(rows); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	// Writer 2: concurrent mute writes on an unrelated trigger to generate real SQLite lock contention.
	if err := db.UpsertPushedTrigger(TriggerRow{ID: "heartbeat:churn", Kind: "heartbeat", Source: "churn"}); err != nil {
		t.Fatal(err)
	}
	go func() {
		for i := 0; i < 30; i++ {
			deadline := until
			if i%2 == 1 {
				deadline = time.Time{}
			}
			if ok, err := writer.SetTriggerMute("heartbeat:churn", deadline); err != nil || !ok {
				done <- fmt.Errorf("churn %d: ok=%v err=%v", i, ok, err)
				return
			}
		}
		done <- nil
	}()
	// Reader: continuous mute lookups while scans, renames, and mute writes contend.
	go func() {
		for i := 0; i < 60; i++ {
			got, err := db.TriggerMuteUntil("heartbeat:ops", now)
			if err != nil {
				done <- err
				return
			}
			if !got.Equal(until) {
				done <- fmt.Errorf("iteration %d: TriggerMuteUntil = %v, want %v", i, got, until)
				return
			}
		}
		done <- nil
	}()
	for range 3 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestTriggerMuteRuling3UnitBackstopAndSourceCopy(t *testing.T) {
	t.Run("unit id to source id keeps unit backstop, shows in list, replaces on shorter mute, clears both on unmute", func(t *testing.T) {
		db := openTestDB(t)
		now := time.Now().Truncate(time.Second)
		longUntil := now.Add(24 * time.Hour)
		shortUntil := now.Add(10 * time.Minute)

		u := TriggerRow{ID: "systemd:poll", Kind: "systemd", Source: "poll", UnitKind: "systemd", Unit: "poll", Target: "ops"}
		if err := db.ReplaceScannedTriggers([]TriggerRow{u}); err != nil {
			t.Fatal(err)
		}
		// Mark pushed=1.
		if err := db.UpsertPushedTrigger(u); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.SetTriggerMute("systemd:poll", longUntil); err != nil || !ok {
			t.Fatalf("mute unit id: ok=%v err=%v", ok, err)
		}
		// Unit gains --source heartbeat:poll: no carry to heartbeat:poll in trigger_mutes; unit-id backstop remains.
		named := TriggerRow{ID: "heartbeat:poll", Kind: "heartbeat", Source: "poll", UnitKind: "systemd", Unit: "poll", Target: "ops"}
		if err := db.ReplaceScannedTriggers([]TriggerRow{named}); err != nil {
			t.Fatal(err)
		}
		if got, err := db.TriggerMuteUntil("systemd:poll", now); err != nil || !got.Equal(longUntil) {
			t.Fatalf("unit-id backstop lost: got %v (%v), want %v", got, err, longUntil)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:poll", now); err != nil || !got.IsZero() {
			t.Fatalf("unit id should not carry onto source id: got %v (%v), want zero", got, err)
		}
		if row, err := db.GetTrigger("heartbeat:poll"); err != nil || row == nil || !row.MutedUntil.Equal(longUntil) {
			t.Fatalf("GetTrigger(heartbeat:poll) should show later of source and unit mute: %+v (%v)", row, err)
		}
		// Shorter re-mute on heartbeat:poll replaces the older unit-id mute so it really counts.
		if ok, err := db.SetTriggerMute("heartbeat:poll", shortUntil); err != nil || !ok {
			t.Fatalf("shorter re-mute: ok=%v err=%v", ok, err)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:poll", now); err != nil || !got.Equal(shortUntil) {
			t.Fatalf("source mute after shorter re-mute = %v (%v), want %v", got, err, shortUntil)
		}
		if got, err := db.TriggerMuteUntil("systemd:poll", now); err != nil || !got.Equal(shortUntil) {
			t.Fatalf("unit-id backstop after shorter re-mute = %v (%v), want %v", got, err, shortUntil)
		}
		// Unmute heartbeat:poll clears both so the job really sends.
		if ok, err := db.SetTriggerMute("heartbeat:poll", time.Time{}); err != nil || !ok {
			t.Fatalf("unmute: ok=%v err=%v", ok, err)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:poll", now); err != nil || !got.IsZero() {
			t.Fatalf("source still muted after unmute: %v (%v)", got, err)
		}
		if got, err := db.TriggerMuteUntil("systemd:poll", now); err != nil || !got.IsZero() {
			t.Fatalf("unit-id backstop still muted after unmute: %v (%v)", got, err)
		}
	})

	t.Run("unit id works in GetTrigger, mute and unmute while live row runs under named source", func(t *testing.T) {
		db := openTestDB(t)
		now := time.Now().Truncate(time.Second)
		longUntil := now.Add(24 * time.Hour)
		shortUntil := now.Add(10 * time.Minute)

		// 1. Scan-only unit muted under unit ID, then gains named --source.
		u := TriggerRow{ID: "systemd:poll", Kind: "systemd", Source: "poll", UnitKind: "systemd", Unit: "poll", Target: "ops"}
		if err := db.ReplaceScannedTriggers([]TriggerRow{u}); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.SetTriggerMute("systemd:poll", longUntil); err != nil || !ok {
			t.Fatalf("mute unit id: ok=%v err=%v", ok, err)
		}
		named := TriggerRow{ID: "heartbeat:poll", Kind: "heartbeat", Source: "poll", UnitKind: "systemd", Unit: "poll", Target: "ops"}
		if err := db.ReplaceScannedTriggers([]TriggerRow{named}); err != nil {
			t.Fatal(err)
		}
		if row, err := db.GetTrigger("systemd:poll"); err != nil || row == nil || !row.MutedUntil.Equal(longUntil) {
			t.Fatalf("GetTrigger(systemd:poll) while live under heartbeat:poll = %+v (%v), want muted until %v", row, err, longUntil)
		}
		if ok, err := db.SetTriggerMute("systemd:poll", shortUntil); err != nil || !ok {
			t.Fatalf("shorten mute by unit id: ok=%v err=%v", ok, err)
		}
		if got, err := db.TriggerMuteUntil("systemd:poll", now); err != nil || !got.Equal(shortUntil) {
			t.Fatalf("unit mute after shorten = %v (%v), want %v", got, err, shortUntil)
		}
		if ok, err := db.SetTriggerMute("systemd:poll", time.Time{}); err != nil || !ok {
			t.Fatalf("unmute by unit id: ok=%v err=%v", ok, err)
		}
		if got, err := db.TriggerMuteUntil("systemd:poll", now); err != nil || !got.IsZero() {
			t.Fatalf("unit mute after unmute = %v (%v), want zero", got, err)
		}

		// 2. Unmuted live unit running under named source can be fetched and muted by its unit ID alone.
		if row, err := db.GetTrigger("systemd:poll"); err != nil || row == nil || !row.MutedUntil.IsZero() {
			t.Fatalf("GetTrigger(systemd:poll) unmuted = %+v (%v), want live unmuted row", row, err)
		}
		if ok, err := db.SetTriggerMute("systemd:poll", longUntil); err != nil || !ok {
			t.Fatalf("fresh mute by unit id while live under named source: ok=%v err=%v", ok, err)
		}
		if got, err := db.TriggerMuteUntil("systemd:poll", now); err != nil || !got.Equal(longUntil) {
			t.Fatalf("unit mute = %v (%v), want %v", got, err, longUntil)
		}
		// Muting unit ID alone must NOT mute the shared source ID for other senders.
		if got, err := db.TriggerMuteUntil("heartbeat:poll", now); err != nil || !got.IsZero() {
			t.Fatalf("source id unexpectedly muted by unit-id mute: %v (%v)", got, err)
		}
		if row, err := db.GetTrigger("heartbeat:poll"); err != nil || row == nil || !row.MutedUntil.Equal(longUntil) {
			t.Fatalf("GetTrigger(heartbeat:poll) = %+v (%v), want %v", row, err, longUntil)
		}
		if rows, err := db.ListTriggers(); err != nil || len(rows) != 1 || rows[0].ID != "heartbeat:poll" {
			t.Fatalf("ListTriggers() = %+v (%v), want single heartbeat:poll row", rows, err)
		}
		if ok, err := db.SetTriggerMute("systemd:poll", time.Time{}); err != nil || !ok {
			t.Fatalf("unmute fresh unit-id mute: ok=%v err=%v", ok, err)
		}
	})

	t.Run("source a to source b copies once and keeps a", func(t *testing.T) {
		db := openTestDB(t)
		now := time.Now().Truncate(time.Second)
		until := now.Add(time.Hour)

		a := TriggerRow{ID: "heartbeat:a", Kind: "heartbeat", Source: "a", UnitKind: "systemd", Unit: "x", Target: "ops"}
		b := TriggerRow{ID: "heartbeat:b", Kind: "heartbeat", Source: "b", UnitKind: "systemd", Unit: "x", Target: "ops"}
		if err := db.ReplaceScannedTriggers([]TriggerRow{a}); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.SetTriggerMute("heartbeat:a", until); err != nil || !ok {
			t.Fatalf("mute a: ok=%v err=%v", ok, err)
		}
		if err := db.ReplaceScannedTriggers([]TriggerRow{b}); err != nil {
			t.Fatal(err)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:a", now); err != nil || !got.Equal(until) {
			t.Fatalf("source a lost mute on rename to b: got %v (%v), want %v", got, err, until)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:b", now); err != nil || !got.Equal(until) {
			t.Fatalf("source b did not get copied mute: got %v (%v), want %v", got, err, until)
		}
		// Unmute b and rescan b: copy happened once, so b stays unmuted while a stays muted.
		if ok, err := db.SetTriggerMute("heartbeat:b", time.Time{}); err != nil || !ok {
			t.Fatalf("unmute b: ok=%v err=%v", ok, err)
		}
		if err := db.ReplaceScannedTriggers([]TriggerRow{b}); err != nil {
			t.Fatal(err)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:b", now); err != nil || !got.IsZero() {
			t.Fatalf("b re-muted on rescan: %v (%v)", got, err)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:a", now); err != nil || !got.Equal(until) {
			t.Fatalf("a mute affected by b unmute: %v (%v)", got, err)
		}
	})
}

func TestTriggerMuteOldBinaryInteropAndBusyRetry(t *testing.T) {
	t.Run("old binary mute in triggers.muted_until counts and recreated pushed row mirrors mute", func(t *testing.T) {
		db := openTestDB(t)
		now := time.Now().Truncate(time.Second)
		until := now.Add(time.Hour)

		a := TriggerRow{ID: "heartbeat:a", Kind: "heartbeat", Source: "a", UnitKind: "systemd", Unit: "x", Target: "ops"}
		if err := db.ReplaceScannedTriggers([]TriggerRow{a}); err != nil {
			t.Fatal(err)
		}
		// Simulate older main binary writing triggers.muted_until directly after migration.
		if _, err := db.db.Exec(`UPDATE triggers SET muted_until = ? WHERE id = 'heartbeat:a'`, until.Unix()); err != nil {
			t.Fatal(err)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:a", now); err != nil || !got.Equal(until) {
			t.Fatalf("old binary mute ignored by TriggerMuteUntil: %v (%v), want %v", got, err, until)
		}
		if row, err := db.GetTrigger("heartbeat:a"); err != nil || row == nil || !row.MutedUntil.Equal(until) {
			t.Fatalf("old binary mute ignored by GetTrigger: %+v (%v)", row, err)
		}
		// New mute, unit removed, then recreated pushed row must mirror mute for older binaries.
		if ok, err := db.SetTriggerMute("heartbeat:a", until); err != nil || !ok {
			t.Fatalf("new mute: ok=%v err=%v", ok, err)
		}
		if err := db.ReplaceScannedTriggers(nil); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertPushedTrigger(TriggerRow{ID: "heartbeat:a", Kind: "heartbeat", Source: "a", Target: "ops"}); err != nil {
			t.Fatal(err)
		}
		var legacyMuted int64
		if err := db.db.QueryRow(`SELECT muted_until FROM triggers WHERE id = 'heartbeat:a'`).Scan(&legacyMuted); err != nil || legacyMuted != until.Unix() {
			t.Fatalf("recreated pushed row triggers.muted_until = %d (%v), want %d", legacyMuted, err, until.Unix())
		}
		// Older binary unmute does not end new mute (fail closed).
		if _, err := db.db.Exec(`UPDATE triggers SET muted_until = 0 WHERE id = 'heartbeat:a'`); err != nil {
			t.Fatal(err)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:a", now); err != nil || !got.Equal(until) {
			t.Fatalf("old binary unmute ended new mute: %v (%v), want %v", got, err, until)
		}
		// New unmute clears both.
		if ok, err := db.SetTriggerMute("heartbeat:a", time.Time{}); err != nil || !ok {
			t.Fatalf("new unmute: ok=%v err=%v", ok, err)
		}
		if got, err := db.TriggerMuteUntil("heartbeat:a", now); err != nil || !got.IsZero() {
			t.Fatalf("new unmute left mute: %v (%v)", got, err)
		}
	})

	t.Run("TriggerMuteUntil retries on SQLITE_BUSY", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "busy.db")
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if err := db.Migrate(); err != nil {
			t.Fatal(err)
		}
		now := time.Now().Truncate(time.Second)
		until := now.Add(time.Hour)
		if err := db.UpsertPushedTrigger(TriggerRow{ID: "heartbeat:busy", Kind: "heartbeat", Source: "busy"}); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.SetTriggerMute("heartbeat:busy", until); err != nil || !ok {
			t.Fatalf("mute: ok=%v err=%v", ok, err)
		}
		if _, err := db.db.Exec(`PRAGMA journal_mode=DELETE; PRAGMA busy_timeout=0`); err != nil {
			t.Fatal(err)
		}
		locker, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = locker.Close() })
		if _, err := locker.Exec(`BEGIN EXCLUSIVE`); err != nil {
			t.Fatal(err)
		}
		go func() {
			time.Sleep(25 * time.Millisecond)
			_, _ = locker.Exec(`ROLLBACK`)
		}()
		got, err := db.TriggerMuteUntil("heartbeat:busy", now)
		if err != nil || !got.Equal(until) {
			t.Fatalf("TriggerMuteUntil under transient lock = %v (%v), want %v", got, err, until)
		}
	})
}

func TestScanGapKeepsMuteWithoutRunnableUnit(t *testing.T) {
	db := openTestDB(t)
	job := TriggerRow{ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", UnitKind: "launchd", Unit: "check", Target: "ops"}
	scan := func(rows ...TriggerRow) {
		t.Helper()
		if err := db.ReplaceScannedTriggers(rows); err != nil {
			t.Fatal(err)
		}
	}
	scan(job)
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	if ok, err := db.SetTriggerMute(job.ID, until); err != nil || !ok {
		t.Fatalf("mute: %v %v", ok, err)
	}
	for range 2 {
		scan()
		row, err := db.GetTrigger(job.ID)
		if err != nil || row == nil || !row.MutedUntil.Equal(until) || row.Scanned || row.Pushed || row.Unit != "" || row.UnitKind != "" {
			t.Fatalf("missing unit: %+v %v", row, err)
		}
	}
	scan(job)
	row, err := db.GetTrigger(job.ID)
	if err != nil || row == nil || !row.MutedUntil.Equal(until) || row.Unit != job.Unit {
		t.Fatalf("restored: %+v %v", row, err)
	}
	scan()
	if ok, err := db.SetTriggerMute(job.ID, time.Now().Add(-time.Minute)); err != nil || !ok {
		t.Fatalf("expire: %v %v", ok, err)
	}
	scan()
	if row, err := db.GetTrigger(job.ID); err != nil || row != nil {
		t.Fatalf("expired: %+v %v", row, err)
	}
}

func TestTriggerMuteOnRemovedLegacyRow(t *testing.T) {
	for _, name := range []string{"removed", "named"} {
		t.Run(name, func(t *testing.T) {
			db := openTestDB(t)
			now := time.Now().Truncate(time.Second)
			until := now.Add(time.Hour)
			row := TriggerRow{ID: "systemd:daily", Kind: "systemd", UnitKind: "systemd", Unit: "daily", Source: "daily", Target: "ops"}
			if err := db.ReplaceScannedTriggers([]TriggerRow{row}); err != nil {
				t.Fatal(err)
			}
			// The earlier writer stores a mute only on the discovered row.
			if _, err := db.db.Exec("UPDATE triggers SET muted_until = ? WHERE id = ?", until.Unix(), row.ID); err != nil {
				t.Fatal(err)
			}
			var next []TriggerRow
			if name == "named" {
				named := row
				named.ID, named.Kind, named.Source = "heartbeat:jobs", "heartbeat", "jobs"
				next = []TriggerRow{named}
			}
			if err := db.ReplaceScannedTriggers(next); err != nil {
				t.Fatal(err)
			}
			if got, err := db.TriggerMuteUntil(row.ID, now); err != nil || !got.Equal(until) {
				t.Fatalf("unit mute after scan = %v, %v, want %v", got, err, until)
			}
		})
	}
}
