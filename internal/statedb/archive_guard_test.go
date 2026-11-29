package statedb

import (
	"encoding/json"
	"testing"
	"time"
)

// Issue #3135: the archive of a gone worker is a compare-and-set on the row
// it was judged from.
func TestArchiveIfUnchanged(t *testing.T) {
	at := time.Unix(1796000000, 0).UTC()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, db *StateDB, id string)
		want   bool
	}{
		{name: "unchanged row is archived", want: true},
		{name: "restarted (status changed)", change: func(t *testing.T, db *StateDB, id string) {
			if err := db.PersistInstanceStatusesTx([]InstanceStatusUpdate{{ID: id, Status: "starting"}}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "sent to meanwhile", change: func(t *testing.T, db *StateDB, id string) {
			if err := db.WriteLastSentAt(id, time.Now().Unix()); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "identity rewritten meanwhile", change: func(t *testing.T, db *StateDB, id string) {
			row, err := db.LoadInstanceByID(id)
			if err != nil || row == nil {
				t.Fatalf("load: %v", err)
			}
			row.ToolData = json.RawMessage(`{"claude_session_id":"other"}`)
			if err := db.SaveInstance(row); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "archived meanwhile", change: func(t *testing.T, db *StateDB, id string) {
			if err := db.SetArchived(id, time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newTestDB(t)
			const id = "gone-worker"
			if err := db.SaveInstance(&InstanceRow{
				ID: id, Title: id, ProjectPath: "/tmp/project", GroupPath: "grp", Tool: "claude",
				Status: "error", TmuxSession: "agentdeck_gone", ParentSessionID: "parent",
				CreatedAt: time.Now().Add(-time.Hour), ToolData: json.RawMessage("{}"),
			}); err != nil {
				t.Fatal(err)
			}
			guard, found, err := db.ReadArchiveGuard(id)
			if err != nil || !found {
				t.Fatalf("ReadArchiveGuard: found=%v err=%v", found, err)
			}
			if guard.Status != "error" || guard.TmuxSession != "agentdeck_gone" || guard.ParentSessionID != "parent" {
				t.Fatalf("guard does not reflect the row: %+v", guard)
			}
			if tc.change != nil {
				tc.change(t, db, id)
			}
			before, _, _ := db.ReadArchiveGuard(id)
			got, err := db.ArchiveIfUnchanged(guard, at, "stopped")
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("ArchiveIfUnchanged = %v, want %v", got, tc.want)
			}
			after, found, err := db.ReadArchiveGuard(id)
			if err != nil || !found {
				t.Fatalf("row lost: found=%v err=%v", found, err)
			}
			if tc.want {
				if after.ArchivedAt != at.Unix() || after.Status != "stopped" {
					t.Fatalf("archive not written: %+v", after)
				}
			} else if after != before {
				t.Fatalf("refused archive changed the row: before %+v after %+v", before, after)
			}
		})
	}
	t.Run("missing row", func(t *testing.T) {
		db := newTestDB(t)
		if _, found, err := db.ReadArchiveGuard("nope"); err != nil || found {
			t.Fatalf("missing row: found=%v err=%v", found, err)
		}
	})
}
