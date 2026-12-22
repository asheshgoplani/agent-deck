package main

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func TestSessionStartAfterCleanExitOrClearKeepsSeenTurn(t *testing.T) {
	t.Run("seen_turn_then_clean_exit_then_session_start", func(t *testing.T) {
		preToolHookHome(t)
		notABackgroundWorker(t)
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		id := "ack-after-exit-quit"
		t.Setenv("AGENTDECK_INSTANCE_ID", id)
		t.Setenv(session.LaunchTokenEnv, session.IssueLaunchTokenForTest(id))

		// 1. Completed turn (Stop at T1).
		runHookHandlerWith(t, `{"hook_event_name":"Stop","session_id":"s-1"}`)
		stopRec := readIssue3603Record(t, id)
		time.Sleep(5 * time.Millisecond)

		// 2. User visits and acknowledges the session at T2 (> T1).
		visit := time.Now()
		time.Sleep(5 * time.Millisecond)

		// 3. User cleanly exits (/exit -> prompt_input_exit at T3 > T2).
		runHookHandlerWith(t, `{"hook_event_name":"SessionEnd","session_id":"s-1","reason":"prompt_input_exit"}`)
		endRec := readIssue3603Record(t, id)
		if endRec.Status != "waiting" || endRec.ExitDisposition != session.HookExitDispositionExited {
			t.Fatalf("setup: expected legacy waiting+exited record, got %+v", endRec)
		}
		time.Sleep(5 * time.Millisecond)

		// 4. Session is restarted/started again (SessionStart at T4).
		t.Setenv(session.LaunchTokenEnv, session.IssueLaunchTokenForTest(id))
		runHookHandlerWith(t, `{"hook_event_name":"SessionStart","session_id":"s-2"}`)

		hs := session.ReadHookStatusFile(id)
		if hs == nil {
			t.Fatal("expected SessionStart hook status")
		}
		t.Logf("stop.ReceivedAtNS=%d visit=%d end.ReceivedAtNS=%d start.PriorWaitingAt=%d",
			stopRec.ReceivedAtNS, visit.UnixNano(), endRec.ReceivedAtNS, hs.PriorWaitingAt.UnixNano())

		// Verify live Instance.UpdateHookStatus behavior.
		inst := session.NewInstanceWithTool("ack-after-exit", t.TempDir(), "claude")
		inst.ID = id
		ts := tmux.NewSession(inst.Title, inst.ProjectPath)
		inst.SetTmuxSessionForTest(ts)
		if !inst.AcknowledgeVisitAt(visit) {
			t.Fatal("setup: AcknowledgeVisitAt failed")
		}
		inst.UpdateHookStatus(hs)

		if hs.PriorWaitingAt.UnixNano() == endRec.ReceivedAtNS {
			t.Errorf("SessionStart stamped prior_waiting_ns=%d equal to clean-exit SessionEnd received_at_ns=%d",
				hs.PriorWaitingAt.UnixNano(), endRec.ReceivedAtNS)
		}
		if session.HookTurnUnseen(hs, visit, true) {
			t.Errorf("HookTurnUnseen=true for SessionStart after clean /exit (PriorWaitingAt=%v > visit=%v)",
				hs.PriorWaitingAt, visit)
		}
		if !ts.IsAcknowledged() {
			t.Errorf("UpdateHookStatus(SessionStart) cleared acknowledgment after clean /exit")
		}
	})

	t.Run("fresh_session_no_turn_then_clean_exit_then_session_start", func(t *testing.T) {
		preToolHookHome(t)
		notABackgroundWorker(t)
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		id := "ack-after-exit-fresh-quit"
		t.Setenv("AGENTDECK_INSTANCE_ID", id)
		t.Setenv(session.LaunchTokenEnv, session.IssueLaunchTokenForTest(id))

		// No Stop/turn ever happened: SessionStart -> /exit -> SessionStart.
		runHookHandlerWith(t, `{"hook_event_name":"SessionStart","session_id":"s-1"}`)
		time.Sleep(5 * time.Millisecond)
		runHookHandlerWith(t, `{"hook_event_name":"SessionEnd","session_id":"s-1","reason":"prompt_input_exit"}`)
		endRec := readIssue3603Record(t, id)
		time.Sleep(5 * time.Millisecond)
		runHookHandlerWith(t, `{"hook_event_name":"SessionStart","session_id":"s-2"}`)

		hs := session.ReadHookStatusFile(id)
		if hs == nil {
			t.Fatal("expected SessionStart hook status")
		}
		if !hs.PriorWaitingAt.IsZero() {
			t.Errorf("SessionStart after clean /exit with no prior turn invented PriorWaitingAt=%v (end.ReceivedAtNS=%d)",
				hs.PriorWaitingAt.UnixNano(), endRec.ReceivedAtNS)
		}
	})

	t.Run("seen_turn_then_clear_conversation_switch", func(t *testing.T) {
		preToolHookHome(t)
		notABackgroundWorker(t)
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		id := "ack-after-exit-clear"
		t.Setenv("AGENTDECK_INSTANCE_ID", id)
		t.Setenv(session.LaunchTokenEnv, session.IssueLaunchTokenForTest(id))

		runHookHandlerWith(t, `{"hook_event_name":"Stop","session_id":"s-1"}`)
		time.Sleep(5 * time.Millisecond)
		visit := time.Now()
		time.Sleep(5 * time.Millisecond)
		runHookHandlerWith(t, `{"hook_event_name":"SessionEnd","session_id":"s-1","reason":"clear"}`)

		hs := session.ReadHookStatusFile(id)
		if hs == nil {
			t.Fatal("expected SessionEnd(clear) hook status")
		}
		t.Logf("clear hs: Status=%q Event=%q ReceivedAt=%d PriorWaitingAt=%d visit=%d",
			hs.Status, hs.Event, hs.ReceivedAt.UnixNano(), hs.PriorWaitingAt.UnixNano(), visit.UnixNano())
		if session.HookTurnUnseen(hs, visit, true) {
			t.Errorf("HookTurnUnseen=true for SessionEnd(clear) conversation switch even though PriorWaitingAt (%v) predates visit (%v)",
				hs.PriorWaitingAt, visit)
		}
	})
}
