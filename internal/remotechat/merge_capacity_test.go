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

func TestMovedRowReusesStorage(t *testing.T) {
	c := rowSet{rows: make([]row, 0, 3), index: make(map[string]int)}
	for _, raw := range raws(
		`{"id":"a","ts":"2026-12-09T12:00:00Z"}`,
		`{"id":"q","queued":true,"ts":"2026-12-09T12:00:01Z"}`,
		`{"id":"b","ts":"2026-12-09T12:00:02Z"}`,
	) {
		if err := c.put(raw); err != nil {
			t.Fatal(err)
		}
	}
	first := &c.rows[0]
	update := json.RawMessage(`{"id":"q","queued":false,"ts":"2026-12-09T12:00:03Z"}`)
	if err := c.update(update); err != nil {
		t.Fatal(err)
	}
	if len(c.rows) != 3 || len(c.index) != 3 {
		t.Fatalf("got %d rows and %d index entries", len(c.rows), len(c.index))
	}
	for i, id := range []string{"a", "b", "q"} {
		if pos, ok := c.index[id]; !ok || pos != i || c.rows[i].id() != id {
			t.Fatalf("expected %q at %d, got %q with index %v", id, i, c.rows[i].id(), c.index)
		}
	}
	if &c.rows[0] != first {
		t.Fatal("moving a row allocated a new backing array")
	}
}

func TestMergeRowOverlappingFields(t *testing.T) {
	// Replacing all six fields still fits in one small map. Compare with
	// copying the same row so the test needs no fixed allocation count.
	base, update := row{}, row{}
	for _, key := range []string{"a", "b", "c", "d", "e", "f"} {
		base[key] = json.RawMessage("1")
		update[key] = json.RawMessage("2")
	}
	var got row
	allocs := func(u row) float64 {
		return testing.AllocsPerRun(100, func() { got, _ = mergeRow(base, u) })
	}
	copyCost, replaceCost := allocs(nil), allocs(update)
	if replaceCost > copyCost {
		t.Errorf("replacing fields took %g allocations, copying took %g", replaceCost, copyCost)
	}
	for key := range base {
		if string(got[key]) != "2" || string(base[key]) != "1" {
			t.Fatalf("field %s after merge: result %s, original %s", key, got[key], base[key])
		}
	}
}
