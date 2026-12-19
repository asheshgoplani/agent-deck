package statedb

import (
	"encoding/json"
	"testing"
	"time"
)

// Issue #3639: the status feed (`list --cached --json`) reads forked_from
// from the tool_data extras zone, "" for a session that is not a fork.
func TestIssue3639_StatusFeedReadsForkedFrom(t *testing.T) {
	db := newTestDB(t)
	seedFeedInstance(t, db, "origin", 1)
	if err := db.SaveInstance(&InstanceRow{
		ID: "fork", Title: "title fork", ProjectPath: "/p", GroupPath: "g", Order: 2,
		Tool: "claude", Status: "idle", CreatedAt: time.Now(), ToolData: json.RawMessage(`{"forked_from":"origin"}`),
	}); err != nil {
		t.Fatalf("SaveInstance: %v", err)
	}
	rows := feedByID(t, db)
	if got := rows["fork"].ForkedFrom; got != "origin" {
		t.Fatalf("fork ForkedFrom = %q, want origin", got)
	}
	if got := rows["origin"].ForkedFrom; got != "" {
		t.Fatalf("origin ForkedFrom = %q, want empty", got)
	}
}

// Fourth rework: the feed gives the stored origin id byte for byte.
func TestIssue3639_StatusFeedKeepsExactForkedFrom(t *testing.T) {
	db := newTestDB(t)
	if err := db.SaveInstance(&InstanceRow{
		ID: "fork", Title: "title fork", ProjectPath: "/p", GroupPath: "g", Order: 2,
		Tool: "claude", Status: "idle", CreatedAt: time.Now(), ToolData: json.RawMessage(`{"forked_from":"legacy-origin "}`),
	}); err != nil {
		t.Fatalf("SaveInstance: %v", err)
	}
	if got := feedByID(t, db)["fork"].ForkedFrom; got != "legacy-origin " {
		t.Fatalf("fork ForkedFrom = %q, want %q", got, "legacy-origin ")
	}
}
