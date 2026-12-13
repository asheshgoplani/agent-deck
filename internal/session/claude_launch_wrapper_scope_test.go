package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Agent Deck never rewrites a session's Command: the operator's spelling is
// what every later launch classifies, so first launch, restart, restart fresh
// and fork all agree on whether the command is a managed wrapper.
func TestClaudeLaunchWrapperNeverRewritesCommand(t *testing.T) {
	home := withIsolatedHomeAndConfig(t, "")
	project := filepath.Join(t.TempDir(), "team work --fork-session x")
	require.NoError(t, os.MkdirAll(filepath.Join(project, "bin"), 0o700))
	for _, tc := range []struct {
		command string
		managed bool
	}{
		{filepath.Join(home, "bin", "wrap-claude"), true},
		{"~/bin/wrap-claude", true},
		{"$HOME/bin/wrap-claude", true},
		{"${HOME}/bin/wrap-claude", true},
		{"bin/wrap-claude", false},
		{"./wrap-claude", false},
		{"wrap-claude", false},
	} {
		t.Run(tc.command, func(t *testing.T) {
			inst := NewInstance("worker", project)
			inst.Tool, inst.Command = "claude", tc.command
			first := inst.buildClaudeCommand(inst.Command)
			require.Equal(t, tc.command, inst.Command, "first launch rewrote Command")
			require.Equal(t, tc.managed, inst.ClaudeSessionID != "", "%s", first)

			inst.ClaudeSessionID = "aaaabbbb-cccc-4000-8000-111122223333"
			inst.markClaudeSessionIDVerified()
			inst.ClaudeDetectedAt = time.Now()
			restart := inst.buildClaudeResumeCommand()
			require.Equal(t, tc.command, inst.Command, "restart rewrote Command")
			require.NotContains(t, restart, "exec claude ", "restart dropped the wrapper")
			require.Contains(t, restart, inst.ClaudeSessionID)

			fresh := inst.buildClaudeLaunchCommand(inst.Command, "", true)
			require.Equal(t, tc.command, inst.Command, "restart fresh rewrote Command")
			require.Equal(t, tc.managed, strings.Contains(fresh, "--session-id"), "%s", fresh)

			child, fork, err := inst.CreateForkedInstanceWithOptions("child", "", nil)
			require.NoError(t, err)
			require.Equal(t, tc.command, inst.Command, "fork rewrote the source's Command")
			if tc.managed {
				require.Equal(t, tc.command, child.Command, "a local fork keeps the source's wrapper as written")
				require.NotContains(t, fork, "exec claude ")
				require.NotContains(t, child.buildClaudeResumeCommand(), "exec claude ")
			} else {
				require.Equal(t, fork, child.Command, "a non-managed fork is built as on main")
			}
		})
	}
}

// Only a one-word absolute (or home-relative) path is managed; a relative
// path, a bare name or a path ending in "/" runs as written, as on main.
func TestClaudeLaunchWrapperAbsoluteOnly(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	for _, tc := range []struct {
		command string
		managed bool
	}{
		{"/opt/bin/claude-gw", true},
		{"/usr/local/bin/claude", true},
		{"~/bin/claude-gw", true},
		{"$HOME/claude-gw", true},
		{"${HOME}/bin/claude-gw", true},
		{"claude-gw", false},
		{"bin/claude-gw", false},
		{"./claude-gw", false},
		{"../bin/claude-gw", false},
		{"claude/", false},
		{"/opt/claude/", false},
		{"/opt/bin/claude-gw/", false},
		{"~/bin/claude-gw/", false},
		{"~/", false},
	} {
		inst := NewInstance("worker", t.TempDir())
		inst.Tool, inst.Command = "claude", tc.command
		cmd := inst.buildClaudeCommand(inst.Command)
		require.Equal(t, tc.managed, inst.ClaudeSessionID != "", "%q: %s", tc.command, cmd)
		if !tc.managed {
			require.True(t, strings.HasSuffix(cmd, tc.command), "%q: %s", tc.command, cmd)
		}
		require.Equal(t, tc.command, inst.Command)
	}
}

// The CLI and TUI ask SandboxForkOptions before a sandboxed fork. For every
// corpus command it leaves the options alone, so the sandbox-fork rows of
// TestCustomClaudeCommandsBuildAsOnMain are exactly the CLI's flow.
func TestSandboxForkOptionsLeavesNonManagedAlone(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	given := &ClaudeOptions{Model: "m"}
	for _, tc := range customCommandCorpus {
		inst := NewInstance("worker", t.TempDir())
		inst.Tool, inst.Command, inst.Wrapper = tc.tool, tc.command, tc.wrapper
		require.Nil(t, inst.SandboxForkOptions(nil, ""), "%q", tc.command)
		require.Same(t, given, inst.SandboxForkOptions(given, ""), "%q", tc.command)
	}
	inst := NewInstance("worker", t.TempDir())
	inst.Tool, inst.Command = "claude", "/opt/bin/claude-gw"
	got := inst.SandboxForkOptions(given, "img")
	require.NotNil(t, got.ForkSandbox)
	require.Nil(t, given.ForkSandbox, "the caller's options are not mutated")
}
