package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// launchedClaudeHookEnv makes the hook-handler binary that a test runs with
// runAgentDeckEnv(t, home, ...) the hook of the instance's own Claude, the
// way issue #3617's rule proves it: agent-deck's launch receipt for
// instanceID names this test process (as an attributed member under its
// parent), and the hook's environment carries this process's CLAUDE_PID and
// CLAUDE_PROJECT_DIR, as a hook command a Claude spawns does. Append the
// returned entries to the binary's environment.
//
// It points this process at the binary's HOME and data dirs
// (agentDeckTestEnv) so the receipt lands where the binary reads it.
func launchedClaudeHookEnv(t *testing.T, home, instanceID string) []string {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the hook's process evidence needs a process table")
	}
	t.Setenv("HOME", home)
	t.Setenv("AGENTDECK_PROFILE", "ch_support_test")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", "")
	if err := session.ClaimLaunchReceiptForTest(instanceID, os.Getppid(), os.Getpid()); err != nil {
		t.Fatalf("launch receipt: %v", err)
	}
	return []string{
		"CLAUDE_PID=" + strconv.Itoa(os.Getpid()),
		"CLAUDE_PROJECT_DIR=" + home,
	}
}

// launchedClaudeInProcess makes the in-process hook handler calls of a test
// the hooks of the instance's own Claude: the launch receipt names this
// test's parent process and the hook carries its CLAUDE_PID and
// CLAUDE_PROJECT_DIR. The test's HOME and data dirs must already be set.
func launchedClaudeInProcess(t *testing.T, instanceID string) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the hook's process evidence needs a process table")
	}
	if err := session.ClaimLaunchReceiptForTest(instanceID, os.Getppid()); err != nil {
		t.Fatalf("launch receipt: %v", err)
	}
	t.Setenv("CLAUDE_PID", strconv.Itoa(os.Getppid()))
	t.Setenv("CLAUDE_PROJECT_DIR", os.TempDir())
}
