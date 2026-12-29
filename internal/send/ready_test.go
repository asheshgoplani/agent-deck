package send

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

type mockReadyChecker struct {
	statuses []string
	statusIx atomic.Int64
	pane     string
}

func (m *mockReadyChecker) GetStatus() (string, error) {
	i := int(m.statusIx.Add(1)) - 1
	if i >= len(m.statuses) {
		return m.statuses[len(m.statuses)-1], nil
	}
	return m.statuses[i], nil
}

func (m *mockReadyChecker) CapturePaneFresh() (string, error) {
	return m.pane, nil
}

func TestWaitForAgentReady_AntigravityDoesNotSendIntoLogin(t *testing.T) {
	mock := &mockReadyChecker{
		statuses: []string{"active", "waiting"},
		pane:     "Select login method:\n> 1. Google OAuth\n  2. Use a Google Cloud project",
	}
	if err := WaitForAgentReady(mock, "antigravity", 600*time.Millisecond, PromptGates{}); err == nil {
		t.Fatal("login screen must not count as a ready composer")
	}
}

func TestWaitForAgentReady_AntigravityCompatible(t *testing.T) {
	for _, tt := range []struct {
		name, pane string
		wantReady  bool
	}{
		{"trust menu", "Trust this folder?\n> Yes\n  No", false},
		{"composer", "────────────────\n>\n────────────────\n? for shortcuts\n", true},
		{
			"busy composer with background task drawer",
			"────────\n>\n────────\n  ● [02:27:43] 5m timer running\n────────\nesc to cancel · 1 task(s)\n",
			false,
		},
		{
			"composer with background task drawer",
			"────────────────\n>\n────────────────\n  ● Agent(worker) · Gemini Pro  Generating · 5m\n  ● [02:03:29] cron (every 15 minutes) running\n────────────────\n? for shortcuts    Gemini Pro · 1 subagent(s) · 1 task(s) · /tasks\n",
			true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mock := &mockReadyChecker{statuses: []string{"active", "waiting"}, pane: tt.pane}
			err := WaitForAgentReady(mock, "my-agy", 600*time.Millisecond, PromptGates{AntigravityComposer: true})
			if tt.wantReady && err != nil {
				t.Fatalf("composer should be ready: %v", err)
			}
			if !tt.wantReady && (err == nil || !strings.Contains(err.Error(), "workspace trust")) {
				t.Fatalf("expected workspace trust readiness hint, got %v", err)
			}
		})
	}
}

// Cursor can be interactive while GetStatus still returns "starting" during
// the tmux startup window (no activity-timestamp change → no prompt re-check).
func TestWaitForAgentReady_StartingWithCursorPrompt(t *testing.T) {
	mock := &mockReadyChecker{
		statuses: []string{"starting"},
		pane: strings.Join([]string{
			"Cursor Agent",
			"How can I help you today?",
			"› implement the feature",
			"Plan mode · Switch modes",
		}, "\n"),
	}

	err := WaitForAgentReady(mock, "cursor", 2*time.Second, PromptGates{})
	if err != nil {
		t.Fatalf("expected ready via startup prompt probe, got: %v", err)
	}
}

func TestWaitForAgentReady_StartingWithoutPromptTimesOut(t *testing.T) {
	mock := &mockReadyChecker{
		statuses: []string{"starting"},
		pane:     "Loading...\n",
	}

	err := WaitForAgentReady(mock, "cursor", 400*time.Millisecond, PromptGates{})
	if err == nil {
		t.Fatal("expected timeout when starting with no prompt")
	}
}

func TestWaitForAgentReady_CursorPromptDetector(t *testing.T) {
	content := "› ask anything\nPlan mode"
	d := tmux.NewPromptDetector("cursor")
	if !d.HasPrompt(content) {
		t.Fatalf("cursor detector should match › prompt, content:\n%s", content)
	}
}

type neverReadyChecker struct {
	calls atomic.Int64
}

func (m *neverReadyChecker) GetStatus() (string, error) {
	m.calls.Add(1)
	return "active", nil
}

func (m *neverReadyChecker) CapturePaneFresh() (string, error) {
	return "", nil
}

func TestWaitForAgentReady_RespectsTimeout(t *testing.T) {
	mock := &neverReadyChecker{}
	requested := 1 * time.Second
	start := time.Now()
	err := WaitForAgentReady(mock, "shell", requested, PromptGates{})
	elapsed := time.Since(start)

	if err == nil {
		t.Fatalf("expected timeout error, got nil (elapsed=%v)", elapsed)
	}
	if elapsed > 3*requested {
		t.Fatalf("timeout ignored: elapsed=%v requested=%v", elapsed, requested)
	}
	lower := requested / 2
	if elapsed < lower {
		t.Fatalf("returned too quickly: elapsed=%v requested=%v lower=%v", elapsed, requested, lower)
	}
	if mock.calls.Load() == 0 {
		t.Error("expected GetStatus to be polled")
	}
}

// paneSequenceChecker replays a scripted series of pane captures, so a test can
// model a TUI that is still painting rather than one frozen on one frame.
type paneSequenceChecker struct {
	status   string
	panes    []string
	captures atomic.Int64
}

func (p *paneSequenceChecker) GetStatus() (string, error) { return p.status, nil }

func (p *paneSequenceChecker) CapturePaneFresh() (string, error) {
	i := int(p.captures.Add(1)) - 1
	if i >= len(p.panes) {
		return p.panes[len(p.panes)-1], nil
	}
	return p.panes[i], nil
}

const claudeComposerPane = "❯ \n  ⏵⏵ bypass permissions on"

// A composer that appears for one frame and is gone the next was a transient
// paint, not a tool waiting for input. Accepting it is how a launch message
// gets typed into a TUI that is still mounting and loses its leading bytes.
func TestWaitForAgentReady_StartupPromptMustPersist(t *testing.T) {
	mock := &paneSequenceChecker{
		status: "starting",
		panes: []string{
			claudeComposerPane,
			"Loading MCP servers...",
			claudeComposerPane,
			"Connecting...",
			"Loading...",
		},
	}

	err := WaitForAgentReady(mock, "claude", 1500*time.Millisecond,
		PromptGates{ClaudeComposer: true})
	if err == nil {
		t.Fatal("a prompt that keeps disappearing must not count as ready")
	}
}

// The bypass still fires - it just needs the prompt to still be there.
func TestWaitForAgentReady_StartupPromptAcceptedOncePersistent(t *testing.T) {
	mock := &paneSequenceChecker{status: "starting", panes: []string{claudeComposerPane}}

	if err := WaitForAgentReady(mock, "claude", 5*time.Second,
		PromptGates{ClaudeComposer: true}); err != nil {
		t.Fatalf("a steady composer should be ready, got: %v", err)
	}
	if got := mock.captures.Load(); got < startupPromptConfirmations {
		t.Fatalf("expected at least %d pane captures before ready, got %d",
			startupPromptConfirmations, got)
	}
}

// A TUI that paints, repaints, then settles is the normal case, not a failure:
// once the prompt holds for the full run of confirmations it is accepted.
func TestWaitForAgentReady_StartupPromptSettlesAfterRepaint(t *testing.T) {
	mock := &paneSequenceChecker{
		status: "starting",
		panes: []string{
			claudeComposerPane,
			"Loading MCP servers...",
			claudeComposerPane,
			claudeComposerPane,
			claudeComposerPane,
		},
	}

	if err := WaitForAgentReady(mock, "claude", 5*time.Second,
		PromptGates{ClaudeComposer: true}); err != nil {
		t.Fatalf("a composer that settles should be ready, got: %v", err)
	}
}

// statusScriptChecker replays a scripted series of GetStatus results - an empty
// string means the call fails - alongside a pane that steadily shows the
// composer. It models a poll that could not read the session, which is a
// different thing from a poll that watched the prompt disappear.
type statusScriptChecker struct {
	statuses []string
	statusIx atomic.Int64
	pane     string
}

func (s *statusScriptChecker) GetStatus() (string, error) {
	i := int(s.statusIx.Add(1)) - 1
	if i >= len(s.statuses) || s.statuses[i] == "" {
		return "", errors.New("status unavailable")
	}
	return s.statuses[i], nil
}

func (s *statusScriptChecker) CapturePaneFresh() (string, error) { return s.pane, nil }

// An unreadable poll must not carry the confirmation count across it. Without
// the reset, prompt / error / prompt / prompt reaches three sightings and the
// bypass fires, even though nothing observed the pane during the gap.
func TestWaitForAgentReady_StartupPromptCountResetsOnStatusError(t *testing.T) {
	mock := &statusScriptChecker{
		statuses: []string{"starting", "", "starting", "starting"},
		pane:     claudeComposerPane,
	}

	if err := WaitForAgentReady(mock, "claude", 1500*time.Millisecond,
		PromptGates{ClaudeComposer: true}); err == nil {
		t.Fatal("an interrupted run of sightings must not satisfy the confirmation count")
	}
}

// Leaving the startup window ends the run too: a session that goes back to
// "starting" is starting again, not continuing the run we were counting.
func TestWaitForAgentReady_StartupPromptCountResetsOnLeavingStartup(t *testing.T) {
	mock := &statusScriptChecker{
		statuses: []string{"starting", "active", "starting", "starting"},
		pane:     claudeComposerPane,
	}

	if err := WaitForAgentReady(mock, "claude", 1500*time.Millisecond,
		PromptGates{ClaudeComposer: true}); err == nil {
		t.Fatal("a run broken by a non-starting status must not satisfy the confirmation count")
	}
}

// A plain shell that already reads idle is ready after two polls; it is not
// held for the 16-poll floor an agent TUI needs (about 3.5 s on every
// `session send` to an idle shell).
func TestWaitForAgentReady_IdleShellIsReadyAfterTwoPolls(t *testing.T) {
	for _, tool := range []string{"shell", "bash", "zsh"} {
		t.Run(tool, func(t *testing.T) {
			mock := &mockReadyChecker{statuses: []string{"idle"}}
			start := time.Now()
			if err := WaitForAgentReady(mock, tool, 10*time.Second, PromptGates{}); err != nil {
				t.Fatalf("idle shell not ready: %v", err)
			}
			if polls := mock.statusIx.Load(); polls != shellReadyConfirmations {
				t.Errorf("status polls = %d, want %d", polls, shellReadyConfirmations)
			}
			if took := time.Since(start); took > 2*time.Second {
				t.Errorf("ready wait for an idle shell took %v, want under 2s", took)
			}
		})
	}
}

// One idle reading between active ones does not make a shell ready.
func TestWaitForAgentReady_ShellNeedsConsecutiveIdlePolls(t *testing.T) {
	mock := &mockReadyChecker{statuses: []string{"idle", "error", "idle", "error", "idle", "error"}}
	if err := WaitForAgentReady(mock, "shell", 1200*time.Millisecond, PromptGates{}); err == nil {
		t.Fatal("a shell that never read idle twice in a row was reported ready")
	}
}

// Agent TUIs keep the full floor: an idle-looking Claude, Codex or other
// agent is polled 16 times before it counts as already ready.
func TestWaitForAgentReady_IdleAgentKeepsTheFullFloor(t *testing.T) {
	for _, tc := range []struct {
		tool  string
		gates PromptGates
		pane  string
	}{
		{tool: "claude", gates: PromptGates{ClaudeComposer: true}, pane: "────────\n❯ \n────────\n"},
		{tool: "codex", gates: PromptGates{CodexPrompt: true}, pane: "codex>\n"},
		{tool: "gemini"},
		{tool: "my-custom-agent"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()
			mock := &mockReadyChecker{statuses: []string{"idle"}, pane: tc.pane}
			if err := WaitForAgentReady(mock, tc.tool, 10*time.Second, tc.gates); err != nil {
				t.Fatalf("idle %s not ready: %v", tc.tool, err)
			}
			if polls := mock.statusIx.Load(); polls != 16 {
				t.Errorf("status polls = %d, want 16", polls)
			}
		})
	}
}
