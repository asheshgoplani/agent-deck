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
			scan()
			scan()
			if rows, err := db.ListTriggers(); err != nil || len(rows) != 0 {
				t.Fatalf("absent unit still listed: %+v, %v", rows, err)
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
