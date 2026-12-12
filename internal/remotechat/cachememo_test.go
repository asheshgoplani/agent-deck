package remotechat

import (
	"encoding/json"
	"testing"
)

// The Chat view re-reads the cache after every engine change; an unchanged
// file is not decoded again (#3404 stage 4 review).
func TestCacheIsNotDecodedAgainWhenUnchanged(t *testing.T) {
	s, _ := openTest(t)
	if err := s.Apply(Page{Turns: []json.RawMessage{json.RawMessage(`{"id":"u1","kind":"user"}`)}, Cursor: "c1"}); err != nil {
		t.Fatal(err)
	}
	n0 := cacheDecodes.Load()
	for i := 0; i < 3; i++ {
		if rows, c, _, err := s.Cache(); err != nil || len(rows) != 1 || c != "c1" {
			t.Fatalf("Cache = %d rows, %q, %v", len(rows), c, err)
		}
	}
	if n := cacheDecodes.Load() - n0; n != 1 {
		t.Fatalf("three reads of an unchanged cache decoded it %d times, want 1", n)
	}
	if err := s.Apply(Page{Turns: []json.RawMessage{json.RawMessage(`{"id":"u2","kind":"user"}`)}, Cursor: "c2"}); err != nil {
		t.Fatal(err)
	}
	if rows, c, _, _ := s.Cache(); len(rows) != 2 || c != "c2" {
		t.Fatalf("after a write: %d rows, %q", len(rows), c)
	}
}
