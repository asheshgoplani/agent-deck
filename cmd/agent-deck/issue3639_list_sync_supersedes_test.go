package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// #3639: a remote harness switch. The all-scope focus request hides the
// archived source (only --include-superseded returns it), so the TUI finds a
// fork's switched origin through the replacement row's supersedes, which
// `list --json --sync` must carry to session.RemoteSessionInfo.
func TestIssue3639_ListSyncReplacementCarriesSupersedes(t *testing.T) {
	f := newListSyncFixture(t)
	f.edit(t, "s1", func(r *statedb.InstanceRow) {
		r.ArchivedAt = time.Now()
		r.ToolData = json.RawMessage(`{"cross_harness_superseded_by":"s2"}`)
	})
	f.edit(t, "s2", func(r *statedb.InstanceRow) {
		r.ToolData = json.RawMessage(`{"cross_harness_supersedes":"s1"}`)
	})
	// Decoded as plain JSON: the wire must carry the key, whatever struct
	// a client decodes it into.
	rows := func(extra ...string) map[string]map[string]any {
		args := []string{"list", "--json", "--sync", "--scope", "all", "--focus", "s1,s2"}
		res := runListCapture(t, f.sb, f.env, append(args, extra...)...)
		var doc struct {
			Sessions []map[string]any `json:"sessions"`
		}
		if err := json.Unmarshal([]byte(res.stdout), &doc); err != nil {
			t.Fatalf("focus output %q: %v", res.stdout, err)
		}
		out := map[string]map[string]any{}
		for _, row := range doc.Sessions {
			id, _ := row["id"].(string)
			out[id] = row
		}
		return out
	}
	def := rows()
	if _, ok := def["s1"]; ok {
		t.Fatal("the default focus reply should hide the superseded source")
	}
	if got, _ := def["s2"]["supersedes"].(string); got != "s1" {
		t.Fatalf("replacement row supersedes = %q, want s1", got)
	}
	var info session.RemoteSessionInfo
	raw, _ := json.Marshal(def["s2"])
	if err := json.Unmarshal(raw, &info); err != nil || string(info.Supersedes) != "s1" {
		t.Fatalf("RemoteSessionInfo decode of the replacement row: %+v, %v", info, err)
	}
	if _, ok := rows("--include-superseded")["s1"]; !ok {
		t.Fatal("--include-superseded should return the superseded source")
	}
}
