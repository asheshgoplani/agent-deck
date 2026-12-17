package session

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Issue #3639: a fork records the session it was forked from.

// The link survives a save and a reload through state.db, both load paths.
func TestIssue3639_ForkedFromPersistenceRoundTrip(t *testing.T) {
	s := newTestStorage(t)
	origin := &Instance{ID: "origin-3639", Title: "origin", ProjectPath: "/tmp/o", GroupPath: "g", Tool: "claude", Status: StatusIdle, CreatedAt: time.Now()}
	fork := &Instance{ID: "fork-3639", Title: "fork", ProjectPath: "/tmp/o", GroupPath: "g", Tool: "claude", Status: StatusIdle, CreatedAt: time.Now(), ForkedFrom: origin.ID}
	if err := s.SaveWithGroups([]*Instance{origin, fork}, nil); err != nil {
		t.Fatalf("save: %v", err)
	}

	lite, _, err := s.LoadLite()
	if err != nil {
		t.Fatalf("LoadLite: %v", err)
	}
	byID := map[string]*InstanceData{}
	for _, d := range lite {
		byID[d.ID] = d
	}
	if got := byID[fork.ID].ForkedFrom; got != origin.ID {
		t.Fatalf("LoadLite forked_from = %q, want %q", got, origin.ID)
	}
	if got := byID[origin.ID].ForkedFrom; got != "" {
		t.Fatalf("origin forked_from = %q, want empty", got)
	}

	loaded, err := s.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, inst := range loaded {
		want := ""
		if inst.ID == fork.ID {
			want = origin.ID
		}
		if inst.ForkedFrom != want {
			t.Fatalf("Load %s forked_from = %q, want %q", inst.ID, inst.ForkedFrom, want)
		}
	}

	// A save from a copy that never loaded the link (empty field) omits the
	// key, and the extras merge carries the stored value forward.
	stored := WriteForkedFromToToolData(json.RawMessage(`{}`), origin.ID)
	merged := statedb.MergeToolDataExtras(stored, WriteForkedFromToToolData(json.RawMessage(`{}`), ""))
	if got := ReadForkedFromFromToolData(merged); got != origin.ID {
		t.Fatalf("empty save dropped forked_from: got %q from %s", got, merged)
	}
}

// Rows written before #3639 (no key) and malformed blobs read as "".
func TestIssue3639_LegacyRowsReadEmpty(t *testing.T) {
	for name, blob := range map[string]string{
		"no tool_data": "",
		"legacy blob":  `{"claude_session_id":"abc","reports_to":"x"}`,
		"malformed":    `{"forked_from":`,
		"wrong type":   `{"forked_from": 5}`,
		"blank":        `{"forked_from": "  "}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := &statedb.InstanceRow{ID: "legacy", Title: "legacy", Tool: "claude"}
			if blob != "" {
				r.ToolData = json.RawMessage(blob)
			}
			if got := instanceDataFromRow(r).ForkedFrom; got != "" {
				t.Fatalf("forked_from = %q, want empty", got)
			}
		})
	}
	if got := ReadForkedFromFromToolData(json.RawMessage(`{"forked_from":" o-1 "}`)); got != "o-1" {
		t.Fatalf("ReadForkedFromFromToolData = %q, want o-1", got)
	}
}

// Every fork path records its source: the tool dispatcher the TUI, CLI and
// web use, with and without a parent, and the Claude creator itself.
func TestIssue3639_ForkSetsForkedFrom(t *testing.T) {
	newSource := func() *Instance {
		src := NewInstanceWithGroupAndTool("origin", t.TempDir(), "work", "claude")
		src.ClaudeSessionID = "11111111-2222-3333-4444-555555555555"
		src.ClaudeDetectedAt = time.Now()
		return src
	}

	src := newSource()
	forked, _, err := src.CreateForkedInstanceForTool("origin (fork)", "", nil)
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	if forked.ForkedFrom != src.ID {
		t.Fatalf("ForkedFrom = %q, want source id %q", forked.ForkedFrom, src.ID)
	}
	// Same level, not nested: the link is not a tree parent and the fork
	// keeps its source's group.
	if forked.ParentSessionID != "" || forked.GroupPath != src.GroupPath {
		t.Fatalf("fork placement changed: parent=%q group=%q", forked.ParentSessionID, forked.GroupPath)
	}

	src = newSource()
	nested, _, err := src.CreateForkedInstanceForToolUnder("nested fork", "", nil, ForkParent{SessionID: "tree-parent", ProjectPath: "/tmp/p"})
	if err != nil {
		t.Fatalf("fork under parent: %v", err)
	}
	if nested.ForkedFrom != src.ID || nested.ParentSessionID != "tree-parent" {
		t.Fatalf("nested fork: forked_from=%q parent=%q", nested.ForkedFrom, nested.ParentSessionID)
	}

	src = newSource()
	direct, _, err := src.CreateForkedInstanceWithOptions("direct", "", nil)
	if err != nil {
		t.Fatalf("direct fork: %v", err)
	}
	if direct.ForkedFrom != src.ID {
		t.Fatalf("direct ForkedFrom = %q, want %q", direct.ForkedFrom, src.ID)
	}

	// The non-Claude branch of the dispatcher records it too.
	// (A remote Pi session: its fork command checks the source on the host.)
	piSrc := NewInstanceWithGroupAndTool("pi origin", t.TempDir(), "work", "pi")
	piSrc.SSHHost = "build-host"
	piFork, _, err := piSrc.CreateForkedInstanceForTool("pi fork", "", nil)
	if err != nil {
		t.Fatalf("pi fork: %v", err)
	}
	if piFork.ForkedFrom != piSrc.ID {
		t.Fatalf("pi ForkedFrom = %q, want %q", piFork.ForkedFrom, piSrc.ID)
	}

	// The link is written to tool_data on save.
	row, err := instanceToRow(forked)
	if err != nil {
		t.Fatal(err)
	}
	if ReadForkedFromFromToolData(row.ToolData) != forked.ForkedFrom {
		t.Fatalf("tool_data lacks forked_from: %s", row.ToolData)
	}

	// A plain new session records no origin.
	if plain := NewInstance("plain", "/tmp/p"); plain.ForkedFrom != "" {
		t.Fatalf("new session ForkedFrom = %q", plain.ForkedFrom)
	}
}
