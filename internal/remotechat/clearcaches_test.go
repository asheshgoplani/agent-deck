package remotechat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func seedChat(t *testing.T, profileDir string, k Key) *Store {
	t.Helper()
	s, err := Open(profileDir, k)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(Page{Turns: []json.RawMessage{json.RawMessage(`{"id":"r1","kind":"assistant"}`)}, Cursor: "c1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveDraft("keep me"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add("still queued"); err != nil {
		t.Fatal(err)
	}
	return s
}

// ClearCaches drops the cached rows of one chat or of every chat on a
// remote, and keeps drafts and the outbox.
func TestClearCachesKeepsDraftsAndOutbox(t *testing.T) {
	profileDir := t.TempDir()
	a := seedChat(t, profileDir, Key{Remote: "dev", Profile: "default", Session: "s-a"})
	b := seedChat(t, profileDir, Key{Remote: "dev", Profile: "work", Session: "s-b"})
	other := seedChat(t, profileDir, Key{Remote: "prod", Profile: "default", Session: "s-a"})

	n, err := ClearCaches(profileDir, "dev", "s-a")
	if err != nil || n != 1 {
		t.Fatalf("ClearCaches(dev, s-a) = %d, %v; want 1", n, err)
	}
	if rows, _, _ := a.Rows(); len(rows) != 0 {
		t.Fatalf("s-a still has %d rows", len(rows))
	}
	if rows, _, _ := b.Rows(); len(rows) != 1 {
		t.Fatal("s-b was cleared by a clear of s-a")
	}
	n, err = ClearCaches(profileDir, "dev", "")
	if err != nil || n != 1 { // s-a has nothing cached any more
		t.Fatalf("ClearCaches(dev) = %d, %v; want 1", n, err)
	}
	if rows, _, _ := b.Rows(); len(rows) != 0 {
		t.Fatal("s-b kept its rows")
	}
	if rows, _, _ := other.Rows(); len(rows) != 1 {
		t.Fatal("another remote's chat was cleared")
	}
	for _, s := range []*Store{a, b} {
		if d, _ := s.Draft(); d != "keep me" {
			t.Fatalf("draft = %q", d)
		}
		if in, _ := s.List(); len(in) != 1 {
			t.Fatalf("outbox = %+v", in)
		}
	}
	if n, err := ClearCaches(profileDir, "nowhere", ""); err != nil || n != 0 {
		t.Fatalf("unknown remote = %d, %v", n, err)
	}
	if _, err := ClearCaches(profileDir, "../x", ""); err == nil {
		t.Fatal("a path as remote name was accepted")
	}
}

// A symlink planted among the chats is not followed.
func TestClearCachesSkipsSymlinks(t *testing.T) {
	profileDir := t.TempDir()
	seedChat(t, profileDir, Key{Remote: "dev", Profile: "default", Session: "s-a"})
	outside := seedChat(t, t.TempDir(), Key{Remote: "dev", Profile: "default", Session: "s-x"})
	if err := os.Symlink(outside.Dir(), filepath.Join(profileDir, DirName, "dev", "default", "s-x")); err != nil {
		t.Fatal(err)
	}
	n, err := ClearCaches(profileDir, "dev", "")
	if err == nil && n != 1 {
		t.Fatalf("cleared %d chats, want 1", n)
	}
	if rows, _, _ := outside.Rows(); len(rows) != 1 {
		t.Fatal("the symlinked chat outside the profile was cleared")
	}
}

// One chat that cannot be opened does not stop the others from being
// cleared; the error names it.
func TestClearCachesContinuesPastABrokenChat(t *testing.T) {
	profileDir := t.TempDir()
	a := seedChat(t, profileDir, Key{Remote: "dev", Profile: "default", Session: "s-a"})
	b := seedChat(t, profileDir, Key{Remote: "dev", Profile: "default", Session: "s-b"})
	outbox := filepath.Join(a.Dir(), "outbox")
	if err := os.Rename(outbox, outbox+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outbox, nil, 0o600); err != nil { // s-a no longer opens
		t.Fatal(err)
	}
	n, err := ClearCaches(profileDir, "dev", "")
	if err == nil || !strings.Contains(err.Error(), "s-a") {
		t.Fatalf("err = %v, want one naming s-a", err)
	}
	if n != 1 {
		t.Fatalf("cleared %d, want 1", n)
	}
	if rows, _, _ := b.Rows(); len(rows) != 0 {
		t.Fatal("s-b, after the broken chat, was not cleared")
	}
}

// Only chats that had a cache are counted.
func TestClearCachesCountsCachesDropped(t *testing.T) {
	profileDir := t.TempDir()
	seedChat(t, profileDir, Key{Remote: "dev", Profile: "default", Session: "s-a"})
	if n, err := ClearCaches(profileDir, "dev", ""); err != nil || n != 1 {
		t.Fatalf("first clear = %d, %v", n, err)
	}
	if n, err := ClearCaches(profileDir, "dev", ""); err != nil || n != 0 {
		t.Fatalf("second clear = %d, %v; want 0 (nothing was cached)", n, err)
	}
}

// A page that continues a cursor is refused once the cache was cleared
// under it, instead of rebuilding the cache from the changes alone.
func TestApplyRefusesContinuationOfAClearedCache(t *testing.T) {
	s, _ := openTest(t)
	if err := s.Apply(Page{Turns: []json.RawMessage{json.RawMessage(`{"id":"r1","kind":"user"}`)}, Cursor: "c1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearCache(); err != nil {
		t.Fatal(err)
	}
	err := s.Apply(Page{Turns: []json.RawMessage{json.RawMessage(`{"id":"r2","kind":"user"}`)}, Cursor: "c2", After: "c1"})
	if err == nil {
		rows, c, _ := s.Rows()
		t.Fatalf("a continuation of a cleared cache was applied: %d rows, cursor %q", len(rows), c)
	}
}
