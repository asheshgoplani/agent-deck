package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeSendClock is a hand-advanced clock for sendWaitBudget.
type fakeSendClock struct{ t time.Time }

func (c *fakeSendClock) now() time.Time { return c.t }

// TestSendWait_ReadinessAndCompletionShareOneDeadline_Issue3252: with
// --wait, `--timeout 300s` is the whole call. A bridge that kills the CLI at
// 300s+30s saw a send that spent 247s waiting for a busy Codex turn and then
// started a second, full 300s completion wait, so the CLI never printed its
// accepted-turn receipt.
func TestSendWait_ReadinessAndCompletionShareOneDeadline_Issue3252(t *testing.T) {
	clock := &fakeSendClock{t: time.Date(2026, 11, 22, 22, 25, 48, 0, time.UTC)}
	start := clock.t
	b := newSendWaitBudget(300*time.Second, true, clock.now)

	if got := b.readyTimeout(); got != 300*time.Second {
		t.Fatalf("readyTimeout at start = %v, want 300s", got)
	}

	// The busy turn ends 247s in; the message is submitted then.
	clock.t = start.Add(247 * time.Second)
	if got, want := b.completionDeadline(), start.Add(300*time.Second); !got.Equal(want) {
		t.Fatalf("completionDeadline after a 247s readiness wait = +%v, want +%v (one shared --timeout)",
			got.Sub(start), want.Sub(start))
	}

	// Readiness asked late gets only what is left, never less than a poll.
	if got := b.readyTimeout(); got != 53*time.Second {
		t.Fatalf("readyTimeout 247s in = %v, want 53s", got)
	}
	clock.t = start.Add(400 * time.Second)
	if got := b.readyTimeout(); got <= 0 || got > time.Second {
		t.Fatalf("readyTimeout past the deadline = %v, want a small positive budget", got)
	}
}

// TestSendNoWait_TimeoutStillBoundsReadinessOnly_Issue3252: without --wait the
// flag keeps its meaning (readiness budget), and --timeout 0 keeps the default.
func TestSendNoWait_TimeoutStillBoundsReadinessOnly_Issue3252(t *testing.T) {
	clock := &fakeSendClock{t: time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)}
	b := newSendWaitBudget(80*time.Second, false, clock.now)
	clock.t = clock.t.Add(70 * time.Second)
	if got := b.readyTimeout(); got != 80*time.Second {
		t.Fatalf("no --wait readyTimeout = %v, want 80s", got)
	}
	z := newSendWaitBudget(0, true, clock.now)
	_ = z.readyTimeout()
	if got := z.readyTimeout(); got != 0 {
		t.Fatalf("--timeout 0 readyTimeout = %v, want 0 (callers apply the default)", got)
	}
}

// TestSendWait_NoReadinessWaitKeepsBudgetFromDelivery_Issue3252: a send that
// skips the readiness wait (--no-wait --wait) keeps the whole --timeout from
// delivery; CLI startup before it is not charged to the wait.
func TestSendWait_NoReadinessWaitKeepsBudgetFromDelivery_Issue3252(t *testing.T) {
	clock := &fakeSendClock{t: time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)}
	b := newSendWaitBudget(300*time.Millisecond, true, clock.now)
	clock.t = clock.t.Add(200 * time.Millisecond) // startup and delivery
	if got, want := b.completionDeadline(), clock.t.Add(300*time.Millisecond); !got.Equal(want) {
		t.Fatalf("completionDeadline without a readiness wait = %v, want %v", got, want)
	}
}

// TestHandleSessionSend_SharesTimeoutAcrossReadinessAndCompletion_Issue3252
// (review-3254 M2): verifies that handleSessionSend itself wires sendWaitBudget
// across the readiness wait and post-delivery completion wait. If
// handleSessionSend ever reverts to `time.Now().Add(*timeout)` after delivery,
// a 2.8s busy readiness wait + 5s completion wait will exceed 7.2s and fail.
func TestHandleSessionSend_SharesTimeoutAcrossReadinessAndCompletion_Issue3252(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("requires tmux")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires python3")
	}
	e := newIssue2530Env(t)

	bin := filepath.Join(e.root, "fakebin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	readyGate := filepath.Join(e.root, "release_ready")
	script := `#!/usr/bin/env python3
import os, sys, time
gate = sys.argv[1]
sys.stdout.write("Working (esc to cancel)\n")
sys.stdout.flush()
while not os.path.exists(gate):
    time.sleep(0.05)
sys.stdout.write("\033[2J\033[Hgemini> ")
sys.stdout.flush()
line = sys.stdin.readline()
sys.stdout.write("\033[2J\033[HWorking on reply (esc to cancel)\n")
sys.stdout.flush()
time.sleep(20)
`
	fakeGemini := filepath.Join(bin, "gemini")
	writeFile(t, fakeGemini, "#!/bin/sh\nexec python3 -u "+filepath.Join(bin, "fake_gemini.py")+" "+readyGate+"\n", 0o700)
	writeFile(t, filepath.Join(bin, "fake_gemini.py"), script, 0o700)
	e.env = append(e.env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	project := filepath.Join(e.root, "proj")
	var added struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(e.cli("add", "-t", "budget-wiring", "-c", "gemini", "--json", project)), &added); err != nil || added.ID == "" {
		t.Fatalf("add: %v", err)
	}
	e.cli("session", "start", added.ID, "--json")

	// Wait until the fake agent has painted its initial busy indicator.
	waitDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(waitDeadline) {
		probe := exec.Command(e.bin, "-p", issue2530Profile, "session", "output", added.ID)
		probe.Env = e.env
		out, _ := probe.CombinedOutput()
		if strings.Contains(string(out), "esc to cancel") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Hold readiness busy briefly after launching `session send --wait --timeout 10s`.
	// Because the busy spinner tracker holds a 6s grace period after "esc to cancel"
	// disappears, readiness completes around ~7s in. With one shared 10s budget,
	// completion gets only the ~3s remaining and finishes well under 13.5s.
	// Without the shared budget, completion would start a fresh 10s timer after
	// delivery (~17s+) and fail this assertion.
	start := time.Now()
	releaseDone := make(chan struct{})
	go func() {
		defer close(releaseDone)
		time.Sleep(800 * time.Millisecond)
		_ = os.WriteFile(readyGate, []byte("go\n"), 0o600)
	}()

	cmd := exec.Command(e.bin, "-p", issue2530Profile, "session", "send", added.ID, "hello budget", "--wait", "--timeout", "10s", "--json")
	cmd.Env = e.env
	out, err := cmd.CombinedOutput()
	elapsed := time.Since(start)
	<-releaseDone

	if err == nil {
		t.Fatalf("expected completion timeout, got exit 0 in %v:\n%s", elapsed, out)
	}
	var payload map[string]any
	if jerr := json.Unmarshal(out, &payload); jerr != nil {
		t.Fatalf("expected structured JSON result, got err=%v raw=%q", jerr, string(out))
	}
	if payload["delivery"] != "submitted" || payload["submitted"] != true || payload["completion"] != "timeout" {
		t.Fatalf("unexpected payload (elapsed=%v): %s", elapsed, string(out))
	}
	if elapsed > 13500*time.Millisecond {
		t.Fatalf("session send --wait --timeout 10s took %v after busy readiness wait; completion wait did not share --timeout budget", elapsed)
	}
}

// TestSessionSendTimeoutHelpClarifiesDeferIfBusy (review-3254 N1): --timeout
// help must clarify that --defer-if-busy/--defer-timeout is separate.
func TestSessionSendTimeoutHelpClarifiesDeferIfBusy(t *testing.T) {
	parallelSubprocessTest(t)
	home := t.TempDir()
	stdout, stderr, code := runAgentDeck(t, home, "session", "send", "--help")
	if code != 0 {
		t.Fatalf("session send --help failed: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	lines := strings.Split(stdout, "\n")
	var timeoutHelp []string
	inTimeout := false
	for _, line := range lines {
		if !inTimeout {
			if strings.HasPrefix(line, "  -timeout ") {
				inTimeout = true
				timeoutHelp = append(timeoutHelp, line)
			}
			continue
		}
		if strings.HasPrefix(line, "  -") || strings.TrimSpace(line) == "" {
			break
		}
		timeoutHelp = append(timeoutHelp, line)
	}
	if len(timeoutHelp) == 0 {
		t.Fatalf("missing -timeout flag in help:\n%s", stdout)
	}
	section := strings.Join(timeoutHelp, "\n")
	if !strings.Contains(section, "--defer-if-busy") && !strings.Contains(section, "--defer-timeout") {
		t.Fatalf("-timeout help should clarify --defer-if-busy/--defer-timeout is separate; got:\n%s", section)
	}
}
