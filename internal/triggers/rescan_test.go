package triggers

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

func TestScanOnlyMuteContinuity(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "0")
	now := time.Now().Truncate(time.Second)
	until := now.Add(time.Hour)
	unit := statedb.TriggerRow{ID: "systemd:poll", Kind: KindSystemd, Source: "poll",
		UnitKind: KindSystemd, Unit: "poll", ConfigPath: "/units/poll.service", Target: "ops"}
	for _, tc := range []struct {
		name     string
		deadline time.Time
		unmute   bool
		want     time.Time
	}{
		{"active", until, false, until},
		{"expired", now.Add(-time.Hour), false, time.Time{}},
		{"unmute while absent", until, true, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openDB(t)
			scan := func(rows ...statedb.TriggerRow) {
				t.Helper()
				if err := db.ReplaceScannedTriggers(rows); err != nil {
					t.Fatal(err)
				}
			}
			scan(unit)
			if err := SetMute(db, "", unit.ID, tc.deadline); err != nil {
				t.Fatal(err)
			}
			for range 4 {
				scan()
			}
			views, err := Load(db, nil, "box", now)
			if err != nil || len((Filter{}).Apply(views)) != 0 {
				t.Fatalf("absent unit still in default list: %+v, %v", views, err)
			}
			all := (Filter{All: true}).Apply(views)
			if tc.deadline.After(now) {
				if len(all) != 1 || all[0].ID != unit.ID || !all[0].Muted || all[0].Runnable {
					t.Errorf("expected only the preserved mute in --all: %+v", all)
				}
			} else if len(all) != 0 {
				t.Errorf("expired mute visible: %+v", all)
			}
			if tc.deadline.After(now) {
				if row, err := db.GetTrigger(unit.ID); err != nil || row == nil || row.Scanned || row.Unit != "" || row.ConfigPath != "" || !row.MutedUntil.Equal(until) {
					t.Errorf("missing unit should keep only the mute, without a runnable binding: %+v, %v", row, err)
				}
			}
			if tc.unmute {
				if err := SetMute(db, "", unit.ID, time.Time{}); err != nil {
					t.Fatal(err)
				}
			}
			scan(unit)
			if row, err := db.GetTrigger(unit.ID); err != nil || row == nil || !row.Scanned || row.Unit != unit.Unit || !row.MutedUntil.Equal(tc.want) {
				t.Errorf("re-added unit = %+v, %v", row, err)
			}
			if got := MutedUntil(db, unit.ID, now); !got.Equal(tc.want) {
				t.Fatalf("receiver mute after re-add = %v, want %v", got, tc.want)
			}
			if got := MutedUntil(db, unit.ID, until); !got.IsZero() {
				t.Fatalf("mute still active at deadline: %v", got)
			}
		})
	}
}

func TestScanOnlyMuteIdentity(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "0")
	a := Found{Kind: KindSystemd, Unit: "check", Target: "ops", TargetProfile: "work", Source: "heartbeat:check"}
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	for _, change := range []string{"unit", "scheduler", "target", "profile", "source"} {
		t.Run(change, func(t *testing.T) {
			db := openDB(t)
			scan := func(found ...Found) {
				t.Helper()
				if err := ApplyScan(db, "", "box", found); err != nil {
					t.Fatal(err)
				}
			}
			scan(a)
			if err := SetMute(db, "", a.ID(), until); err != nil {
				t.Fatal(err)
			}
			scan()
			b := a
			switch change {
			case "unit":
				b.Unit = "other"
			case "scheduler":
				b.Kind = KindLaunchd
			case "target":
				b.Target = "other"
			case "profile":
				b.TargetProfile = "other"
			case "source":
				b.Source = "heartbeat:new"
			}
			scan(b)
			want := time.Time{}
			if change == "source" {
				want = until
			}
			if got := MutedUntil(db, b.ID(), time.Now()); !got.Equal(want) {
				t.Errorf("replacement mute = %v, want %v", got, want)
			}
			scan(a)
			if got := MutedUntil(db, a.ID(), time.Now()); !got.Equal(until) {
				t.Errorf("original mute = %v, want %v", got, until)
			}
		})
	}
}

func TestScanOnlyMuteDuringAbsence(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "0")
	db := openDB(t)
	unit := Found{Kind: KindSystemd, Unit: "check", Target: "ops"}
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := ApplyScan(db, "", "box", []Found{unit}); err != nil {
		t.Fatal(err)
	}
	if err := SetMute(db, "", unit.ID(), until); err != nil {
		t.Fatal(err)
	}
	if err := ApplyScan(db, "", "box", nil); err != nil {
		t.Fatal(err)
	}
	fire := Fire{Source: Source{Kind: unit.Kind, Name: unit.Unit}, Target: unit.Target, Outcome: OutcomeMuted}
	if err := Record(db, "", "box", fire); err != nil {
		t.Fatal(err)
	}
	if got := MutedUntil(db, unit.ID(), time.Now()); !got.Equal(until) {
		t.Errorf("recording a muted fire hid the mute: got %v, want %v", got, until)
	}
	if err := SetMute(db, "", unit.ID(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := ApplyScan(db, "", "box", []Found{unit}); err != nil {
		t.Fatal(err)
	}
	if got := MutedUntil(db, unit.ID(), time.Now()); !got.IsZero() {
		t.Errorf("unmute lost: %v", got)
	}
}

// A shared source has one receiver deadline but no runnable binding. Once
// the collision resolves, only the original four-field key keeps its mute.
func TestProbeCollideThenSingle(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "0")
	a := Found{Kind: KindLaunchd, Unit: "a", Source: "heartbeat:ops", Verb: "send", Target: "x", TargetProfile: "work"}
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	for _, change := range []string{"unit", "scheduler", "target", "profile"} {
		t.Run(change, func(t *testing.T) {
			db := openDB(t)
			scan := func(found ...Found) {
				t.Helper()
				if err := ApplyScan(db, "", "box", found); err != nil {
					t.Fatal(err)
				}
			}
			b := a
			switch change {
			case "unit":
				b.Unit = "b"
			case "scheduler":
				b.Kind = KindSystemd
			case "target":
				b.Target = "y"
			case "profile":
				b.TargetProfile = "home"
			}
			scan(a)
			if err := SetMute(db, "", a.ID(), until); err != nil {
				t.Fatal(err)
			}
			scan(a, b)
			if row, err := db.GetTrigger(a.ID()); err != nil || row == nil || row.Unit != "" || row.Target != "" || !row.MutedUntil.Equal(until) {
				t.Errorf("shared source = %+v, %v", row, err)
			}
			scan(b, a)
			scan(b)
			if got := MutedUntil(db, b.ID(), time.Now()); !got.IsZero() {
				t.Errorf("different identity inherited %v", got)
			}
			scan(a, b)
			scan(a)
			if got := MutedUntil(db, a.ID(), time.Now()); !got.Equal(until) {
				t.Errorf("original identity lost deadline: %v", got)
			}
		})
	}
}

func TestSharedSourceMuteDeadlines(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "0")
	db := openDB(t)
	a := Found{Kind: KindSystemd, Unit: "a", Source: "heartbeat:ops", Target: "ops"}
	b := a
	b.Unit, b.Source = "b", "heartbeat:other"
	scan := func(found ...Found) {
		t.Helper()
		if err := ApplyScan(db, "", "box", found); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Truncate(time.Second)
	short, long := now.Add(time.Hour), now.Add(2*time.Hour)
	scan(a, b)
	for id, deadline := range map[string]time.Time{a.ID(): long, b.ID(): short} {
		if err := SetMute(db, "", id, deadline); err != nil {
			t.Fatal(err)
		}
	}
	shared := b
	shared.Source = a.Source
	scan(a, shared)
	if err := SetMute(db, "", a.ID(), time.Time{}); err == nil {
		t.Errorf("ambiguous unmute accepted")
	}
	if got := MutedUntil(db, a.ID(), now); !got.Equal(long) {
		t.Errorf("shared deadline = %v, want %v", got, long)
	}
	scan(a, b)
	if got := MutedUntil(db, b.ID(), now); !got.Equal(short) {
		t.Errorf("short deadline = %v, want %v", got, short)
	}
	scan(a, shared)
	scan()
	if err := SetMute(db, "", a.ID(), long.Add(time.Hour)); err == nil {
		t.Errorf("ambiguous detached mute accepted")
	}
	if err := SetMute(db, "", "@mute/heartbeat%3Aops/systemd/a/ops/", time.Time{}); err != nil {
		t.Errorf("unmute detached a: %v", err)
	}
	scan(a, b)
	if got := MutedUntil(db, a.ID(), now); !got.IsZero() {
		t.Errorf("unmuted a still muted until %v", got)
	}
	if got := MutedUntil(db, b.ID(), now); !got.Equal(short) {
		t.Errorf("unmuting a changed b to %v, want %v", got, short)
	}
}
