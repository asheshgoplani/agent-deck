package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

func useNotReadyClock(t *testing.T) func(time.Duration) {
	t.Helper()
	old := notReadyNow
	now := time.Now()
	t.Cleanup(func() { notReadyNow = old })
	notReadyNow = func() time.Time { return now }
	return func(d time.Duration) { now = now.Add(d) }
}

func TestQueueReadyBudget(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct{ left, want time.Duration }{
		{time.Hour, time.Minute},
		{20 * time.Second, 20 * time.Second},
		{time.Second, 5 * time.Second},
		{0, 5 * time.Second},
		{-time.Second, 5 * time.Second},
	} {
		r := &sendqueue.Record{Deadline: now.Add(tc.left).Format(time.RFC3339Nano)}
		if got := queueReadyBudget(r, now); got != tc.want {
			t.Errorf("left=%v: got %v, want %v", tc.left, got, tc.want)
		}
	}
	r := &sendqueue.Record{WaitWhileStopped: true}
	if got := queueReadyBudget(r, now); got != time.Minute {
		t.Fatalf("deadline-free live child got %v", got)
	}
	r.FirstNotReadyAt = now.Add(-9*time.Minute - 45*time.Second).Format(time.RFC3339Nano)
	if got := queueReadyBudget(r, now); got != 15*time.Second {
		t.Fatalf("remaining refusal budget = %v", got)
	}

	t.Setenv(queueReadyBudgetEnv, "1m")
	if got := queueReadyLimit(true, 2*time.Second); got != 2*time.Second {
		t.Fatalf("lengthened --timeout to %v", got)
	}
	if got := queueReadyLimit(false, time.Hour); got != 0 {
		t.Fatalf("direct send got a queue budget of %v", got)
	}
	if got := releaseChildOptions.readyEnv(); got != queueReadyBudgetEnv+"=" {
		t.Fatalf("release inherited a readiness budget: %q", got)
	}
	t.Setenv(queueReadyBudgetEnv, "")
	if got := queueReadyLimit(true, time.Hour); got != 0 {
		t.Fatalf("empty budget changed readiness: %v", got)
	}
	t.Setenv("AGENTDECK_SEND_CHILD_WAIT", "")
	if sendChildWaitMax() <= send.DefaultAgentReadyTimeout+10*time.Second+time.Minute {
		t.Fatal("child watchdog leaves insufficient startup and result-flush margin")
	}
}

// A clock set back restarts the limit instead of stretching it.
func TestNotReadyExpiredClockSetBack(t *testing.T) {
	advance := useNotReadyClock(t)
	r := &sendqueue.Record{}
	if notReadyExpired(r) {
		t.Fatal("first refusal already expired")
	}
	advance(-24 * time.Hour)
	if notReadyExpired(r) {
		t.Fatal("expired right after the clock was set back")
	}
	advance(notReadyRefusalLimit)
	if !notReadyExpired(r) {
		t.Fatal("limit stretched by the clock change")
	}
}

func TestNotReady_DeadlineAllowsMoreThanFiveAttempts(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "off")
	t.Setenv("AGENTDECK_SEND_WORKER_POLL", "10ms")
	t.Setenv("AGENTDECK_SEND_RETRY_BACKOFF_MAX", "20ms")
	f := newRetryFixture(t, "_test_not_ready_many_attempts")
	calls, pastes := 0, 0
	old := sendChild
	t.Cleanup(func() { sendChild = old })
	sendChild = func(_, _, _, path string) (int, func() int, error) {
		calls++
		body, code := `{"success":false,"delivery":"not_ready","submitted":false}`, 1
		if calls > 6 {
			pastes++
			body, code = `{"success":true,"submitted":true,"delivery":"submitted"}`, 0
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return 4242, func() int { return code }, nil
	}
	r := f.queue(t, sendqueue.DefaultRetryBudget, "cli")
	deliverQueuedAsync(f.profile, f.dir, r)
	if calls != 7 || pastes != 1 || r.NotReadyRefusals != 6 || r.State != sendqueue.StateSubmitted {
		t.Fatalf("calls=%d pastes=%d record=%+v", calls, pastes, r)
	}
}

func TestClaudeQueueReadinessChild(t *testing.T) {
	const profile = "_test_claude_queue_ready"
	const helper = "AGENT_DECK_CLAUDE_READY_HELPER"
	const message = "MUST_NOT_PASTE_THIS"
	const tmuxDir = "AGENT_DECK_CLAUDE_READY_TMUX"
	if id := os.Getenv(helper); id != "" {
		// TestMain gave this process its own empty tmux dir; the fixture's
		// pane lives on the parent test's isolated server.
		if os.Getenv(tmuxDir) == "" {
			os.Exit(3)
		}
		os.Setenv("TMUX_TMPDIR", os.Getenv(tmuxDir))
		// Force the readiness path even if tmux reports the fixture as busy.
		handleSessionSend(profile, []string{"--json", "--queue-worker", "--wait", id, message})
		os.Exit(0)
	}

	skipIfNoTmuxBinaryCLI(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("AGENTDECK_PROFILE", profile)
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	inst := session.NewInstanceWithTool("claude-ready-test", home, "claude")
	inst.Status, inst.GroupPath = session.StatusRunning, session.DefaultGroupPath
	pane := inst.GetTmuxSession()
	if err := pane.Start("sh -c 'echo Question?; exec cat'"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pane.Kill() })
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	if err := saveSessionData(storage, []*session.Instance{inst}, nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	r, err := sendqueue.Enqueue(profile, sendQueueDir(storage), sendqueue.Send{
		SessionID: inst.ID, SessionTitle: inst.Title, Tool: "claude", Running: true,
		Message: message, Deadline: now.Add(time.Second),
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	dir := sendQueueDir(storage)
	next, err := sendqueue.Enqueue(profile, dir, sendqueue.Send{
		SessionID: inst.ID, SessionTitle: inst.Title, Tool: "claude", Running: true,
		Message: "second", Deadline: now.Add(time.Second),
	}, now.Add(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}

	// No record ID and no --timeout. The child only needs its readiness budget.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestClaudeQueueReadinessChild$")
	opts := childSendOptions{readyBudget: queueReadyBudget(r, now)}
	cmd.Env = append(os.Environ(), helper+"="+inst.ID, tmuxDir+"="+os.Getenv("TMUX_TMPDIR"),
		queueSendIDEnv+"=", opts.readyEnv(), "AGENT_DECK_TASK6_HELPER_PROCESS=1")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 {
		t.Fatalf("child: %v, stdout=%s stderr=%s", err, b, stderr.String())
	}
	var result map[string]interface{}
	if err := json.Unmarshal(b, &result); err != nil || result["delivery"] != "not_ready" || result["submitted"] != false {
		t.Fatalf("missing not_ready verdict: %s (%v)", b, err)
	}
	if raw, err := pane.CapturePaneFresh(); err != nil || strings.Contains(raw, message) {
		t.Fatalf("pane=%q err=%v", raw, err)
	}
	// Both deadlines passed while the first child waited. Feed its actual
	// result through the worker, then let the next child see a ready pane.
	old, oldRelease := sendChild, sendChildRelease
	t.Cleanup(func() { sendChild, sendChildRelease = old, oldRelease })
	pastes := 0
	sendChild = func(_, _, msg, path string) (int, func() int, error) {
		body, code := b, cmd.ProcessState.ExitCode()
		if msg == next.Message {
			pastes++
			body, code = []byte(`{"success":true,"submitted":true}`), 0
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		return 123, func() int { return code }, nil
	}
	deliverQueuedAsync(profile, dir, r)
	if r.State != sendqueue.StateFailed || r.Attempts != 1 || pastes != 0 ||
		!strings.Contains(r.Reason, "not_ready") || !strings.Contains(r.Reason, "retry budget ran out") {
		t.Fatalf("pastes=%d first=%+v", pastes, r)
	}
	deliverQueuedAsync(profile, dir, next)
	if next.State != sendqueue.StateSubmitted || pastes != 1 {
		t.Fatalf("pastes=%d second=%+v", pastes, next)
	}

	sendChildRelease = sendChild
	released := &sendqueue.Record{SendID: "01R", Tool: "claude", State: sendqueue.StateQueued,
		Deadline: next.Deadline, Message: next.Message, IgnoreBudget: true}
	set := func(f func(*sendqueue.Record)) error { f(released); return nil }
	if !typeQueued(profile, dir, released, inst, nil, queueReleaseStatus, "", 0, set) ||
		released.State != sendqueue.StateSubmitted || !released.RequireInputPrompt || pastes != 2 {
		t.Fatalf("pastes=%d release=%+v", pastes, released)
	}
}
