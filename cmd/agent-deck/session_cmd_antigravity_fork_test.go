package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/git"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/stretchr/testify/require"
)

func TestSessionFork_AntigravityReachesNativeForkPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	convID := "22222222-3333-4444-5555-666666666666"
	convDir := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatalf("mkdir conversations dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(convDir, convID+".db"), []byte("sqlite"), 0o600); err != nil {
		t.Fatalf("write conversation db: %v", err)
	}

	parent := session.NewInstanceWithGroupAndTool("agy-parent", home, "agy-group", "antigravity")
	parent.Command = "agy"
	parent.AntigravitySessionID = convID
	parent.AntigravityDetectedAt = time.Now()

	requireAntigravityFork(t, parent, convID)
}

func TestSessionFork_AntigravityRefreshesBoundConversation(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires process file descriptor discovery")
	}
	skipIfNoTmuxBinaryCLI(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ANTIGRAVITY_DATA_DIR", "")
	t.Setenv("PATH", home+string(os.PathListSeparator)+os.Getenv("PATH"))
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
	require.NoError(t, os.MkdirAll(dir, 0700))
	// Simulate /clear after the CLI's stored conversation was last saved.
	stub := `#!/bin/bash
set -eu
cd "${0%/*}/.gemini/antigravity-cli/presence"
exec 3>conv-old.lock
echo ready
read -r line
exec 3>conv-new.lock
echo switched
read -r line
`
	require.NoError(t, os.WriteFile(filepath.Join(home, "agy"), []byte(stub), 0700))
	parent := session.NewInstanceWithGroupAndTool("agy-parent", home, "agy-group", "antigravity")
	parent.Command = "agy"
	parent.AntigravitySessionID = "conv-old"
	parent.AntigravityDetectedAt = time.Now()
	t.Cleanup(func() { _ = parent.Kill() })
	require.NoError(t, parent.Restart())
	pane := parent.GetTmuxSession()
	waitForPane(t, pane, func(s string) bool { return strings.Contains(s, "ready") })
	require.NoError(t, pane.SendKeysAndEnter("/clear"))
	waitForPane(t, pane, func(s string) bool { return strings.Contains(s, "switched") })
	require.Equal(t, "conv-old", parent.AntigravitySessionID)
	requireAntigravityFork(t, parent, "conv-new")
}

func requireAntigravityFork(t *testing.T, parent *session.Instance, convID string) {
	t.Helper()
	profile := "agy_fork_hook"
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	if err := storage.SaveWithGroups([]*session.Instance{parent}, session.NewGroupTreeWithGroups([]*session.Instance{parent}, nil)); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}

	var capturedFork *session.Instance
	oldHook := sessionForkBeforeStartHook
	sessionForkBeforeStartHook = func(_ *session.Instance, forked *session.Instance, _ git.WorktreeStateOptions) {
		capturedFork = forked
	}
	t.Cleanup(func() { sessionForkBeforeStartHook = oldHook })

	handleSessionFork(profile, []string{"agy-parent", "-t", "agy-child"})

	if capturedFork == nil || capturedFork.Tool != "antigravity" {
		t.Fatalf("CLI fork did not reach Antigravity dispatcher: %+v", capturedFork)
	}
	if !capturedFork.IsForkAwaitingStart {
		t.Fatalf("captured Antigravity fork should have IsForkAwaitingStart=true")
	}
	if want := "agy --conversation " + convID; capturedFork.ForkStartCommand != want {
		t.Fatalf("captured Antigravity fork command = %q, want %q without a startup prompt", capturedFork.ForkStartCommand, want)
	}
}
