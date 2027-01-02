package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestSessionSendCodexInputLimitRefusedBeforeDelivery(t *testing.T) {
	cliInboxTestHome(t)
	home := os.Getenv("HOME")
	storage, err := session.NewStorageWithProfile(cliTestProfile)
	if err != nil {
		t.Fatal(err)
	}
	inst := session.NewInstance("oversized-codex", t.TempDir())
	inst.Tool = "codex"
	instances := []*session.Instance{inst}
	if err := storage.SaveWithGroups(instances, session.NewGroupTreeWithGroups(instances, nil)); err != nil {
		t.Fatal(err)
	}
	const limit = 1 << 20
	for _, mode := range []struct {
		name  string
		flags []string
		body  string
	}{
		{"direct", []string{"--wait"}, strings.Repeat("x", limit+1)},
		{"async JSON", nil, strings.Repeat("x", limit+1)},
		{"explicit queue", []string{"--queue"}, strings.Repeat("x", limit+1)},
		{"queue worker with envelope", []string{"--queue-worker"}, session.SendEnvelope("sender-123") + "\n" + strings.Repeat("x", limit)},
	} {
		t.Run(mode.name, func(t *testing.T) {
			args := append([]string{"session", "send", "--json", "--no-tag"}, mode.flags...)
			// The reporter used --message-file; exercise that real input
			// path without a shell or the OS command-line size limit.
			file := filepath.Join(t.TempDir(), "message.txt")
			if err := os.WriteFile(file, []byte(mode.body), 0o600); err != nil {
				t.Fatal(err)
			}
			args = append(args, "--message-file", file, inst.ID)
			// The delivery hook calls os.Exit on refusal. Isolate it from the test runner.
			out, stderr, code := runAgentDeckStdin(t, home, "", args...)
			var result map[string]interface{}
			if err := json.Unmarshal([]byte(out), &result); err != nil {
				t.Fatalf("decode output: %v (exit %d, stdout %q, stderr %q)", err, code, out, stderr)
			}
			if code != 1 || result["delivery"] != "line_too_long" || result["submitted"] != false ||
				result["untyped"] != true || result["final"] != true || result["success"] != false {
				t.Fatalf("want final, untyped input-length refusal; exit %d: %s", code, out)
			}
			if result["confirmation"] != "failed" || result["code"] != ErrCodeDeliveryFailed {
				t.Fatalf("want confirmed delivery failure: %s", out)
			}
			if outcome, _ := classifyChild(result, code); outcome != childRefused {
				t.Fatalf("queue worker must settle this refusal instead of retrying: %s", out)
			}
			if _, ok := result["send_id"]; ok {
				t.Fatalf("oversized message must not be queued: %s", out)
			}
		})
	}
}
