package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestClaudeLaunchWrapper(t *testing.T) {
	for _, tc := range []struct{ tool, name string }{
		{"claude", "wrap-claude"},
		{"gateway", "wrap-claude-gw"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withIsolatedHomeAndConfig(t, `
[groups.gw.claude]
command = "other-wrapper"
[tools.gateway]
compatible_with = "claude"
command = "wrap-claude-gw"
`)
			dir := t.TempDir()
			record := filepath.Join(dir, "argv")
			binary := filepath.Join(dir, tc.name)
			writeRecordingWrapper(t, binary, record)
			inst := NewInstance("Team's $(echo injected)", t.TempDir())
			inst.Tool, inst.Command, inst.GroupPath = tc.tool, binary, "gw"
			require.NoError(t, inst.SetClaudeOptions(&ClaudeOptions{Model: "m1", Effort: "high"}))
			inst.ExtraArgs = []string{"--verbose"}
			inst.StartupQuery = "what's $(echo injected)?"
			cmd := inst.buildClaudeCommand(inst.Command)
			require.NotEmpty(t, inst.ClaudeSessionID, "wrapper launch must bind a conversation")
			out, err := exec.Command("bash", "-c", cmd).CombinedOutput()
			require.NoError(t, err, "%s", out)
			data, err := os.ReadFile(record)
			require.NoError(t, err)
			identity, err := inst.IdentityFilePath()
			require.NoError(t, err)
			require.FileExists(t, identity)
			require.Equal(t, []string{
				"--session-id", inst.ClaudeSessionID, "--model", "m1", "--effort", "high",
				"--name", inst.Title, "--append-system-prompt-file", identity, "--verbose", "--", inst.StartupQuery,
			}, strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"))
			// PostStartSync stamps the id after reading it from the pane.
			inst.ClaudeDetectedAt = time.Now()
			require.True(t, inst.CanFork())
			child, fork, err := inst.CreateForkedInstance("child", "")
			require.NoError(t, err)
			require.Contains(t, fork, "--resume "+inst.ClaudeSessionID+" --fork-session")
			require.Equal(t, fork, child.consumeForkStartCommand())
			out, err = exec.Command("bash", "-c", fork).CombinedOutput()
			require.NoError(t, err, "%s", out)
			data, err = os.ReadFile(record)
			require.NoError(t, err)
			require.Contains(t, string(data), "--session-id\n"+child.ClaudeSessionID+"\n--resume\n"+inst.ClaudeSessionID+"\n--fork-session\n")
			restart := child.buildClaudeResumeCommand()
			require.Equal(t, binary, child.Command)
			require.Contains(t, restart, child.Command)
			require.Contains(t, restart, child.ClaudeSessionID)
			require.NotContains(t, restart, inst.ClaudeSessionID)
			require.NotContains(t, restart, "--fork-session")
		})
	}
}

func TestClaudeLaunchWrapperPassthrough(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	for _, tc := range []struct{ tool, command string }{
		{"shell", "wrap-claude"},
		{"claude", "tail -f ~/.claude/log"},
		{"claude", "/opt/claude/tools/unrelated"},
		{"claude", "cd project && exec claude"},
		{"claude", "wrap-claude --session-id existing"},
		{"claude", "wrap-claude --resume parent --fork-session"},
		{"claude", "wrap-claude --gateway A"},
		{"claude", "env FOO=1 wrap-claude"},
		{"claude", "'wrap-claude'"},
		{"claude", "~user/wrap-claude"},
		{"claude", "$WRAPDIR/wrap-claude"},
		{"claude", "wrap-claude{,-beta}"},
		{"gateway", "proxy"},
	} {
		inst := &Instance{Tool: tc.tool, Command: tc.command}
		cmd := inst.buildClaudeCommand(tc.command)
		require.True(t, strings.HasSuffix(cmd, tc.command), "%s", cmd)
		require.Empty(t, inst.ClaudeSessionID)
	}
}

func TestClaudeLaunchWrapperHome(t *testing.T) {
	home := withIsolatedHomeAndConfig(t, "")
	record := filepath.Join(home, "argv")
	writeRecordingWrapper(t, filepath.Join(home, "wrap-claude"), record)
	for _, prefix := range []string{"~", "$HOME", "${HOME}"} {
		t.Run(prefix, func(t *testing.T) {
			inst := NewInstance("worker", t.TempDir())
			inst.Tool, inst.Command = "claude", prefix+"/wrap-claude"
			cmd := inst.buildClaudeCommand(inst.Command)
			out, err := exec.Command("bash", "-c", cmd).CombinedOutput()
			require.NoError(t, err, "%s", out)
			require.NotEmpty(t, inst.ClaudeSessionID)
			require.Equal(t, prefix+"/wrap-claude", inst.Command, "Command is never rewritten")
			out, err = exec.Command("bash", "-c", inst.buildClaudeResumeCommand()).CombinedOutput()
			require.NoError(t, err, "%s", out)
			argv, err := os.ReadFile(record)
			require.NoError(t, err)
			require.Contains(t, string(argv), inst.ClaudeSessionID)
		})
	}
}

func TestClaudeLaunchWrapperOperators(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	for _, raw := range []string{"wrap-claude;date", "wrap-claude&&date", "wrap-claude|cat", "wrap-claude>out", "wrap-claude&"} {
		inst := &Instance{Tool: "claude", Command: raw}
		cmd := inst.buildClaudeCommand(raw)
		require.True(t, strings.HasSuffix(cmd, raw), "%s", cmd)
		require.Empty(t, inst.ClaudeSessionID)
	}
}

// Only one plain absolute word whose file name contains "claude" is a
// managed wrapper (it gets a session id and the launch options). Everything else runs
// as written.
func TestClaudeLaunchWrapperOneWordOnly(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	for _, tc := range []struct {
		command, wrapper string
		managed          bool
	}{
		{"wrap-claude", "", false},
		{"/opt/bin/claude-gw", "", true},
		{"/opt/bin/My-Claude.sh", "", true},
		{"./bin/wrap-claude", "", false},
		{"~/bin/wrap-claude", "", true},
		{"$HOME/bin/wrap-claude", "", true},
		{"${HOME}/bin/wrap-claude", "", true},
		{"My-Claude.sh", "", false},
		{"/opt/bin/wrap-claude", "{command} --gateway A", false},
		{"/opt/claude/unrelated", "", false},
		{"wrap-claude --gateway A", "", false},
		{"wrap-claude ", "", false},
		{"'wrap-claude'", "", false},
		{`"wrap-claude"`, "", false},
		{`wrap\-claude`, "", false},
		{"$WRAPDIR/wrap-claude", "", false},
		{"${WRAPDIR}/wrap-claude", "", false},
		{"wrap-claude-$X", "", false},
		{"`which wrap-claude`", "", false},
		{"$(which wrap-claude)", "", false},
		{"wrap-claude|cat", "", false},
		{"wrap-claude;date", "", false},
		{"wrap-claude&", "", false},
		{"wrap-claude>out", "", false},
		{"wrap-claude<in", "", false},
		{"wrap-claude*", "", false},
		{"wrap-claude?", "", false},
		{"wrap-claude[1]", "", false},
		{"wrap-claude{,-beta}", "", false},
		{"~user/wrap-claude", "", false},
		{"~wrap-claude", "", false},
		{"CLAUDE=1", "", false},
		{"-claude", "", false},
		{"wrap-claude\tx", "", false},
	} {
		t.Run(tc.command+"|"+tc.wrapper, func(t *testing.T) {
			inst := NewInstance("worker", t.TempDir())
			inst.Tool, inst.Command, inst.Wrapper = "claude", tc.command, tc.wrapper
			require.NoError(t, inst.SetClaudeOptions(&ClaudeOptions{Model: "managed-model"}))
			cmd := inst.buildClaudeCommand(inst.Command)
			if !tc.managed {
				require.Empty(t, inst.ClaudeSessionID, "%s", cmd)
				require.True(t, strings.HasSuffix(cmd, tc.command), "%s", cmd)
				require.Equal(t, tc.command, inst.Command)
				return
			}
			require.NotEmpty(t, inst.ClaudeSessionID, "%s", cmd)
			require.Contains(t, cmd, "--model managed-model")
		})
	}
}

// Restart fresh gives a one-word wrapper exactly its first launch's options:
// the same command but for the new conversation id.
func TestClaudeLaunchWrapperFreshRestartMatchesFirstLaunch(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "wrap-claude")
	writeRecordingWrapper(t, wrapper, filepath.Join(dir, "argv"))
	inst := NewInstance("worker", dir)
	inst.Tool, inst.Command = "claude", wrapper
	require.NoError(t, inst.SetClaudeOptions(&ClaudeOptions{Model: "managed-model", SkipPermissions: true}))
	first := inst.buildClaudeCommand(inst.Command)
	firstID := inst.ClaudeSessionID
	require.Contains(t, first, wrapper+" --session-id")
	require.Contains(t, first, "--dangerously-skip-permissions")
	fresh := inst.buildClaudeLaunchCommand(inst.Command, "", true)
	require.NotEqual(t, firstID, inst.ClaudeSessionID)
	require.Equal(t, first, strings.ReplaceAll(fresh, inst.ClaudeSessionID, firstID))
	require.Equal(t, wrapper, inst.Command, "the wrapper is kept")
}
