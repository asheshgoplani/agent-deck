package session

import (
	"fmt"
	"path/filepath"
	"testing"
)

func remoteSyncTestRows(n int) []RemoteSyncRow {
	rows := make([]RemoteSyncRow, n)
	for i := range rows {
		rows[i] = RemoteSyncRow{RemoteSessionInfo: RemoteSessionInfo{ID: fmt.Sprintf("id-%05d", i), Title: "t", Status: "stopped"}, Order: i}
	}
	return rows
}

// More deletions than the tombstone cap keep the newest RemoteSyncTombstoneCap
// and raise the floor, so a cursor taken before them resyncs in full while a
// cursor taken after the dropped ones still gets a delta.
func TestRemoteSyncAnswer_TombstoneCapRaisesFloor(t *testing.T) {
	path := filepath.Join(t.TempDir(), RemoteSyncJournalName)
	n := RemoteSyncTombstoneCap + 10
	first, err := RemoteSyncAnswer(path, remoteSyncTestRows(n), RemoteSyncRequest{Scope: RemoteSyncScopeAll})
	if err != nil {
		t.Fatal(err)
	}
	if !first.Full || len(first.Sessions) != n {
		t.Fatalf("first pass: full=%v rows=%d", first.Full, len(first.Sessions))
	}
	gone, err := RemoteSyncAnswer(path, nil, RemoteSyncRequest{Scope: RemoteSyncScopeAll, Cursor: first.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	if !gone.Full || len(gone.Sessions) != 0 {
		t.Fatalf("cursor below the raised floor: want an empty full resync, got full=%v rows=%d removed=%d", gone.Full, len(gone.Sessions), len(gone.Removed))
	}
	j := loadRemoteSyncJournal(path)
	if len(j.Gone) != RemoteSyncTombstoneCap || j.Floor != uint64(n+10) {
		t.Fatalf("journal keeps %d tombstones with floor %d, want %d and %d", len(j.Gone), j.Floor, RemoteSyncTombstoneCap, n+10)
	}
	atFloor := formatRemoteSyncCursor(j.Epoch, j.Floor)
	d, err := RemoteSyncAnswer(path, nil, RemoteSyncRequest{Scope: RemoteSyncScopeAll, Cursor: atFloor})
	if err != nil {
		t.Fatal(err)
	}
	if d.Full || len(d.Removed) != RemoteSyncTombstoneCap {
		t.Fatalf("cursor at the floor: full=%v removed=%d", d.Full, len(d.Removed))
	}
}

// A row that comes back after being deleted loses its tombstone and is an
// upsert again.
func TestRemoteSyncAnswer_RecreatedRowDropsTombstone(t *testing.T) {
	path := filepath.Join(t.TempDir(), RemoteSyncJournalName)
	rows := remoteSyncTestRows(2)
	env, err := RemoteSyncAnswer(path, rows, RemoteSyncRequest{})
	if err != nil {
		t.Fatal(err)
	}
	env, err = RemoteSyncAnswer(path, rows[:1], RemoteSyncRequest{Cursor: env.Cursor})
	if err != nil || len(env.Removed) != 1 {
		t.Fatalf("delete: %+v %v", env, err)
	}
	env, err = RemoteSyncAnswer(path, rows, RemoteSyncRequest{Cursor: env.Cursor})
	if err != nil || len(env.Removed) != 0 || len(env.Sessions) != 1 || env.Sessions[0].ID != rows[1].ID {
		t.Fatalf("recreate: %+v %v", env, err)
	}
	if j := loadRemoteSyncJournal(path); len(j.Gone) != 0 {
		t.Fatalf("tombstone kept after recreate: %v", j.Gone)
	}
}

func TestParseRemoteSyncToken(t *testing.T) {
	for _, tc := range []struct {
		tok  string
		want int
		ok   bool
	}{
		{"ab.12", 1, true},
		{"ab.12.3", 2, true},
		{"ab.12", 2, false},
		{".12", 1, false},
		{"ab.x", 1, false},
		{"ab.-1", 1, false},
		{"", 1, false},
	} {
		if _, _, ok := parseRemoteSyncToken(tc.tok, tc.want); ok != tc.ok {
			t.Errorf("parseRemoteSyncToken(%q, %d) ok=%v, want %v", tc.tok, tc.want, ok, tc.ok)
		}
	}
}

// A row deleted and recreated in the other scope still leaves its old
// scope: a cursor from before the deletion gets its removal there and an
// upsert in the new scope.
func TestRemoteSyncAnswer_RecreatedInOtherScopeIsRemoved(t *testing.T) {
	path := filepath.Join(t.TempDir(), RemoteSyncJournalName)
	rows := remoteSyncTestRows(2)
	active, err := RemoteSyncAnswer(path, rows, RemoteSyncRequest{Scope: RemoteSyncScopeActive})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RemoteSyncAnswer(path, rows[:1], RemoteSyncRequest{}); err != nil {
		t.Fatal(err)
	}
	back := rows[1]
	back.Archived = true
	if _, err := RemoteSyncAnswer(path, []RemoteSyncRow{rows[0], back}, RemoteSyncRequest{}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		scope       string
		wantRemoved bool
	}{{RemoteSyncScopeActive, true}, {RemoteSyncScopeArchived, false}} {
		env, err := RemoteSyncAnswer(path, []RemoteSyncRow{rows[0], back}, RemoteSyncRequest{Scope: tc.scope, Cursor: active.Cursor})
		if err != nil || env.Full {
			t.Fatalf("%s: %+v %v", tc.scope, env, err)
		}
		removed := len(env.Removed) == 1 && env.Removed[0] == back.ID
		upserted := len(env.Sessions) == 1 && env.Sessions[0].ID == back.ID
		if removed != tc.wantRemoved || upserted == tc.wantRemoved {
			t.Fatalf("%s: removed %v sessions %d, want removed=%v", tc.scope, env.Removed, len(env.Sessions), tc.wantRemoved)
		}
	}
}

// A paged full resync ends even when every row changes between pages: rows
// changed after the base come in the delta from the final cursor.
func TestRemoteSyncAnswer_FullPagingEndsWhileRowsChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), RemoteSyncJournalName)
	rows := remoteSyncTestRows(4)
	pass := 0
	changed := func() []RemoteSyncRow {
		pass++
		out := make([]RemoteSyncRow, len(rows))
		for i, r := range rows {
			r.Title = fmt.Sprintf("pass %d", pass)
			out[i] = r
		}
		return out
	}
	env, err := RemoteSyncAnswer(path, changed(), RemoteSyncRequest{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	pages := 1
	for env.Next != "" {
		if pages > len(rows) {
			t.Fatalf("resync still paging after %d pages", pages)
		}
		if env, err = RemoteSyncAnswer(path, changed(), RemoteSyncRequest{Limit: 1, Page: env.Next}); err != nil {
			t.Fatal(err)
		}
		pages++
	}
	if env.Cursor == "" {
		t.Fatal("last page has no cursor")
	}
	d, err := RemoteSyncAnswer(path, changed(), RemoteSyncRequest{Cursor: env.Cursor})
	if err != nil || d.Full || len(d.Sessions) != len(rows) {
		t.Fatalf("delta after the resync: full=%v rows=%d err=%v", d.Full, len(d.Sessions), err)
	}
}

// A page token whose after is above its base was never issued (pages end at
// a seq at most base). Taken as is it would end the resync at once, with a
// final cursor and no rows, so the client would hold nothing yet believe it
// is in sync. It must restart the full listing instead.
func TestRemoteSyncAnswer_PageTokenAfterAboveBaseRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), RemoteSyncJournalName)
	rows := remoteSyncTestRows(3)
	first, err := RemoteSyncAnswer(path, rows, RemoteSyncRequest{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if first.Next == "" {
		t.Fatal("first page must be paged")
	}
	// The journal has seq 3 after the first pass: base 1, after 3.
	bad := first.Epoch + ".1.3"
	env, err := RemoteSyncAnswer(path, rows, RemoteSyncRequest{Page: bad})
	if err != nil {
		t.Fatal(err)
	}
	if !env.Full || len(env.Sessions) != len(rows) || env.Cursor != formatRemoteSyncCursor(first.Epoch, 3) {
		t.Fatalf("bad token: full=%v rows=%d cursor=%q, want a restarted resync of all %d rows ending at seq 3", env.Full, len(env.Sessions), env.Cursor, len(rows))
	}
}
