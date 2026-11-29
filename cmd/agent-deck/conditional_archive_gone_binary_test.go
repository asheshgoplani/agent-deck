package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/tests/eval/harness"
)

// Issue #3135 end to end: the parent reads the worker's content_version with
// `session output --json`, the worker's pane disappears, and the parent's
// usual conditional archive archives it, while a live worker and a worker
// whose tmux probe is indeterminate are refused. Nothing is killed or
// deleted: the transcript stays on disk.
func TestConditionalArchiveBinaryArchivesGoneWorker(t *testing.T) {
	sb := harness.NewSandbox(t)
	const id, thread = "gone-worker", "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	profile := filepath.Join(sb.Home, ".agent-deck", "profiles", "default")
	if err := os.MkdirAll(profile, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := statedb.Open(filepath.Join(profile, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveInstance(&statedb.InstanceRow{
		ID: id, Title: id, ParentSessionID: "parent", GroupPath: "group",
		ProjectPath: sb.Home, Tool: "codex", Command: "codex", Status: "error",
		TmuxSession: "agentdeck_gone_fixture", CreatedAt: time.Now().Add(-time.Hour),
		ToolData: json.RawMessage(`{"codex_session_id":"` + thread + `"}`),
	}); err != nil {
		t.Fatal(err)
	}
	codexHome := filepath.Join(sb.Home, ".codex")
	transcript := filepath.Join(codexHome, "sessions", "2026", "11", "29", "rollout-fixture-"+thread+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0700); err != nil {
		t.Fatal(err)
	}
	complete := `{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn","last_agent_message":"===AGENTDECK_DONE=== status=ok summary=fixture"}}` + "\n"
	if err := os.WriteFile(transcript, []byte(complete), 0600); err != nil {
		t.Fatal(err)
	}
	// $HOME/tmux-mode picks what has-session answers: gone (proven absent),
	// alive, or odd (a failure that proves nothing).
	shim := `#!/bin/sh
printf '%s\n' "$*" >> "$HOME/gone-tmux-calls"
mode=$(cat "$HOME/tmux-mode" 2>/dev/null)
while [ "$#" -gt 0 ]; do
 case "$1" in
  has-session)
   case "$mode" in
    alive) exit 0;;
    odd) printf 'lost server\n' >&2; exit 1;;
    *) printf "can't find session: agentdeck_gone_fixture\n" >&2; exit 1;;
   esac;;
  kill-session) exit 0;;
  list-sessions) [ "$mode" = alive ] && printf 'agentdeck_gone_fixture\n'; exit 0;;
  list-panes) printf '0\n'; exit 0;;
  capture-pane) printf 'Ask Codex to do anything\n'; exit 0;;
  display-message) printf '0\n'; exit 0;;
 esac
 shift
done
exit 0
`
	if err := os.WriteFile(filepath.Join(sb.ShimDir, "tmux"), []byte(shim), 0700); err != nil {
		t.Fatal(err)
	}
	setMode := func(mode string) {
		if err := os.WriteFile(filepath.Join(sb.Home, "tmux-mode"), []byte(mode), 0600); err != nil {
			t.Fatal(err)
		}
	}
	env := append(sb.Env(), "CODEX_HOME="+codexHome)
	run := func(args ...string) ([]byte, error) {
		t.Helper()
		command := exec.Command(sb.BinPath, args...)
		command.Env = env
		return command.CombinedOutput()
	}
	version := func(body string) string {
		t.Helper()
		if err := os.WriteFile(transcript, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		output, err := run("session", "output", "--json", id)
		if err != nil {
			t.Fatalf("read fixture: %v %s", err, output)
		}
		var response struct {
			Version string `json:"content_version"`
		}
		if err := json.Unmarshal(output, &response); err != nil || response.Version == "" {
			t.Fatalf("fixture version unavailable: %s", output)
		}
		return response.Version
	}
	archive := func(parent, version, want string) {
		t.Helper()
		output, err := run("session", "archive", "--json", "--expected-parent", parent,
			"--expected-content-version", version, id)
		stored, loadErr := db.LoadInstanceByID(id)
		if loadErr != nil || stored == nil {
			t.Fatalf("row lost: %v", loadErr)
		}
		if want == "" {
			if err == nil || !stored.ArchivedAt.IsZero() {
				t.Fatalf("unsafe archive accepted (parent %s): %s", parent, output)
			}
			return
		}
		var result struct {
			Archived bool   `json:"archived"`
			Outcome  string `json:"outcome"`
		}
		if err != nil || json.Unmarshal(output, &result) != nil || !result.Archived || result.Outcome != want {
			t.Fatalf("gone worker archive: want outcome %q, got %v %s", want, err, output)
		}
		if stored.ArchivedAt.IsZero() || stored.Status != "stopped" {
			t.Fatalf("archive not persisted: %+v", stored)
		}
	}
	// The worker died mid-turn: a new turn started and never completed, so
	// the waiting fence alone can never archive it.
	midTurn := version(complete + `{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn2"}}` + "\n")
	for _, mode := range []string{"alive", "odd"} {
		setMode(mode)
		archive("parent", midTurn, "")
	}
	setMode("gone")
	archive("wrong", midTurn, "")
	archive("parent", "stale", "")
	archive("parent", midTurn, "gone_unfinished")

	// Archive is reversible; a gone worker whose last turn completed reports
	// plain "gone".
	if output, err := run("session", "unarchive", id); err != nil {
		t.Fatalf("unarchive: %v %s", err, output)
	}
	archive("parent", version(complete), "gone")
	if _, err := os.Stat(transcript); err != nil {
		t.Fatalf("transcript must never be deleted: %v", err)
	}
	calls, err := os.ReadFile(filepath.Join(sb.Home, "gone-tmux-calls"))
	if err != nil || strings.Contains(string(calls), "kill-session") {
		t.Fatalf("gone archive must not kill anything: %s %v", calls, err)
	}
}
