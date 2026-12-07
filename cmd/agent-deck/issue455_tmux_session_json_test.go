package main

import (
	"encoding/json"
	"testing"
)

// Regression for #455: the JSON API did not expose a session's tmux session
// name. `list --json` had no tmux_session field at all and `session show
// --json` only included it while the pane was running, so scripts could not
// map a session to its tmux target. Both must report it for a stopped session
// too (both list paths: the core registry and the legacy
// handler), and agree on the value.
func TestRegression_Issue455_TmuxSessionInJSON(t *testing.T) {
	parallelSubprocessTest(t)
	home := t.TempDir()
	id := addProfileTestSession(t, home, "_test", "issue455-stopped")

	listTmux := func(t *testing.T, env []string) string {
		t.Helper()
		stdout, stderr, code := runAgentDeckEnv(t, home, "", env, "-p", "_test", "list", "--json")
		if code != 0 {
			t.Fatalf("list --json: %d %s %s", code, stdout, stderr)
		}
		var rows []map[string]any
		if err := json.Unmarshal([]byte(stdout), &rows); err != nil {
			t.Fatalf("list --json output: %v: %q", err, stdout)
		}
		for _, r := range rows {
			if r["id"] == id {
				name, _ := r["tmux_session"].(string)
				return name
			}
		}
		t.Fatalf("session %s not in list --json: %q", id, stdout)
		return ""
	}

	readers := []struct {
		name string
		get  func(t *testing.T) string
	}{
		{"issue455 list --json (core registry)", func(t *testing.T) string { return listTmux(t, nil) }},
		{"issue455 list --json (legacy, registry off)", func(t *testing.T) string {
			return listTmux(t, []string{"AGENT_DECK_CORE_REGISTRY=0"})
		}},
		{"issue455 session show --json", func(t *testing.T) string {
			stdout, stderr, code := runAgentDeck(t, home, "-p", "_test", "session", "show", id, "--json")
			if code != 0 {
				t.Fatalf("session show --json: %d %s %s", code, stdout, stderr)
			}
			var data map[string]any
			if err := json.Unmarshal([]byte(stdout), &data); err != nil {
				t.Fatalf("session show --json output: %v: %q", err, stdout)
			}
			name, _ := data["tmux_session"].(string)
			return name
		}},
	}
	seen := map[string]string{}
	for _, rd := range readers {
		t.Run(rd.name, func(t *testing.T) {
			name := rd.get(t)
			if name == "" {
				t.Fatalf("%s has no tmux_session for a stopped session", rd.name)
			}
			seen[rd.name] = name
		})
	}
	if len(seen) == len(readers) {
		var first string
		for _, v := range seen {
			if first == "" {
				first = v
			} else if v != first {
				t.Errorf("list and show disagree on tmux_session: %v", seen)
				break
			}
		}
	}
}
