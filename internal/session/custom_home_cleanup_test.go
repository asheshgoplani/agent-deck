package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/update"
)

func TestSeparateDeckStoredContainer(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("AGENT_DECK_HOME", t.TempDir())
	t.Setenv("PATH", dir)
	t.Setenv("TRACE", filepath.Join(dir, "calls"))
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\necho \"$*\" >> \"$TRACE\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	i := &Instance{SandboxContainer: "agent-deck-ordinary"}
	stderr := captureStderr(t, func() { _ = i.Kill() })
	if stderr != "" {
		t.Fatalf("session cleanup wrote to stderr: %s", stderr)
	}
	if calls, err := os.ReadFile(os.Getenv("TRACE")); !os.IsNotExist(err) {
		t.Fatalf("contacted docker on stop: %s (%v)", calls, err)
	}
}

func TestSeparateDeckTimer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENT_DECK_HOME", t.TempDir())
	prev, host := updateTimerSuppressed, updateTimerHost
	t.Cleanup(func() { updateTimerSuppressed, updateTimerHost = prev, host })
	updateTimerSuppressed = func() string { return "" }
	updateTimerHost = func() (update.TimerConfig, update.Runner, error) {
		t.Fatal("attempt to repair ordinary timer")
		panic("unreachable")
	}
	_, _ = AutoEnsureUpdateTimer(nil)
}
