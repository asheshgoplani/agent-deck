package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionRestartStoppedResumeAndFresh(t *testing.T) {
	for _, mode := range []string{"1", "0"} {
		t.Run("core="+mode, func(t *testing.T) {
			e := newDeliveryEnv(t)
			e.env = append(e.env, envCoreRegistry+"="+mode)
			f := e.startFake("restart-stopped", "idle", "")
			if f.claudeSID == "" {
				t.Fatal("fake did not start with a conversation ID")
			}
			showConversation := func() string {
				t.Helper()
				var shown struct {
					ClaudeID string `json:"claude_session_id"`
				}
				if err := json.Unmarshal([]byte(e.mustRun("session", "show", f.id, "--json")), &shown); err != nil {
					t.Fatal(err)
				}
				return shown.ClaudeID
			}

			out, stderr, code := e.run("", nil, "session", "restart", "--if-stopped", "--fresh", "--json", f.id)
			if code == 0 || !strings.Contains(out+stderr, "already running") {
				t.Fatalf("fresh restart must refuse a live pane: exit %d\n%s\n%s", code, out, stderr)
			}
			e.mustRun("session", "stop", f.id)
			resumed := e.mustRun("session", "restart", "--if-stopped", "--json", f.id)
			if got := showConversation(); got != f.claudeSID {
				t.Fatalf("resume used conversation %q, want %q\n%s", got, f.claudeSID, resumed)
			}
			e.mustRun("session", "stop", f.id)
			fresh := e.mustRun("session", "restart", "--if-stopped", "--fresh", "--json", f.id)
			if got := showConversation(); got == "" || got == f.claudeSID {
				transcript, _ := os.ReadFile(filepath.Join(f.project, ".fake", "transcript"))
				t.Fatalf("fresh restart used conversation %q, want a new ID; pane transcript %s\n%s", got, transcript, fresh)
			}
		})
	}
}

// Observe init_script before the fake Claude binary runs. A custom command
// supplies its own prelude, but a fresh fork drops its baked command.
func TestClaudeLaunchRunsInitOnce(t *testing.T) {
	for _, path := range []string{"custom", "fresh-fork"} {
		t.Run(path, func(t *testing.T) {
			e := newDeliveryEnv(t)
			bin := filepath.Join(e.root, "fakebin", "claude")
			var id string
			if path == "fresh-fork" {
				parent := e.startFake("parent", "idle", "")
				var child struct {
					ID string `json:"new_id"`
				}
				out := e.mustRun("session", "fork", "-t", "child", "--json", parent.id)
				if err := json.Unmarshal([]byte(out), &child); err != nil || child.ID == "" {
					t.Fatalf("fork: %v, %s", err, out)
				}
				id = child.ID
				e.mustRun("session", "stop", id)
			} else {
				project := t.TempDir()
				writeFile(t, filepath.Join(project, ".fake-phase"), "idle", 0o600)
				var added struct {
					ID string `json:"id"`
				}
				out := e.mustRun("add", "-t", "custom", "-c", bin, "--no-parent", "--json", project)
				if err := json.Unmarshal([]byte(out), &added); err != nil || added.ID == "" {
					t.Fatalf("add: %v, %s", err, out)
				}
				id = added.ID
			}

			marker := filepath.Join(e.root, "init-runs")
			cfg := filepath.Join(e.root, "config", "agent-deck", "config.toml")
			old, err := os.ReadFile(cfg)
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, cfg, string(old)+"\n[shell]\ninit_script = \"printf i >> '"+marker+"'\"\n", 0o600)
			writeFile(t, bin, strings.Replace(deliveryFakeClaude, "#!/bin/sh\n",
				"#!/bin/sh\nprintf c >> '"+marker+"'\n", 1), 0o700)
			if path == "fresh-fork" {
				e.mustRun("session", "restart", "--json", "--if-stopped", "--fresh", "--", id)
			} else {
				e.mustRun("session", "start", id, "--json")
			}
			var events []byte
			issue2530WaitFor(t, 15*time.Second, "Claude launch", func() bool {
				events, _ = os.ReadFile(marker)
				return strings.Contains(string(events), "c")
			})
			if string(events) != "ic" {
				t.Fatalf("got %q, want one init (i) before Claude (c)", events)
			}
			if path == "fresh-fork" {
				conversation := func() string {
					t.Helper()
					var row struct {
						ID string `json:"claude_session_id"`
					}
					out := e.mustRun("session", "show", id, "--json")
					if err := json.Unmarshal([]byte(out), &row); err != nil || row.ID == "" {
						t.Fatalf("no conversation after restart: %v", err)
					}
					return row.ID
				}
				fresh := conversation()
				e.mustRun("session", "stop", id)
				e.mustRun("session", "start", id, "--json")
				if got := conversation(); got != fresh {
					t.Errorf("start restored %q after a fresh restart to %q", got, fresh)
				}
			}
		})
	}
}

func TestFreshRestartRetiresExplicitClaudeSessionID(t *testing.T) {
	e := newDeliveryEnv(t)
	f := e.startFake("explicit-id", "idle", "")
	conversation := func() string {
		t.Helper()
		var row struct {
			ID string `json:"claude_session_id"`
		}
		out := e.mustRun("session", "show", f.id, "--json")
		if err := json.Unmarshal([]byte(out), &row); err != nil || row.ID == "" {
			t.Fatalf("no conversation: %v", err)
		}
		return row.ID
	}
	original := conversation()
	e.mustRun("session", "stop", f.id)
	e.mustRun("session", "set", f.id, "command", "claude --session-id "+original)
	e.mustRun("session", "start", f.id, "--json")
	if got := conversation(); got != original {
		t.Fatalf("explicit start used %q, want %q", got, original)
	}
	e.mustRun("session", "stop", f.id)
	e.mustRun("session", "restart", "--if-stopped", "--fresh", "--json", f.id)
	fresh := conversation()
	if fresh == original {
		t.Fatal("fresh restart kept the explicit ID")
	}
	e.mustRun("session", "stop", f.id)
	e.mustRun("session", "start", f.id, "--json")
	if got := conversation(); got != fresh {
		t.Fatalf("start used %q, want fresh ID %q (discarded %q)", got, fresh, original)
	}
}
