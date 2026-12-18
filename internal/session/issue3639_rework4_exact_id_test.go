package session

import (
	"encoding/json"
	"testing"
	"time"
)

// Fourth rework of #3639: the origin id is kept exactly as stored. Legacy
// import and SQLite loading keep an id byte for byte (a trailing space
// included), so the fork's link must name that same id, or the exact-key
// lookup misses its source or names another row.
func TestIssue3639_ForkedFromKeepsExactStoredID(t *testing.T) {
	const legacyID = "legacy-origin "

	src := &Instance{ID: legacyID, Title: "origin", ProjectPath: "/tmp/o", GroupPath: "g", Tool: "claude", Status: StatusIdle, CreatedAt: time.Now()}
	fork := &Instance{ID: "fork-3639", Title: "fork", ProjectPath: "/tmp/o", GroupPath: "g", Tool: "claude", Status: StatusIdle, CreatedAt: time.Now()}
	markForkOf(fork, src)
	if fork.ForkedFrom != legacyID {
		t.Fatalf("markForkOf recorded %q, want the source id %q", fork.ForkedFrom, legacyID)
	}

	row, err := instanceToRow(fork)
	if err != nil {
		t.Fatal(err)
	}
	if got := ReadForkedFromFromToolData(row.ToolData); got != legacyID {
		t.Fatalf("serialized forked_from = %q, want %q (blob %s)", got, legacyID, row.ToolData)
	}
	if got := instanceDataFromRow(row).ForkedFrom; got != legacyID {
		t.Fatalf("row decode forked_from = %q, want %q", got, legacyID)
	}
	d := &InstanceData{}
	applyRowToolDataSlow(d, row)
	if got := d.ForkedFrom; got != legacyID {
		t.Fatalf("slow decode forked_from = %q, want %q", got, legacyID)
	}

	s := newTestStorage(t)
	if err := s.SaveWithGroups([]*Instance{src, fork}, nil); err != nil {
		t.Fatalf("save: %v", err)
	}
	lite, _, err := s.LoadLite()
	if err != nil {
		t.Fatalf("LoadLite: %v", err)
	}
	ids := map[string]string{}
	for _, d := range lite {
		ids[d.ID] = d.ForkedFrom
	}
	if _, ok := ids[legacyID]; !ok {
		t.Fatalf("source id not kept by storage: %v", ids)
	}
	if got := ids[fork.ID]; got != legacyID {
		t.Fatalf("LoadLite forked_from = %q, want %q", got, legacyID)
	}
	loaded, err := s.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, inst := range loaded {
		if inst.ID == fork.ID && inst.ForkedFrom != legacyID {
			t.Fatalf("Load forked_from = %q, want %q", inst.ForkedFrom, legacyID)
		}
	}

	if got := ReadForkedFromFromToolData(json.RawMessage(`{"forked_from":" o-1 "}`)); got != " o-1 " {
		t.Fatalf("ReadForkedFromFromToolData = %q, want the stored %q", got, " o-1 ")
	}
}
