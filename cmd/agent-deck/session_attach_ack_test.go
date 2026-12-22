package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A remote attach runs `agent-deck session attach <id>` over SSH on the
// remote, so that command is the only place the remote learns the user looked
// at the session. It must persist the visit like the TUI's own attach does, or
// the session stays waiting however often the user enters and leaves it.
//
// The test has no terminal, so tmux refuses the attach itself; the visit is
// recorded before the attach starts, which is what the test checks.
func TestSessionAttach_AcknowledgesWaitingSession(t *testing.T) {
	home, id := seedWaitingClaudeSession(t, noVisit, 30*time.Second)
	if got := listJSONStatus(t, home, id); got != "waiting" {
		t.Fatalf("before attach: list --json status = %q, want waiting", got)
	}

	runAgentDeck(t, home, "session", "attach", id)

	if got := listJSONStatus(t, home, id); got != "idle" {
		t.Fatalf("after attach: list --json status = %q, want idle: session attach did not record the visit", got)
	}
}

// `agent-deck switch` falls back to showing the session in this terminal
// (switch-client inside tmux, else the interactive attach) when the app is
// not reached. That is the user looking at the session too, so it marks a
// waiting one seen like `session attach` does.
//
// There is no terminal here, so the attach itself is refused; the visit is
// recorded before it starts.
func TestSwitchTerminalAttach_AcknowledgesWaitingSession(t *testing.T) {
	home, id := seedWaitingClaudeSession(t, noVisit, 30*time.Second)
	t.Setenv("TMUX", "")
	if got := listJSONStatus(t, home, id); got != "waiting" {
		t.Fatalf("before switch: list --json status = %q, want waiting", got)
	}

	_ = attachSwitchTarget(cliTestProfile, id)

	if got := listJSONStatus(t, home, id); got != "idle" {
		t.Fatalf("after switch: list --json status = %q, want idle: the terminal attach of switch did not record the visit", got)
	}
}

// Inside tmux, switch fails at once when switch-client does (a stale TMUX, a
// target on another socket). The session was never shown, so it stays
// waiting. Here no client is attached to the session's server, so
// switch-client fails.
func TestSwitchInsideTmux_FailedSwitchLeavesSessionWaiting(t *testing.T) {
	home, id := seedWaitingClaudeSession(t, noVisit, 30*time.Second)
	t.Setenv("TMUX", "/nonexistent/agentdeck-test-socket,1,0")

	if err := attachSwitchTarget(cliTestProfile, id); err == nil {
		t.Fatal("switch-client succeeded with no attached client; the test needs it to fail")
	}

	if got := listJSONStatus(t, home, id); got != "waiting" {
		t.Fatalf("after a failed switch: list --json status = %q, want waiting: the visit was recorded though the session was never shown", got)
	}
}

// The status cached in state.db can lag the hooks: here it still says
// running while the Stop hook, and so `list --json`, says waiting. The
// attach must go by the live status, store the waiting the user saw and mark
// it seen; a seen mark on a row stored as running would be ignored.
func TestSessionAttach_AcknowledgesWaitingSessionStoredAsRunning(t *testing.T) {
	home, id := seedWaitingClaudeSession(t, noVisit, 30*time.Second)
	setStoredStatus(t, home, id, session.StatusRunning)
	if got := listJSONStatus(t, home, id); got != "waiting" {
		t.Fatalf("before attach: list --json status = %q, want waiting", got)
	}

	runAgentDeck(t, home, "session", "attach", id)

	if got := listJSONStatus(t, home, id); got != "idle" {
		t.Fatalf("after attach: list --json status = %q, want idle: a stale running row kept the visit from being recorded", got)
	}
}

// The other way round: state.db still says waiting, but a newer hook says the
// session is running again. Attaching to a running session does not mark it
// seen, so the stale row must not be acknowledged either.
func TestSessionAttach_DoesNotAcknowledgeRunningSessionStoredAsWaiting(t *testing.T) {
	home, id := seedWaitingClaudeSession(t, noVisit, 30*time.Second)
	hook, _ := json.Marshal(map[string]any{"status": "running", "event": "UserPromptSubmit", "cwd": filepath.Join(home, "project"), "ts": time.Now().Unix()})
	if err := os.WriteFile(filepath.Join(session.GetHooksDir(), id+".json"), hook, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := listJSONStatus(t, home, id); got != "running" {
		t.Fatalf("before attach: list --json status = %q, want running", got)
	}

	runAgentDeck(t, home, "session", "attach", id)

	rows, err := openSubprocessDB(t, home).ReadAllStatuses()
	if err != nil {
		t.Fatal(err)
	}
	if rows[id].Acknowledged {
		t.Fatal("after attach: state.db has the running session marked seen: the attach trusted the stale waiting row")
	}
}

// A session that really resumed running (stored running, and a newer hook
// says running) is left alone: the guarded write that stores a stale
// running row as waiting must not fire for it.
func TestSessionAttach_LeavesResumedRunningSessionAlone(t *testing.T) {
	home, id := seedWaitingClaudeSession(t, noVisit, 30*time.Second)
	setStoredStatus(t, home, id, session.StatusRunning)
	hook, _ := json.Marshal(map[string]any{"status": "running", "event": "UserPromptSubmit", "cwd": filepath.Join(home, "project"), "ts": time.Now().Unix()})
	if err := os.WriteFile(filepath.Join(session.GetHooksDir(), id+".json"), hook, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := listJSONStatus(t, home, id); got != "running" {
		t.Fatalf("before attach: list --json status = %q, want running", got)
	}

	runAgentDeck(t, home, "session", "attach", id)

	if got := storedStatus(t, home, id); got != string(session.StatusRunning) {
		t.Fatalf("after attach: stored status = %q, want running: the attach overwrote a session that resumed", got)
	}
	rows, err := openSubprocessDB(t, home).ReadAllStatuses()
	if err != nil {
		t.Fatal(err)
	}
	if rows[id].Acknowledged {
		t.Fatal("after attach: state.db has the resumed session marked seen")
	}
}
