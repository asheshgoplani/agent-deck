package core

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3625: a queued Antigravity kickoff is typed by the send worker's
// `session send` child. Unguarded, that child waits out its readiness
// timeout at agy's workspace-trust menu and then settles the send as
// "outcome unknown" (never retried), so the kickoff was lost after all. The
// queued-start sink therefore queues an Antigravity kickoff guarded
// (--require-input-prompt): at a menu the child refuses with menu_open / "no
// keys typed", which the queue retries until the composer is up. Every other
// tool's queued message is queued exactly as before.
func TestIssue3625_QueuedAntigravityKickoffIsGuarded(t *testing.T) {
	t.Cleanup(SetSendWorkerSpawnForTest(func(string, string) error { return nil }))
	for _, tc := range []struct {
		tool  string
		guard bool
	}{
		{"antigravity", true},
		{"claude", false},
		{"codex", false},
		{"shell", false},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			dir := t.TempDir()
			inst := session.NewInstanceWithTool("issue3625-"+tc.tool, t.TempDir(), tc.tool)
			const kickoff = "line one\n$(id) `id`\n"
			if err := EnqueueQueuedStartMessage("_test", dir, inst, kickoff); err != nil {
				t.Fatal(err)
			}
			recs, err := sendqueue.List(sendqueue.Dir(dir), inst.ID)
			if err != nil || len(recs) != 1 {
				t.Fatalf("queued = %+v (err %v), want one", recs, err)
			}
			if recs[0].Message != kickoff {
				t.Fatalf("queued message = %q, want the exact kickoff %q", recs[0].Message, kickoff)
			}
			if recs[0].RequireInputPrompt != tc.guard {
				t.Fatalf("%s: RequireInputPrompt = %v, want %v", tc.tool, recs[0].RequireInputPrompt, tc.guard)
			}
		})
	}
}
