package sessionstatus

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3603: Derive maps a clean-exit hook to stopped only with a liveness
// verdict that says the pane is gone; without one, or with a live pane, the
// prior status stands. A /clear or /resume SessionEnd never hides an error.
func TestDerive_Issue3603ExitedAndConversationSwitch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	now := time.Now()
	exited := &session.HookStatus{Status: session.HookStatusExited, Event: "SessionEnd", UpdatedAt: now, ReceivedAt: now}
	clear := &session.HookStatus{Status: "waiting", Event: "SessionEnd", UpdatedAt: now}
	gone := func() bool { return true }
	alive := func() bool { return false }
	for _, tc := range []struct {
		name     string
		prior    session.Status
		hook     *session.HookStatus
		paneGone func() bool
		want     session.Status
	}{
		{"exited, pane gone", session.StatusRunning, exited, gone, session.StatusStopped},
		{"exited, error before the record, pane gone", session.StatusError, exited, gone, session.StatusStopped},
		{"exited, pane alive", session.StatusWaiting, exited, alive, session.StatusWaiting},
		{"exited, no liveness verdict", session.StatusRunning, exited, nil, session.StatusRunning},
		{"clear after an error", session.StatusError, clear, gone, session.StatusError},
		{"clear on a live pane", session.StatusRunning, clear, alive, session.StatusWaiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Derive(Input{Tool: "claude", PriorStatus: tc.prior, Hook: tc.hook, Now: now,
				AllowStaleWaiting: true, InstanceID: "issue3603-derive", PaneGone: tc.paneGone})
			if got.Status != tc.want {
				t.Fatalf("Derive = %q, want %q", got.Status, tc.want)
			}
		})
	}
}
