package ui

import (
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
		child, err := completeFork(source, "child", "", forkToggles{Sandbox: true}, opts, "", "", false, deps)
		require.NoError(t, err)
		require.True(t, child.IsSandboxed())
		cmd := child.Command + "\n" + child.ForkStartCommand
		require.NotContains(t, cmd, source.Command, "sandboxed fork inherited the host wrapper")
		require.NotContains(t, cmd, "--append-system-prompt-file")
		require.Contains(t, cmd, "--resume "+source.ClaudeSessionID+" --fork-session")
		if opts != nil {
			require.Nil(t, opts.ForkSandbox, "the caller's options must not be mutated")
		}
	}
	// An unsandboxed fork still keeps the source's gateway.
	child, err := completeFork(source, "plain", "", forkToggles{}, nil, "", "", false, deps)
	require.NoError(t, err)
	require.Equal(t, source.Command, child.Command)
}
