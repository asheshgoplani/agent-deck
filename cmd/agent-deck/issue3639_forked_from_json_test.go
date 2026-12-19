package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Issue #3639: `list --json` and `session show --json` expose forked_from,
// the id of the session a fork was forked from, read from a stored row the
// way a fresh CLI process reads it. A row written before #3639 (no key)
// reports no origin.
func TestIssue3639_ForkedFromInListAndShowJSON(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath, err := session.GetDBPathForProfile("ch_support_test")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := statedb.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	const originID, forkID = "origin-3639", "fork-3639"
	for _, row := range []*statedb.InstanceRow{
		{ID: originID, Title: "experiment base", ToolData: json.RawMessage(`{}`)},
		{ID: forkID, Title: "experiment base (fork)", ToolData: json.RawMessage(`{"forked_from":"` + originID + `"}`)},
	} {
		row.ProjectPath, row.GroupPath, row.Tool = project, "lab", "shell"
		row.Status, row.CreatedAt = string(session.StatusStopped), time.Now().Add(-time.Hour)
		if err := db.SaveInstance(row); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()

	stdout, stderr, code := runAgentDeck(t, home, "list", "--json")
	if code != 0 {
		t.Fatalf("list --json: exit %d\n%s\n%s", code, stdout, stderr)
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(stdout), &rows); err != nil {
		t.Fatalf("list --json output: %v\n%s", err, stdout)
	}
	listed := map[string]map[string]any{}
	for _, r := range rows {
		id, _ := r["id"].(string)
		listed[id] = r
	}
	if got := listed[forkID]["forked_from"]; got != originID {
		t.Fatalf("list --json fork forked_from = %v, want %q\n%s", got, originID, stdout)
	}
	if got, ok := listed[originID]["forked_from"]; ok {
		t.Fatalf("list --json origin forked_from = %v, want absent", got)
	}

	show := func(id string) map[string]any {
		t.Helper()
		stdout, stderr, code := runAgentDeck(t, home, "session", "show", id, "--json")
		if code != 0 {
			t.Fatalf("session show %s: exit %d\n%s\n%s", id, code, stdout, stderr)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(stdout), &m); err != nil {
			t.Fatalf("session show output: %v\n%s", err, stdout)
		}
		return m
	}
	if got := show(forkID)["forked_from"]; got != originID {
		t.Fatalf("session show --json fork forked_from = %v, want %q", got, originID)
	}
	// Always present on show (empty when not a fork), like parent_session_id.
	if got, ok := show(originID)["forked_from"]; !ok || got != "" {
		t.Fatalf("session show --json origin forked_from = %v (present %v), want \"\"", got, ok)
	}
}
