package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Issue #3639: the cached status feed and the remote sync rows carry a
// fork's forked_from, absent for a session that is not a fork.

func TestIssue3639_ListCachedFeedForkedFrom(t *testing.T) {
	f := newCachedFeedFixture(t, []*statedb.InstanceRow{
		feedRow("origin", 1, "idle", false, `{}`),
		feedRow("fork", 2, "idle", false, `{"forked_from":"origin"}`),
	}, nil)
	out, err := f.run(t, "list", "--cached", "--json")
	if err != nil {
		t.Fatalf("list --cached: %v\n%s", err, out)
	}
	var doc struct {
		Sessions []map[string]any `json:"sessions"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("feed: %v\n%s", err, out)
	}
	byID := map[string]map[string]any{}
	for _, s := range doc.Sessions {
		byID[s["id"].(string)] = s
	}
	if got := byID["fork"]["forked_from"]; got != "origin" {
		t.Fatalf("fork forked_from = %v, want origin\n%s", got, out)
	}
	if _, has := byID["origin"]["forked_from"]; has {
		t.Fatalf("non-fork row has a forked_from key\n%s", out)
	}
}

func TestIssue3639_ListSyncRowForkedFrom(t *testing.T) {
	f := newListSyncFixture(t)
	f.edit(t, "s2", func(r *statedb.InstanceRow) { r.ToolData = json.RawMessage(`{"forked_from":"s1"}`) })
	res := runListCapture(t, f.sb, f.env, "list", "--json", "--sync")
	var env struct {
		Sessions []map[string]any `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(res.stdout)), &env); err != nil {
		t.Fatalf("sync reply: %v\n%s", err, res.stdout)
	}
	byID := map[string]map[string]any{}
	for _, s := range env.Sessions {
		byID[s["id"].(string)] = s
	}
	if byID["s2"] == nil {
		t.Fatalf("no s2 row in sync reply\n%s", res.stdout)
	}
	if got := byID["s2"]["forked_from"]; got != "s1" {
		t.Fatalf("sync row s2 forked_from = %v, want s1\n%s", got, res.stdout)
	}
	if _, has := byID["s1"]["forked_from"]; has {
		t.Fatalf("non-fork sync row has a forked_from key\n%s", res.stdout)
	}
}
