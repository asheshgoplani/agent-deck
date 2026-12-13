package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/stretchr/testify/require"
)

// A sandboxed TUI fork must be built for the container, as the CLI fork is:
// it never inherits a host wrapper path (or a host identity file).
func TestCompleteFork_SandboxedClaudeExcludesHostWrapper(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	source := session.NewInstanceWithTool("source", t.TempDir(), "claude")
	source.Command = "/host/wrap-claude"
	source.ClaudeSessionID = "aaaabbbb-cccc-4000-8000-111122223333"
	source.ClaudeDetectedAt = time.Now()
	deps := defaultForkInstanceDeps()
	deps.startInstance = func(*session.Instance) error { return nil } // no tmux
	for _, opts := range []*session.ClaudeOptions{nil, {WorkDir: t.TempDir()}} {
		var before session.ClaudeOptions
		if opts != nil {
			before = *opts
		}
		child, err := completeFork(source, "child", "", forkToggles{Sandbox: true}, opts, "", "", false, deps)
		require.NoError(t, err)
		require.True(t, child.IsSandboxed())
		cmd := child.Command + "\n" + child.ForkStartCommand
		require.NotContains(t, cmd, source.Command, "sandboxed fork inherited the host wrapper")
		require.NotContains(t, cmd, "--append-system-prompt-file")
		require.Contains(t, cmd, "--resume "+source.ClaudeSessionID+" --fork-session")
		if opts != nil {
			require.Equal(t, before, *opts, "the caller's options must not be mutated")
		}
	}
	// An unsandboxed fork still keeps the source's gateway.
	child, err := completeFork(source, "plain", "", forkToggles{}, nil, "", "", false, deps)
	require.NoError(t, err)
	require.Equal(t, source.Command, child.Command)
}

// A sandboxed TUI fork of a command that is not a one-word absolute Claude
// wrapper is built exactly as on main: with the caller's options (nil stays
// nil) and no sandbox, which is applied afterwards.
func TestCompleteFork_SandboxedNonManagedBuildsAsOnMain(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	deps := defaultForkInstanceDeps()
	deps.startInstance = func(*session.Instance) error { return nil } // no tmux
	for _, command := range []string{"", "wrap-claude --gateway A", "bin/wrap-claude", "wrap-claude"} {
		source := session.NewInstanceWithTool("source", t.TempDir(), "claude")
		source.Command = command
		source.ClaudeSessionID = "aaaabbbb-cccc-4000-8000-111122223333"
		source.ClaudeDetectedAt = time.Now()
		for _, opts := range []*session.ClaudeOptions{nil, {WorkDir: t.TempDir()}} {
			child, err := completeFork(source, "child", "", forkToggles{Sandbox: true}, opts, "", "", false, deps)
			require.NoError(t, err)
			require.True(t, child.IsSandboxed())
			if opts == nil {
				require.Nil(t, child.GetClaudeOptions(), "%q: stored an options snapshot main does not store", command)
			}
			twin, _, err := source.CreateForkedInstanceForToolUnder("child", "", opts, session.ForkParent{})
			require.NoError(t, err)
			norm := func(s string) string {
				s = strings.ReplaceAll(s, twin.ID, child.ID)
				return strings.ReplaceAll(s, twin.ClaudeSessionID, child.ClaudeSessionID)
			}
			require.Equal(t, norm(twin.Command+"\n"+twin.ForkStartCommand), child.Command+"\n"+child.ForkStartCommand, "%q", command)
			require.Contains(t, child.Command+child.ForkStartCommand, "--append-system-prompt-file ")
		}
	}
}
