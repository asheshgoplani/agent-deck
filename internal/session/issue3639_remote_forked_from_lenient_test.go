package session

import (
	"encoding/json"
	"testing"
)

// Issue #3639 review: forked_from is an optional display hint, so one row
// with an unexpected forked_from type must not fail the whole listing; the
// value reads as absent and every other row and field decodes as usual.
func TestIssue3639_RemoteForkedFromWrongTypeLegacyListing(t *testing.T) {
	rows, err := parseRemoteSessions([]byte(`[
		{"id":"fork-1","title":"one","forked_from":"origin-1"},
		{"id":"fork-2","title":"two","forked_from":42}
	]`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if rows[0].ForkedFrom != "origin-1" {
		t.Fatalf("row 1 forked_from = %q, want origin-1", rows[0].ForkedFrom)
	}
	if rows[1].ID != "fork-2" || rows[1].Title != "two" || rows[1].ForkedFrom != "" {
		t.Fatalf("row 2 = id %q title %q forked_from %q, want fork-2/two/\"\"", rows[1].ID, rows[1].Title, rows[1].ForkedFrom)
	}
	encoded, _ := json.Marshal(rows)
	var forwarded []map[string]any
	_ = json.Unmarshal(encoded, &forwarded)
	if got := forwarded[0]["forked_from"]; got != "origin-1" {
		t.Fatalf("forwarded row 1 forked_from = %v, want origin-1", got)
	}
	if _, has := forwarded[1]["forked_from"]; has {
		t.Fatalf("row 2 forwarded with a forked_from key: %s", encoded)
	}
}

// The same tolerance on the sync paths: a reply envelope (full or delta)
// and the saved sync state both decode RemoteSyncRow, whose Order and Rank
// must still come through.
func TestIssue3639_RemoteForkedFromWrongTypeSyncReply(t *testing.T) {
	for _, bad := range []string{`42`, `{"id":"x"}`, `["x"]`, `true`, `null`} {
		var env RemoteSyncEnvelope
		data := `{"sync":1,"full":false,"sessions":[` +
			`{"id":"a","title":"a","order":3,"rank":1,"forked_from":` + bad + `},` +
			`{"id":"b","title":"b","order":4,"forked_from":"a"}]}`
		if err := json.Unmarshal([]byte(data), &env); err != nil {
			t.Fatalf("forked_from %s: envelope failed to decode: %v", bad, err)
		}
		if len(env.Sessions) != 2 {
			t.Fatalf("forked_from %s: sessions = %d, want 2", bad, len(env.Sessions))
		}
		a, b := env.Sessions[0], env.Sessions[1]
		if a.ID != "a" || a.Order != 3 || a.Rank != 1 || a.ForkedFrom != "" {
			t.Fatalf("forked_from %s: row a = %+v", bad, a)
		}
		if b.ForkedFrom != "a" || b.Order != 4 {
			t.Fatalf("forked_from %s: row b = %+v", bad, b)
		}

		var st remoteSyncState
		if err := json.Unmarshal([]byte(`{"rows":[{"id":"a","order":2,"forked_from":`+bad+`}]}`), &st); err != nil {
			t.Fatalf("forked_from %s: sync state failed to decode: %v", bad, err)
		}
	}
}

// forked_from is looked up as an ID (the "fork of" preview matches it to a
// row's ID), so it is never cleaned into some other ID: a malformed value
// reads as absent, and the row is kept.
func TestIssue3639_RemoteForkedFromMalformedNotCleanedIntoID(t *testing.T) {
	rows, err := parseRemoteSessions([]byte(`[
		{"id":"abcd","title":"other"},
		{"id":"fork-1","title":"fork","forked_from":"ab\u001b[2Jcd"}
	]`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2 (a malformed forked_from must not drop the row)", len(rows))
	}
	if got := rows[1].ForkedFrom; got != "" {
		t.Fatalf("malformed forked_from became %q, want \"\" (it must not resolve to row %q)", got, rows[0].ID)
	}
}
