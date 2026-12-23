package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/stretchr/testify/require"
)

// Only use the public lifecycle here so the same test runs on the base commit.
func TestAntigravityRestartAfterInPaneClear(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires process file descriptor discovery")
	}
	skipIfNoTmuxBinaryCLI(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ANTIGRAVITY_DATA_DIR", "")
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
	require.NoError(t, os.MkdirAll(dir, 0700))
	agy := filepath.Join(home, "agy")
	// Simulate /clear: the original argv still names conv-old, but the
	// foreground process now has conv-new.lock open.
	require.NoError(t, os.WriteFile(agy, []byte(`#!/bin/sh
exec 3>"$(dirname "$0")/.gemini/antigravity-cli/presence/conv-new.lock"
printf 'agy argv:<%s>\n' "$*"
sleep 30
`), 0700))
	inst := session.NewInstanceWithTool("agy-clear", home, "antigravity")
	inst.Command = agy
	inst.AntigravitySessionID = "conv-old"
	t.Cleanup(func() { _ = inst.Kill() })
	require.NoError(t, inst.Start())
	waitForPane(t, inst.GetTmuxSession(), func(s string) bool { return strings.Contains(s, "agy argv:<--conversation conv-old>") })
	require.NoError(t, inst.Restart())
	pane := waitForPane(t, inst.GetTmuxSession(), func(s string) bool { return strings.Contains(s, "agy argv:<") })
	require.Contains(t, pane, "agy argv:<--conversation conv-new>")
}
