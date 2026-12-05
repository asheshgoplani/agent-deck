package session

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// TestApplyObservedStatus_ReconcilesAcknowledgmentWhenUnchanged verifies that
// ApplyObservedStatus reconciles tmux acknowledgment even when the persisted
// status matches the in-memory status (issue #3420 round 3 MINOR).
func TestApplyObservedStatus_ReconcilesAcknowledgmentWhenUnchanged(t *testing.T) {
	t.Run("unchanged_idle_acknowledges_drifted_tmux_session", func(t *testing.T) {
		inst := NewInstanceWithTool("idle-drift", "/tmp", "claude")
		inst.Status = StatusIdle
		inst.tmuxSession = tmux.ReconnectSessionLazy("agentdeck_idle_drift", "idle-drift", "/tmp", "claude", "waiting")
		if inst.tmuxSession.IsAcknowledged() {
			t.Fatalf("precondition: expected unacknowledged tmux session")
		}

		changed := inst.ApplyObservedStatus(StatusIdle)
		if !changed {
			t.Fatalf("ApplyObservedStatus(StatusIdle) returned false, want true when acknowledgment reconciled")
		}
		if !inst.tmuxSession.IsAcknowledged() {
			t.Fatalf("expected tmux session to be acknowledged after unchanged StatusIdle observation")
		}

		// Second call once consistent is a no-op.
		if inst.ApplyObservedStatus(StatusIdle) {
			t.Fatalf("ApplyObservedStatus(StatusIdle) returned true when status and acknowledgment already matched")
		}
	})

	for _, st := range []Status{StatusRunning, StatusStarting, StatusWaiting} {
		st := st
		t.Run("unchanged_"+string(st)+"_clears_drifted_acknowledgment", func(t *testing.T) {
			inst := NewInstanceWithTool("active-drift", "/tmp", "claude")
			inst.Status = st
			inst.tmuxSession = tmux.ReconnectSessionLazy("agentdeck_active_drift", "active-drift", "/tmp", "claude", "idle")
			if !inst.tmuxSession.IsAcknowledged() {
				t.Fatalf("precondition: expected acknowledged tmux session")
			}

			changed := inst.ApplyObservedStatus(st)
			if !changed {
				t.Fatalf("ApplyObservedStatus(%s) returned false, want true when acknowledgment reconciled", st)
			}
			if inst.tmuxSession.IsAcknowledged() {
				t.Fatalf("expected tmux session acknowledgment cleared after unchanged %s observation", st)
			}

			// Second call once consistent is a no-op.
			if inst.ApplyObservedStatus(st) {
				t.Fatalf("ApplyObservedStatus(%s) returned true when status and acknowledgment already matched", st)
			}
		})
	}
}
