package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
