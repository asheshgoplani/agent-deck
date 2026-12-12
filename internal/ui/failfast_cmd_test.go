package ui

import (
	"fmt"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// cmdFailFastTimeout bounds how long a test waits for one tea.Cmd to return.
// A command that blocks (for example a listenForReloads that never gets a
// signal) must fail the test with a message instead of hanging the package
// until the 20 minute CI timeout (TestStorageWatcherAccountOneRefreshComposition
// hung that way in the #3425 review).
const cmdFailFastTimeout = 5 * time.Second

// fatalfer is the part of testing.TB that runCmdFailFast needs; a fake in the
// guard test records the failure instead of ending the test.
type fatalfer interface {
	Helper()
	Fatalf(format string, args ...any)
}

// runCmdFailFast runs cmd and returns its message, or fails t when cmd does not
// return within timeout. The blocked goroutine is left behind: it is parked
// on a channel and the test binary is about to report the failure anyway.
func runCmdFailFast(t fatalfer, what string, cmd tea.Cmd, timeout time.Duration) tea.Msg {
	t.Helper()
	if cmd == nil {
		t.Fatalf("%s: command is nil", what)
		return nil
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		return msg
	case <-time.After(timeout):
		t.Fatalf("%s: command blocked for %s instead of returning (it would hang the package)", what, timeout)
		return nil
	}
}

type recordingFatalfer struct{ failed string }

func (r *recordingFatalfer) Helper() {}
func (r *recordingFatalfer) Fatalf(format string, args ...any) {
	r.failed = fmt.Sprintf(format, args...)
}

// TestRunCmdFailFastFailsInsteadOfHanging guards the helper itself: a command
// that never returns must turn into a prompt failure, and a returning command
// must pass its message through.
func TestRunCmdFailFastFailsInsteadOfHanging(t *testing.T) {
	block := make(chan struct{})
	defer close(block)

	rec := &recordingFatalfer{}
	start := time.Now()
	msg := runCmdFailFast(rec, "blocking", func() tea.Msg { <-block; return nil }, 50*time.Millisecond)
	if msg != nil || rec.failed == "" {
		t.Fatalf("blocking command: got msg=%v failure=%q, want a recorded failure", msg, rec.failed)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("blocking command took %s to fail, want about 50ms", elapsed)
	}

	rec = &recordingFatalfer{}
	msg = runCmdFailFast(rec, "returning", func() tea.Msg { return "ok" }, time.Second)
	if msg != "ok" || rec.failed != "" {
		t.Fatalf("returning command: got msg=%v failure=%q, want ok and no failure", msg, rec.failed)
	}

	rec = &recordingFatalfer{}
	if runCmdFailFast(rec, "nil", nil, time.Second); rec.failed == "" {
		t.Fatal("nil command must be reported, not run")
	}
}
