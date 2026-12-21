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
