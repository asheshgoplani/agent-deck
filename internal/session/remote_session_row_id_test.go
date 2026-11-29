package session

import (
	"encoding/json"
	"testing"
)

// A remote session row is keyed by its ID (the sync cache, the TUI, `remote
// sessions`), so a row the remote sends with an empty ID, or with no id
// field at all, is refused: several such rows would overwrite each other
// under the key "". The other IDs a row carries (parent, claude, codex)
// stay optional: empty is fine, a non-empty one must be well formed.
func TestRemoteSessionRow_WithoutIDIsDropped(t *testing.T) {
	body := `[{"id":"","title":"empty id"},{"title":"no id field"},` +
		`{"id":"abc12345-1700000000","title":"ok","parent_session_id":"","claude_session_id":"","codex_session_id":""}]`
	rows, err := parseRemoteSessions([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "abc12345-1700000000" {
		t.Fatalf("listing rows = %+v, want only abc12345-1700000000", rows)
	}

	// The sync path decodes RemoteSyncRow and stores it under its ID.
	var synced []RemoteSyncRow
	if err := json.Unmarshal([]byte(`[{"id":"","title":"a","order":1},{"title":"b","order":2},{"id":"good-1","title":"c","order":3}]`), &synced); err != nil {
		t.Fatal(err)
	}
	slot := &remoteSyncSlot{ident: remoteSyncIdentity{name: "box"}, rows: map[string]RemoteSyncRow{}}
	for _, row := range synced {
		kept := slot.upsert(row)
		if want := row.ID == "good-1"; kept != want {
			t.Errorf("upsert(id %q, title %q) = %v, want %v", row.ID, row.Title, kept, want)
		}
	}
	if _, ok := slot.rows[""]; ok || len(slot.rows) != 1 {
		t.Fatalf("slot rows = %v, want only good-1", slot.rows)
	}

	// The exported gate itself, as the TUI snapshot load calls it.
	for _, r := range []RemoteSessionInfo{{}, {ID: "", Title: "t", ParentSessionID: "p-1"}} {
		if SanitizeRemoteSession("box", &r) {
			t.Errorf("SanitizeRemoteSession kept a row with no id: %+v", r)
		}
	}
	ok := RemoteSessionInfo{ID: "good-2"}
	if !SanitizeRemoteSession("box", &ok) {
		t.Errorf("SanitizeRemoteSession refused a row with a valid id and no optional ids")
	}
}
