package statedb

import (
	"encoding/json"
	"testing"
	"time"
)

// A Devin claim that commits between a full save's pre-read and its write
// survives the save; otherwise a second instance could claim the same id.
// A caller that sets devin_session_id itself still wins.
func TestSaveInstances_KeepsDevinClaimCommittedAfterPreRead(t *testing.T) {
	db := newTestDB(t)
	now := time.Now()
	row := func(id string, toolData string) *InstanceRow {
		return &InstanceRow{ID: id, Title: id, ProjectPath: "/p", GroupPath: "g", Tool: "devin",
			Status: "idle", CreatedAt: now, LastAccessed: now, ToolData: json.RawMessage(toolData)}
	}
	a, b := row("devin-a", `{}`), row("devin-b", `{}`)
	if err := db.SaveInstances([]*InstanceRow{a, b}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	old := saveAfterPreRead
	t.Cleanup(func() { saveAfterPreRead = old })
	saveAfterPreRead = func() {
		saveAfterPreRead = func() {}
		if claimed, err := db.ClaimDevinSessionBinding("devin-a", "conv-x", now); err != nil || !claimed {
			t.Errorf("claim between pre-read and write = %v, %v", claimed, err)
		}
	}
	if err := db.SaveInstances([]*InstanceRow{a, b}); err != nil {
		t.Fatalf("save: %v", err)
	}
	if claimed, err := db.ClaimDevinSessionBinding("devin-b", "conv-x", now); err != nil || claimed {
		t.Fatalf("second instance claimed conv-x = %v, %v: the save dropped devin-a's claim", claimed, err)
	}

	// SaveInstance, the single-row path, keeps it too.
	if err := db.SaveInstance(row("devin-a", `{}`)); err != nil {
		t.Fatalf("SaveInstance: %v", err)
	}
	if claimed, _ := db.ClaimDevinSessionBinding("devin-b", "conv-x", now); claimed {
		t.Fatal("SaveInstance dropped devin-a's claim")
	}

	// The caller's own value takes effect.
	if err := db.SaveInstance(row("devin-a", `{"devin_session_id":""}`)); err != nil {
		t.Fatalf("SaveInstance clear: %v", err)
	}
	if claimed, err := db.ClaimDevinSessionBinding("devin-b", "conv-x", now); err != nil || !claimed {
		t.Fatalf("after devin-a's save cleared it, devin-b claim = %v, %v, want true", claimed, err)
	}
}

// A stale in-memory snapshot that still carries an id its instance released
// must not write it back once another instance holds it.
func TestSaveInstance_StaleSnapshotCannotRestoreReleasedDevinID(t *testing.T) {
	db := newTestDB(t)
	now := time.Now()
	row := func(id, toolData string) *InstanceRow {
		return &InstanceRow{ID: id, Title: id, ProjectPath: "/p", GroupPath: "g", Tool: "devin",
			Status: "idle", CreatedAt: now, LastAccessed: now, ToolData: json.RawMessage(toolData)}
	}
	if err := db.SaveInstances([]*InstanceRow{row("devin-a", `{}`), row("devin-b", `{}`)}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if claimed, err := db.ClaimDevinSessionBinding("devin-a", "conv-x", now); err != nil || !claimed {
		t.Fatalf("a claims conv-x = %v, %v", claimed, err)
	}
	stale := row("devin-a", `{"devin_session_id":"conv-x"}`) // snapshot taken now
	if err := db.WriteDevinSessionBinding("devin-a", "", now); err != nil {
		t.Fatalf("a releases conv-x: %v", err)
	}
	if claimed, err := db.ClaimDevinSessionBinding("devin-b", "conv-x", now); err != nil || !claimed {
		t.Fatalf("b claims conv-x = %v, %v", claimed, err)
	}
	for name, save := range map[string]func() error{
		"SaveInstance": func() error { return db.SaveInstance(stale) },
		"SaveInstances": func() error {
			return db.SaveInstances([]*InstanceRow{stale, row("devin-b", `{"devin_session_id":"conv-x"}`)})
		},
	} {
		if err := save(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		held, err := db.DevinSessionIDsBoundElsewhere("devin-b")
		if err != nil {
			t.Fatalf("%s: read peers: %v", name, err)
		}
		if held["conv-x"] {
			t.Fatalf("%s wrote the released conv-x back to devin-a while devin-b holds it", name)
		}
	}
}
