package session

import (
	"encoding/json"
	"testing"
)

// Issue #3639: a fleet row carries the remote's forked_from, so the
// controller can show the same fork cue a local fork gets.

// The remote's `list --json` forked_from is decoded and forwarded (what
// `remote sessions --json` prints).
func TestIssue3639_RemoteSessionInfoDecodesForkedFrom(t *testing.T) {
	rows, err := parseRemoteSessions([]byte(`[{"id":"fork-1","title":"fork","forked_from":"origin-1"}]`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	var forwarded []map[string]any
	encoded, err := json.Marshal(rows)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := json.Unmarshal(encoded, &forwarded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := forwarded[0]["forked_from"]; got != "origin-1" {
		t.Fatalf("forwarded forked_from = %v, want origin-1", got)
	}
}

// An older remote omits the key: the row decodes with no origin and is
// forwarded without the key.
func TestIssue3639_RemoteSessionInfoOlderRemoteNoForkedFrom(t *testing.T) {
	rows, err := parseRemoteSessions([]byte(`[{"id":"plain","title":"plain"}]`))
	if err != nil || len(rows) != 1 {
		t.Fatalf("parse: %v rows=%d", err, len(rows))
	}
	encoded, _ := json.Marshal(rows)
	var forwarded []map[string]any
	_ = json.Unmarshal(encoded, &forwarded)
	if _, has := forwarded[0]["forked_from"]; has {
		t.Fatalf("older remote row gained a forked_from key: %s", encoded)
	}
}

// A hostile forked_from never reaches the TUI: it is not a valid ID, so it
// reads as absent (never cleaned into some other ID), and the row itself is
// kept (the origin is an optional hint, not a key).
func TestIssue3639_RemoteForkedFromSanitized(t *testing.T) {
	rows, err := parseRemoteSessions([]byte(`[{"id":"fork-1","title":"fork","forked_from":"origin\u001b]52;c;aGk=\u0007-1"}]`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("row with a hostile forked_from was dropped: rows=%d", len(rows))
	}
	if rows[0].ForkedFrom != "" {
		t.Fatalf("hostile forked_from kept as %q, want \"\"", rows[0].ForkedFrom)
	}
	encoded, _ := json.Marshal(rows)
	var forwarded []map[string]any
	_ = json.Unmarshal(encoded, &forwarded)
	if got, has := forwarded[0]["forked_from"]; has {
		t.Fatalf("hostile forked_from forwarded as %q: %s", got, encoded)
	}
}
