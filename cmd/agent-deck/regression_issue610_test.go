package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/tests/eval/harness"
)

// issue610Fixture stores one Claude session in a sandbox profile and puts a
// fake tmux on PATH. The pane's visible content is an idle composer (no busy
// line to read), so the only running signals are the ones agent-deck has to
// warm or load before its status pass: the pane title from the `list-panes -a`
// pane-info cache, and the hook status file on disk.
func issue610Fixture(t *testing.T, paneTitle, hookStatus string, hookAge time.Duration) (sb *harness.Sandbox, env []string, id string) {
	t.Helper()
	sb = harness.NewSandbox(t)
	profileDir := filepath.Join(sb.Home, ".agent-deck", "profiles", "default")
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := statedb.Open(filepath.Join(profileDir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	id = "issue610-claude"
	name := "agentdeck_" + id
	if err := db.SaveInstances([]*statedb.InstanceRow{{
		ID: id, Title: id, ProjectPath: sb.Home, GroupPath: "my-sessions",
		Tool: "claude", Command: "claude", Status: "waiting", TmuxSession: name,
		CreatedAt: time.Now().Add(-time.Hour), ToolData: json.RawMessage(`{}`),
	}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"names":   name + "\n",
		"windows": fmt.Sprintf("%s|1|0|claude\n", name),
		"panes":   fmt.Sprintf("%s|claude|0|0|0|%s\n", name, paneTitle),
	}
	for f, data := range files {
		if err := os.WriteFile(filepath.Join(sb.Home, f), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if hookStatus != "" {
		hooksDir := filepath.Join(sb.Home, ".agent-deck", "hooks")
		if err := os.MkdirAll(hooksDir, 0o755); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"status":%q,"session_id":"sess-610","event":"UserPromptSubmit","ts":%d}`,
			hookStatus, time.Now().Add(-hookAge).Unix())
		if err := os.WriteFile(filepath.Join(hooksDir, id+".json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Anything not answered from the files above reads as an idle pane with
	// an empty title, which is what a cold per-session probe would see.
	shim := `#!/bin/sh
while [ "$#" -gt 0 ]; do
 case "$1" in
  list-windows) cat "$HOME/windows"; exit 0;;
  list-sessions) cat "$HOME/names"; exit 0;;
  list-panes) case "$*" in *'pane_pid'*) printf '0\n';; *'-a'*) cat "$HOME/panes";; *) printf '0\n';; esac; exit 0;;
  show-environment) exit 1;;
  capture-pane) printf '\n\n> \n'; exit 0;;
  has-session) exit 0;;
  display-message) case "$*" in *window_activity*) printf '1\n';; *) printf '0\n';; esac; exit 0;;
 esac
 shift
done
exit 0
`
	if err := os.WriteFile(filepath.Join(sb.ShimDir, "tmux"), []byte(shim), 0o700); err != nil {
		t.Fatal(err)
	}
	return sb, perfEnv(sb), id
}

func runIssue610CLI(t *testing.T, sb *harness.Sandbox, env []string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, sb.BinPath, args...)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("agent-deck %v: %v\n%s", args, err, out)
	}
	return out
}

// Regression for #610: `list --json`, `status --json`, `session show --json`
// and `group list --json` reported a working Claude session as waiting/idle
// while the TUI and /api/menu said running. The CLI is a fresh process: unless
// it warms the tmux pane-info cache (pane title with Claude's braille spinner)
// and cold-loads the hook status file before its status pass, neither running
// signal reaches UpdateStatus. Every CLI status surface must report running.
func TestRegression_Issue610_CLIStatusSurfacesReportRunning(t *testing.T) {
	cases := []struct {
		name       string
		paneTitle  string
		hookStatus string
		hookAge    time.Duration
	}{
		// Long tool call: hook is past its fast-path window, only the
		// spinner title in the pane-info cache says running.
		{"spinner_title_stale_hook", "⠋ Working on refactor", "running", 3 * time.Minute},
		{"spinner_title_no_hook", "⠴ Running tool", "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sb, env, id := issue610Fixture(t, tc.paneTitle, tc.hookStatus, tc.hookAge)

			t.Run("list", func(t *testing.T) {
				var rows []struct {
					ID     string `json:"id"`
					Status string `json:"status"`
				}
				out := runIssue610CLI(t, sb, env, "list", "--json")
				if err := json.Unmarshal(out, &rows); err != nil || len(rows) != 1 {
					t.Fatalf("list --json: %v\n%s", err, out)
				}
				if rows[0].Status != "running" {
					t.Errorf("list --json status=%q, want running", rows[0].Status)
				}
			})
			t.Run("status", func(t *testing.T) {
				var resp struct {
					Running int `json:"running"`
					Total   int `json:"total"`
				}
				out := runIssue610CLI(t, sb, env, "status", "--json")
				if err := json.Unmarshal(out, &resp); err != nil {
					t.Fatalf("status --json: %v\n%s", err, out)
				}
				if resp.Total != 1 || resp.Running != 1 {
					t.Errorf("status --json running=%d total=%d, want 1/1\n%s", resp.Running, resp.Total, out)
				}
			})
			t.Run("session_show", func(t *testing.T) {
				var resp struct {
					Status string `json:"status"`
				}
				out := runIssue610CLI(t, sb, env, "session", "show", id, "--json")
				if err := json.Unmarshal(out, &resp); err != nil {
					t.Fatalf("session show --json: %v\n%s", err, out)
				}
				if resp.Status != "running" {
					t.Errorf("session show --json status=%q, want running\n%s", resp.Status, out)
				}
			})
			t.Run("group_list", func(t *testing.T) {
				var resp struct {
					Groups []struct {
						Path   string `json:"path"`
						Status *struct {
							Running int `json:"running"`
						} `json:"status"`
					} `json:"groups"`
				}
				out := runIssue610CLI(t, sb, env, "group", "list", "--json")
				if err := json.Unmarshal(out, &resp); err != nil {
					t.Fatalf("group list --json: %v\n%s", err, out)
				}
				running := 0
				for _, g := range resp.Groups {
					if g.Status != nil {
						running += g.Status.Running
					}
				}
				if running != 1 {
					t.Errorf("group list --json running=%d, want 1\n%s", running, out)
				}
			})
		})
	}
}
