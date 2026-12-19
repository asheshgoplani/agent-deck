package main

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// #3639 rework 9: the fork-origin lookup (`--focus ... --include-superseded`)
// returns the superseded source with its superseded_by, and is answered
// without the journal, so the next cursor reply does not report the source
// removed.
func TestIssue3639_ListSyncLookupIncludesSupersededWithoutJournal(t *testing.T) {
	f := newListSyncFixture(t)
	f.edit(t, "s1", func(r *statedb.InstanceRow) {
		r.ArchivedAt = time.Now()
		r.ToolData = json.RawMessage(`{"cross_harness_superseded_by":"s2"}`)
	})
	f.edit(t, "s2", func(r *statedb.InstanceRow) {
		r.ToolData = json.RawMessage(`{"cross_harness_supersedes":"s1"}`)
	})
	full := f.sync(t, "--scope", "all")
	before, err := os.ReadFile(f.journal())
	if err != nil {
		t.Fatalf("journal after a full pass: %v", err)
	}

	lookup := f.sync(t, "--scope", "all", "--focus", "s1", "--include-superseded")
	found := false
	for _, row := range lookup.Sessions {
		if row.ID == "s1" {
			found = true
			if string(row.SupersededBy) != "s2" {
				t.Fatalf("lookup row s1 superseded_by = %q, want s2", row.SupersededBy)
			}
		}
	}
	if !found {
		t.Fatalf("lookup did not return the superseded source: %+v", lookup.Sessions)
	}
	after, err := os.ReadFile(f.journal())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("the lookup changed the sync journal")
	}
	delta := f.sync(t, "--scope", "all", "--cursor", full.Cursor)
	if slices.Contains(delta.Removed, "s1") {
		t.Fatalf("the next delta reports the looked-up source removed: %+v", delta.Removed)
	}
}
