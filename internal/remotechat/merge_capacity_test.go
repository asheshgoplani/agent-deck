package remotechat

import (
	"encoding/json"
	"testing"
	"time"
)

func TestMergeBoundsInitialCapacity(t *testing.T) {
	// Skipped rows must not reserve space for an arbitrarily large result.
	rows := make([]json.RawMessage, 2*DefaultMaxRows)
	rows[0] = json.RawMessage(`{"id":"first"}`)
	got := Merge(rows, []Intent{{ID: "pending"}}, time.Time{})
	if len(got) != 2 || string(got[0].Row) != string(rows[0]) || got[1].Intent == nil || got[1].Intent.ID != "pending" {
		t.Fatal("expected one row followed by the pending intent")
	}
	if cap(got) > DefaultMaxRows {
		t.Fatalf("reserved %d messages for %d results, initial limit %d", cap(got), len(got), DefaultMaxRows)
	}
	// The limit is only a hint. Preserve large valid histories.
	for i := range rows {
		rows[i] = rows[0]
	}
	if got := Merge(rows, nil, time.Time{}); len(got) != len(rows) {
		t.Fatalf("merged %d of %d rows", len(got), len(rows))
	}
}
