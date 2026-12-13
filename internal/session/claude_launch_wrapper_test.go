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
		{"claude", "wrap-claude team's $(echo injected)"},
		{"gateway", "proxy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withIsolatedHomeAndConfig(t, `
[groups.gw.claude]
command = "other-wrapper"
[tools.gateway]
compatible_with = "claude"
command = "proxy"
`)
			dir := t.TempDir()
			record := filepath.Join(dir, "argv")
			binary := filepath.Join(dir, tc.name)
			writeRecordingWrapper(t, binary, record)
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			inst := NewInstance("Team's $(echo injected)", t.TempDir())
			inst.Tool, inst.Command, inst.GroupPath = tc.tool, tc.name, "gw"
			if strings.Contains(tc.name, " ") {
				inst.Command = binary
			}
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
			require.NotEmpty(t, child.Command)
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
	} {
		inst := &Instance{Tool: tc.tool, Command: tc.command}
		cmd := inst.buildClaudeCommand(tc.command)
		require.True(t, strings.HasSuffix(cmd, tc.command), "%s", cmd)
		require.Empty(t, inst.ClaudeSessionID)
	}
}
