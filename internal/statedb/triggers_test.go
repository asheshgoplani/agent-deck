package statedb

import (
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
		{"systemd", "poll", "inbox", "work", time.Time{}, time.Time{}},
		{"systemd", "poll", "ops", "home", time.Time{}, time.Time{}},
	} {
		db := openTestDB(t)
		old := TriggerRow{ID: "systemd:poll", Kind: "systemd", UnitKind: "systemd", Unit: "poll", Target: "ops", TargetProfile: "work"}
		if err := db.ReplaceScannedTriggers([]TriggerRow{old}); err != nil {
			t.Fatal(err)
		}
		// A send may already have created the destination row before the upgrade.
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
			t.Errorf("row = %+v, %v, want pushed with mute %v", row, err, tc.want)
		}
	}
}

// Finding 1 (review comments 1 & 5): a push-only mute must survive when the
// first scan discovers multiple units sharing that source, stay separate from
// unit deadlines across rescans, never spread to individual units, and clear
// on unmute.
func TestPushOnlyMuteSurvivesSharedScan(t *testing.T) {
	t.Run("shared transition, later deadline, second scan, no spread, unmute", func(t *testing.T) {
		db := openTestDB(t)
		now := time.Now().Truncate(time.Second)
		srcUntil := now.Add(2 * time.Hour)
		unitALater := now.Add(3 * time.Hour)
		unitBEarlier := now.Add(1 * time.Hour)

		if err := db.UpsertPushedTrigger(TriggerRow{
			ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", Target: "ops", TargetProfile: "work", Verb: "send",
		}); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.SetTriggerMute("heartbeat:ops", srcUntil); err != nil || !ok {
			t.Fatalf("mute push-only: ok=%v err=%v", ok, err)
		}

		a := TriggerRow{ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", UnitKind: "systemd", Unit: "a", Target: "ops", TargetProfile: "work"}
		b := TriggerRow{ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", UnitKind: "systemd", Unit: "b", Target: "ops", TargetProfile: "work"}
		if err := db.ReplaceScannedTriggers([]TriggerRow{a, b}); err != nil {
			t.Fatal(err)
		}

		// Immediately after first scan into shared units, both units, push sends, and listing must see srcUntil.
		for _, unit := range []string{"a", "b", ""} {
			got, err := db.TriggerMuteForSend("heartbeat:ops", "systemd", unit, "ops", "work", now)
			if err != nil || !got.Equal(srcUntil) {
				t.Fatalf("after first shared scan, unit %q TriggerMuteForSend = %v (%v), want %v", unit, got, err, srcUntil)
			}
		}
		if row, err := db.GetTrigger("heartbeat:ops"); err != nil || row == nil || !row.MutedUntil.Equal(srcUntil) {
			t.Fatalf("after first shared scan, GetTrigger = %+v (%v), want MutedUntil=%v", row, err, srcUntil)
		}

		// ListTriggers must expose the source-level policy separately without copying it into units a or b.
		findTargets := func() map[string]TriggerMuteTarget {
			t.Helper()
			rows, err := db.ListTriggers()
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if r.ID == "heartbeat:ops" {
					out := make(map[string]TriggerMuteTarget, len(r.MuteTargets))
					for _, m := range r.MuteTargets {
						out[m.Unit] = m
					}
					return out
				}
			}
			t.Fatalf("heartbeat:ops missing from ListTriggers: %+v", rows)
			return nil
		}
		targets := findTargets()
		if len(targets) != 3 {
			t.Fatalf("want 3 MuteTargets (source + a + b), got %+v", targets)
		}
		srcTarget, ok := targets[""]
		if !ok || srcTarget.MutedUntil == nil || !srcTarget.MutedUntil.Equal(srcUntil) {
			t.Fatalf("source-level MuteTarget = %+v, want MutedUntil=%v", srcTarget, srcUntil)
		}
		if targets["a"].MutedUntil != nil || targets["b"].MutedUntil != nil {
			t.Fatalf("source-level mute copied into units: a=%+v b=%+v", targets["a"], targets["b"])
		}

		// Mute unit a later than source, unit b earlier than source: later deadline must win per unit and in listing.
		if ok, err := db.SetTriggerMute(targets["a"].MuteID, unitALater); err != nil || !ok {
			t.Fatalf("mute unit a: ok=%v err=%v", ok, err)
		}
		if ok, err := db.SetTriggerMute(targets["b"].MuteID, unitBEarlier); err != nil || !ok {
			t.Fatalf("mute unit b: ok=%v err=%v", ok, err)
		}
		if got, err := db.TriggerMuteForSend("heartbeat:ops", "systemd", "a", "ops", "work", now); err != nil || !got.Equal(unitALater) {
			t.Fatalf("unit a send = %v (%v), want %v", got, err, unitALater)
		}
		if got, err := db.TriggerMuteForSend("heartbeat:ops", "systemd", "b", "ops", "work", now); err != nil || !got.Equal(srcUntil) {
			t.Fatalf("unit b send = %v (%v), want later source deadline %v", got, err, srcUntil)
		}
		if row, err := db.GetTrigger("heartbeat:ops"); err != nil || row == nil || !row.MutedUntil.Equal(unitALater) {
			t.Fatalf("listing with later unit a = %+v (%v), want %v", row, err, unitALater)
		}

		// Second scan must preserve all three policies independently.
		if err := db.ReplaceScannedTriggers([]TriggerRow{a, b}); err != nil {
			t.Fatal(err)
		}
		if got, err := db.TriggerMuteForSend("heartbeat:ops", "systemd", "a", "ops", "work", now); err != nil || !got.Equal(unitALater) {
			t.Fatalf("after second scan, unit a send = %v (%v), want %v", got, err, unitALater)
		}
		if got, err := db.TriggerMuteForSend("heartbeat:ops", "systemd", "b", "ops", "work", now); err != nil || !got.Equal(srcUntil) {
			t.Fatalf("after second scan, unit b send = %v (%v), want %v", got, err, srcUntil)
		}
		targets = findTargets()
		if targets[""].MutedUntil == nil || !targets[""].MutedUntil.Equal(srcUntil) ||
			targets["a"].MutedUntil == nil || !targets["a"].MutedUntil.Equal(unitALater) ||
			targets["b"].MutedUntil == nil || !targets["b"].MutedUntil.Equal(unitBEarlier) {
			t.Fatalf("after second scan, targets drifted: %+v", targets)
		}

		// Unmute unit b, then move b to a different source: b must NOT carry srcUntil or unitALater.
		if ok, err := db.SetTriggerMute(targets["b"].MuteID, time.Time{}); err != nil || !ok {
			t.Fatalf("unmute unit b: ok=%v err=%v", ok, err)
		}
		bOther := b
		bOther.ID, bOther.Source = "heartbeat:other", "other"
		if err := db.ReplaceScannedTriggers([]TriggerRow{a, bOther}); err != nil {
			t.Fatal(err)
		}
		if got, err := db.TriggerMuteForSend("heartbeat:other", "systemd", "b", "ops", "work", now); err != nil || !got.IsZero() {
			t.Fatalf("moved unit b inherited mute %v (%v), want zero", got, err)
		}

		// Restore shared scan, then unmute the source-level policy via its mute_id.
		if err := db.ReplaceScannedTriggers([]TriggerRow{a, b}); err != nil {
			t.Fatal(err)
		}
		if got, err := db.TriggerMuteForSend("heartbeat:ops", "systemd", "b", "ops", "work", now); err != nil || !got.Equal(srcUntil) {
			t.Fatalf("rejoined unit b = %v (%v), want %v", got, err, srcUntil)
		}
		if ok, err := db.SetTriggerMute(srcTarget.MuteID, time.Time{}); err != nil || !ok {
			t.Fatalf("unmute source-level policy: ok=%v err=%v", ok, err)
		}
		if got, err := db.TriggerMuteForSend("heartbeat:ops", "systemd", "b", "ops", "work", now); err != nil || !got.IsZero() {
			t.Fatalf("unit b after source unmute = %v (%v), want zero", got, err)
		}
		if got, err := db.TriggerMuteForSend("heartbeat:ops", "systemd", "a", "ops", "work", now); err != nil || !got.Equal(unitALater) {
			t.Fatalf("unit a after source unmute = %v (%v), want %v", got, err, unitALater)
		}
		if targetsAfter := findTargets(); len(targetsAfter) != 2 {
			t.Fatalf("source policy remained in MuteTargets after unmute: %+v", targetsAfter)
		}

		// Rescan after unmute keeps source policy cleared; unmuting unit a clears the rest.
		if err := db.ReplaceScannedTriggers([]TriggerRow{a, b}); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.SetTriggerMute(targets["a"].MuteID, time.Time{}); err != nil || !ok {
			t.Fatalf("unmute unit a: ok=%v err=%v", ok, err)
		}
		if row, err := db.GetTrigger("heartbeat:ops"); err != nil || row == nil || !row.MutedUntil.IsZero() {
			t.Fatalf("after full unmute, GetTrigger = %+v (%v), want zero", row, err)
		}
		for _, unit := range []string{"a", "b", ""} {
			if got, err := db.TriggerMuteForSend("heartbeat:ops", "systemd", unit, "ops", "work", now); err != nil || !got.IsZero() {
				t.Fatalf("after full unmute, unit %q send = %v (%v), want zero", unit, got, err)
			}
		}
	})

	t.Run("bare unmute clears source mute when single unit or all units absent", func(t *testing.T) {
		db := openTestDB(t)
		now := time.Now().Truncate(time.Second)
		srcUntil := now.Add(2 * time.Hour)
		if err := db.UpsertPushedTrigger(TriggerRow{
			ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", Target: "ops", TargetProfile: "work", Verb: "send",
		}); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.SetTriggerMute("heartbeat:ops", srcUntil); err != nil || !ok {
			t.Fatalf("mute push-only: ok=%v err=%v", ok, err)
		}
		a := TriggerRow{ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", UnitKind: "systemd", Unit: "a", Target: "ops", TargetProfile: "work"}
		b := TriggerRow{ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", UnitKind: "systemd", Unit: "b", Target: "ops", TargetProfile: "work"}
		if err := db.ReplaceScannedTriggers([]TriggerRow{a, b}); err != nil {
			t.Fatal(err)
		}
		// Ambiguous bare unmute must still be rejected while shared.
		if ok, err := db.SetTriggerMute("heartbeat:ops", time.Time{}); err == nil || ok {
			t.Fatalf("bare unmute on shared source succeeded: ok=%v err=%v", ok, err)
		}
		// Remove both units: pushed row retains source mute, and bare unmute clears it.
		if err := db.ReplaceScannedTriggers(nil); err != nil {
			t.Fatal(err)
		}
		if got, err := db.TriggerMuteForSend("heartbeat:ops", "", "", "ops", "work", now); err != nil || !got.Equal(srcUntil) {
			t.Fatalf("absent shared pushed row = %v (%v), want %v", got, err, srcUntil)
		}
		if ok, err := db.SetTriggerMute("heartbeat:ops", time.Time{}); err != nil || !ok {
			t.Fatalf("bare unmute after units vanished: ok=%v err=%v", ok, err)
		}
		if err := db.ReplaceScannedTriggers([]TriggerRow{a, b}); err != nil {
			t.Fatal(err)
		}
		for _, unit := range []string{"a", "b"} {
			if got, err := db.TriggerMuteForSend("heartbeat:ops", "systemd", unit, "ops", "work", now); err != nil || !got.IsZero() {
				t.Fatalf("rescan after bare unmute revived mute for %s: %v (%v)", unit, got, err)
			}
		}
	})
}

// Finding 2 (review comment 2): implicit (empty) and explicit effective
// default profiles must match in both directions without hard-coding "default"
// and without conflating two distinct profiles.
func TestTriggerMuteProfileCanonicalization(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	until := now.Add(time.Hour)

	cases := []struct {
		name           string
		defaultProfile string // "" means built-in fallback ("default")
		scanProfile    string
		sendProfile    string
		wantMuted      bool
	}{
		{"implicit scan matches explicit default send", "", "", "default", true},
		{"explicit default scan matches implicit send", "", "default", "", true},
		{"implicit scan does not match different profile work", "", "", "work", false},
		{"work scan does not match implicit default send", "", "work", "", false},
		{"custom default work: implicit scan matches explicit work send", "work", "", "work", true},
		{"custom default work: explicit work scan matches implicit send", "work", "work", "", true},
		{"custom default work: implicit scan does not match literal default", "work", "", "default", false},
		{"custom default work: explicit default scan does not match implicit work", "work", "default", "", false},
		{"two distinct profiles never share mute", "work", "work", "home", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestDB(t)
			if tc.defaultProfile != "" {
				db.SetDefaultProfile(tc.defaultProfile)
			}
			u := TriggerRow{
				ID: "systemd:poll", Kind: "systemd", Source: "poll",
				UnitKind: "systemd", Unit: "poll", Target: "ops", TargetProfile: tc.scanProfile,
			}
			if err := db.ReplaceScannedTriggers([]TriggerRow{u}); err != nil {
				t.Fatal(err)
			}
			if ok, err := db.SetTriggerMute(u.ID, until); err != nil || !ok {
				t.Fatalf("mute: ok=%v err=%v", ok, err)
			}
			got, err := db.TriggerMuteForSend(u.ID, "systemd", "poll", "ops", tc.sendProfile, now)
			if err != nil {
				t.Fatalf("TriggerMuteForSend error: %v", err)
			}
			if tc.wantMuted && !got.Equal(until) {
				t.Fatalf("TriggerMuteForSend = %v, want %v", got, until)
			}
			if !tc.wantMuted && !got.IsZero() {
				t.Fatalf("TriggerMuteForSend = %v, want zero", got)
			}
		})
	}

	t.Run("legacy empty target_profile row in trigger_scan_targets matches explicit default", func(t *testing.T) {
		db := openTestDB(t)
		db.SetDefaultProfile("work")
		if _, err := db.db.Exec(`INSERT INTO trigger_scan_targets
			(unit_kind, unit, target, target_profile, id, config_path, last_seen, misses, muted_until)
			VALUES ('systemd', 'poll', 'ops', '', 'heartbeat:ops', '/u/poll.service', ?, 0, ?)`,
			now.Unix(), until.Unix()); err != nil {
			t.Fatal(err)
		}
		if got, err := db.TriggerMuteForSend("heartbeat:ops", "systemd", "poll", "ops", "work", now); err != nil || !got.Equal(until) {
			t.Fatalf("legacy row with configured default work = %v (%v), want %v", got, err, until)
		}
		if got, err := db.TriggerMuteForSend("heartbeat:ops", "systemd", "poll", "ops", "default", now); err != nil || !got.IsZero() {
			t.Fatalf("legacy row matched wrong profile default = %v (%v), want zero", got, err)
		}
	})
}

// Finding 3 (review comment 3): mute/unmute must not reset the 7-day
// verification age of an unverifiable scan-only row, and existing DBs migrate
// safely without losing mutes.
func TestTriggerMuteDoesNotResetVerificationAge(t *testing.T) {
	t.Run("8 days old with mute and unmute removed on first failed scan", func(t *testing.T) {
		db := openTestDB(t)
		now := time.Now().Truncate(time.Second)
		path := "/units/old.service"
		row := TriggerRow{ID: "systemd:old", Kind: "systemd", Source: "old", UnitKind: "systemd", Unit: "old", ConfigPath: path, Target: "ops"}
		if err := db.ReplaceScannedTriggers([]TriggerRow{row}); err != nil {
			t.Fatal(err)
		}
		eightDaysAgo := now.Add(-8 * 24 * time.Hour).Unix()
		if _, err := db.db.Exec(`UPDATE triggers SET verified_at = ?, updated_at = ? WHERE id = ?`, eightDaysAgo, eightDaysAgo, row.ID); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.SetTriggerMute(row.ID, now.Add(time.Hour)); err != nil || !ok {
			t.Fatalf("mute: ok=%v err=%v", ok, err)
		}
		if ok, err := db.SetTriggerMute(row.ID, time.Time{}); err != nil || !ok {
			t.Fatalf("unmute: ok=%v err=%v", ok, err)
		}
		status := &TriggerScanStatus{Failed: map[string]bool{path: true}}
		if err := db.ApplyTriggerScan(nil, status); err != nil {
			t.Fatal(err)
		}
		if got, err := db.GetTrigger(row.ID); err != nil || got != nil {
			t.Fatalf("8-day-old unverifiable row survived after mute+unmute: %+v (%v)", got, err)
		}
	})

	t.Run("seven-day boundary ages after mute and unmute", func(t *testing.T) {
		baseNow := time.Now().Truncate(time.Second)
		sevenDays := int64(maxScanAge / time.Second)
		for _, tc := range []struct {
			name       string
			ageSec     int64
			wantKept   bool
		}{
			{"just under 7 days", sevenDays - 1, true},
			{"exactly at 7 days", sevenDays, false},
			{"just over 7 days", sevenDays + 1, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db := openTestDB(t)
				path := "/units/boundary.service"
				row := TriggerRow{ID: "systemd:boundary", Kind: "systemd", Source: "boundary", UnitKind: "systemd", Unit: "boundary", ConfigPath: path, Target: "ops"}
				if err := db.applyTriggerScanAt([]TriggerRow{row}, nil, baseNow.Unix()-tc.ageSec); err != nil {
					t.Fatal(err)
				}
				if ok, err := db.SetTriggerMute(row.ID, baseNow.Add(time.Hour)); err != nil || !ok {
					t.Fatalf("mute: ok=%v err=%v", ok, err)
				}
				if ok, err := db.SetTriggerMute(row.ID, time.Time{}); err != nil || !ok {
					t.Fatalf("unmute: ok=%v err=%v", ok, err)
				}
				status := &TriggerScanStatus{Failed: map[string]bool{path: true}}
				if err := db.applyTriggerScanAt(nil, status, baseNow.Unix()); err != nil {
					t.Fatal(err)
				}
				got, err := db.GetTrigger(row.ID)
				if err != nil {
					t.Fatal(err)
				}
				if tc.wantKept {
					if got == nil || got.Scanned || got.Unit != "" {
						t.Fatalf("age %ds: want retained unbound row, got %+v", tc.ageSec, got)
					}
				} else if got != nil {
					t.Fatalf("age %ds: want immediate removal, got %+v", tc.ageSec, got)
				}
			})
		}
	})

	t.Run("existing database migrates verified_at and source_muted_until safely", func(t *testing.T) {
		db, err := Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		// Create a pre-migration triggers table (no verified_at, no source_muted_until).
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
		eightDaysAgo := now.Add(-8 * 24 * time.Hour).Unix()
		pushUntil := now.Add(2 * time.Hour)
		if _, err := db.db.Exec(`INSERT INTO triggers (id, kind, source, config_path, unit, unit_kind, scanned, created_at, updated_at)
			VALUES ('systemd:legacy', 'systemd', 'legacy', '/units/legacy.service', 'legacy', 'systemd', 1, ?, ?)`,
			eightDaysAgo, eightDaysAgo); err != nil {
			t.Fatal(err)
		}
		if _, err := db.db.Exec(`INSERT INTO triggers (id, kind, source, target, target_profile, pushed, scanned, muted_until, created_at, updated_at)
			VALUES ('heartbeat:legacy', 'heartbeat', 'legacy', 'ops', 'work', 1, 0, ?, ?, ?)`,
			pushUntil.Unix(), now.Unix(), now.Unix()); err != nil {
			t.Fatal(err)
		}
		// Migrate twice to verify idempotency.
		if err := db.Migrate(); err != nil {
			t.Fatalf("Migrate 1: %v", err)
		}
		if err := db.Migrate(); err != nil {
			t.Fatalf("Migrate 2: %v", err)
		}
		// Mute + unmute the migrated 8-day-old scanned row, then one failed scan must drop it.
		if ok, err := db.SetTriggerMute("systemd:legacy", now.Add(time.Hour)); err != nil || !ok {
			t.Fatalf("mute legacy: ok=%v err=%v", ok, err)
		}
		if ok, err := db.SetTriggerMute("systemd:legacy", time.Time{}); err != nil || !ok {
			t.Fatalf("unmute legacy: ok=%v err=%v", ok, err)
		}
		if err := db.ApplyTriggerScan(nil, &TriggerScanStatus{Failed: map[string]bool{"/units/legacy.service": true}}); err != nil {
			t.Fatal(err)
		}
		if got, err := db.GetTrigger("systemd:legacy"); err != nil || got != nil {
			t.Fatalf("migrated 8-day-old row survived mute+unmute: %+v (%v)", got, err)
		}
		// Pre-existing push-only mute must survive migration and a first shared scan.
		a := TriggerRow{ID: "heartbeat:legacy", Kind: "heartbeat", Source: "legacy", UnitKind: "systemd", Unit: "a", Target: "ops", TargetProfile: "work"}
		b := TriggerRow{ID: "heartbeat:legacy", Kind: "heartbeat", Source: "legacy", UnitKind: "systemd", Unit: "b", Target: "ops", TargetProfile: "work"}
		if err := db.ReplaceScannedTriggers([]TriggerRow{a, b}); err != nil {
			t.Fatal(err)
		}
		if got, err := db.TriggerMuteForSend("heartbeat:legacy", "systemd", "a", "ops", "work", now); err != nil || !got.Equal(pushUntil) {
			t.Fatalf("migrated push-only mute lost after shared scan: %v (%v), want %v", got, err, pushUntil)
		}
	})
}

// Finding 4 (review comment 4): a concurrent scan committing between the
// scanned-identity lookup and source-level mute read must observe one
// consistent snapshot and never miss an active mute.
func TestTriggerMuteForSendSnapshotIsolation(t *testing.T) {
	for _, tc := range []struct {
		name string
		scan []TriggerRow
	}{
		{
			name: "push-only to single unit",
			scan: []TriggerRow{{
				ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops",
				UnitKind: "systemd", Unit: "a", Target: "ops", TargetProfile: "work",
			}},
		},
		{
			name: "push-only to shared units",
			scan: []TriggerRow{
				{ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", UnitKind: "systemd", Unit: "a", Target: "ops", TargetProfile: "work"},
				{ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", UnitKind: "systemd", Unit: "b", Target: "ops", TargetProfile: "work"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			if err := db.UpsertPushedTrigger(TriggerRow{
				ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", Target: "ops", TargetProfile: "work", Verb: "send",
			}); err != nil {
				t.Fatal(err)
			}
			if ok, err := db.SetTriggerMute("heartbeat:ops", until); err != nil || !ok {
				t.Fatalf("mute: ok=%v err=%v", ok, err)
			}

			var scanErr error
			restore := db.setTriggerMuteReadHookForTest(func() {
				done := make(chan struct{})
				go func() {
					defer close(done)
					scanErr = writer.ReplaceScannedTriggers(tc.scan)
				}()
				<-done
			})
			defer restore()

			got, err := db.TriggerMuteForSend("heartbeat:ops", "systemd", "a", "ops", "work", now)
			if err != nil {
				t.Fatalf("TriggerMuteForSend error: %v", err)
			}
			if scanErr != nil {
				t.Fatalf("concurrent scan error: %v", scanErr)
			}
			if !got.Equal(until) {
				t.Fatalf("TriggerMuteForSend during concurrent scan = %v, want %v", got, until)
			}
		})
	}

	t.Run("concurrent scan and mute lookup under race detector", func(t *testing.T) {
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
		if err := db.UpsertPushedTrigger(TriggerRow{
			ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", Target: "ops", TargetProfile: "work", Verb: "send",
		}); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.SetTriggerMute("heartbeat:ops", until); err != nil || !ok {
			t.Fatalf("mute: ok=%v err=%v", ok, err)
		}

		a := TriggerRow{ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", UnitKind: "systemd", Unit: "a", Target: "ops", TargetProfile: "work"}
		b := TriggerRow{ID: "heartbeat:ops", Kind: "heartbeat", Source: "ops", UnitKind: "systemd", Unit: "b", Target: "ops", TargetProfile: "work"}

		done := make(chan error, 2)
		go func() {
			for i := 0; i < 20; i++ {
				var rows []TriggerRow
				switch i % 3 {
				case 0:
					rows = []TriggerRow{a}
				case 1:
					rows = []TriggerRow{a, b}
				case 2:
					rows = nil
				}
				if err := writer.ReplaceScannedTriggers(rows); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
		go func() {
			for i := 0; i < 40; i++ {
				got, err := db.TriggerMuteForSend("heartbeat:ops", "systemd", "a", "ops", "work", now)
				if err != nil {
					done <- err
					return
				}
				if !got.Equal(until) {
					done <- fmt.Errorf("iteration %d: TriggerMuteForSend = %v, want %v", i, got, until)
					return
				}
			}
			done <- nil
		}()
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
	})
}
