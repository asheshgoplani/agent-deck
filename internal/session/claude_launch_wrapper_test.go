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
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			inst := NewInstance("Team's $(echo injected)", t.TempDir())
			inst.Tool, inst.Command, inst.GroupPath = tc.tool, tc.name, "gw"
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
			// A persisted command may still use the home shorthand.
			inst.Command = prefix + "/wrap-claude"
			out, err = exec.Command("bash", "-c", inst.buildClaudeResumeCommand()).CombinedOutput()
			require.NoError(t, err, "%s", out)
			argv, err := os.ReadFile(record)
			require.NoError(t, err)
			require.Contains(t, string(argv), inst.ClaudeSessionID)
		})
	}
}

func TestClaudeLaunchWrapperRelativeFork(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	for _, relative := range []string{"./wrap-claude", "bin/wrap-claude"} {
		t.Run(relative, func(t *testing.T) {
			source, target := t.TempDir(), t.TempDir()
			for _, dir := range []string{source, target} {
				binary := filepath.Join(dir, relative)
				require.NoError(t, os.MkdirAll(filepath.Dir(binary), 0700))
				writeRecordingWrapper(t, binary, filepath.Join(dir, "argv"))
			}
			inst := NewInstance("worker", source)
			inst.Tool, inst.Command = "claude", relative
			start := exec.Command("bash", "-c", inst.buildClaudeCommand(inst.Command))
			start.Dir = source
			out, err := start.CombinedOutput()
			require.NoError(t, err, "%s", out)
			require.NotEmpty(t, inst.ClaudeSessionID)
			inst.ClaudeDetectedAt = time.Now()
			child, fork, err := inst.CreateForkedInstanceWithOptions("child", "", &ClaudeOptions{WorkDir: target})
			require.NoError(t, err)
			out, err = exec.Command("bash", "-c", fork).CombinedOutput()
			require.NoError(t, err, "%s", out)
			require.NoFileExists(t, filepath.Join(target, "argv"))
			argv, err := os.ReadFile(filepath.Join(source, "argv"))
			require.NoError(t, err)
			require.Contains(t, string(argv), "--resume\n"+inst.ClaudeSessionID+"\n")
			require.Contains(t, inst.Command, filepath.Join(source, relative))
			require.Equal(t, inst.Command, child.Command)
			// Pre-upgrade rows can still hold the original relative spelling.
			inst.Command = relative
			legacy, _, err := inst.CreateForkedInstanceWithOptions("legacy", "", &ClaudeOptions{WorkDir: target})
			require.NoError(t, err)
			require.Equal(t, child.Command, legacy.Command)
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

// A relative wrapper is resolved by the OS: `..` after a directory symlink
// leaves the symlink's target, it is not folded away lexically first.
func TestClaudeLaunchWrapperSymlinkParent(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	source, realDir, target := t.TempDir(), t.TempDir(), t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(realDir, "bin"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(realDir, "bin"), filepath.Join(source, "link")))
	for _, dir := range []string{source, realDir, target} {
		writeRecordingWrapper(t, filepath.Join(dir, "wrap-claude"), filepath.Join(dir, "argv"))
	}
	const relative = "link/../wrap-claude"
	inst := NewInstance("worker", source)
	inst.Tool, inst.Command = "claude", relative
	start := exec.Command("bash", "-c", inst.buildClaudeCommand(relative))
	start.Dir = source
	out, err := start.CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.NoFileExists(t, filepath.Join(source, "argv"), "bound to a different executable")
	require.FileExists(t, filepath.Join(realDir, "argv"))
	// The stored path is absolute, so it runs the same file from anywhere.
	stored := inst.Command
	require.NoError(t, os.Remove(filepath.Join(realDir, "argv")))
	again := exec.Command("bash", "-c", stored)
	again.Dir = target
	out, err = again.CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.FileExists(t, filepath.Join(realDir, "argv"), "stored %s", stored)
	require.NoFileExists(t, filepath.Join(source, "argv"))
	require.NoFileExists(t, filepath.Join(target, "argv"))
	require.NoError(t, os.Remove(filepath.Join(realDir, "argv")))
	inst.ClaudeDetectedAt = time.Now()
	// A saved row that predates path binding resolves the same way on fork.
	inst.Command = relative
	child, fork, err := inst.CreateForkedInstanceWithOptions("child", "", &ClaudeOptions{WorkDir: target})
	require.NoError(t, err)
	require.Equal(t, stored, child.Command)
	out, err = exec.Command("bash", "-c", fork).CombinedOutput()
	require.NoError(t, err, "%s", out)
	argv, err := os.ReadFile(filepath.Join(realDir, "argv"))
	require.NoError(t, err)
	require.Contains(t, string(argv), "--resume\n"+inst.ClaudeSessionID+"\n")
	require.NoFileExists(t, filepath.Join(source, "argv"))
	require.NoFileExists(t, filepath.Join(target, "argv"))
}

// The stored wrapper path keeps directory symlinks: repointing one later is
// followed by the next restart, as the shell would.
func TestClaudeLaunchWrapperSymlinkRepoint(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	source, v1, v2 := t.TempDir(), t.TempDir(), t.TempDir()
	for _, dir := range []string{v1, v2} {
		writeRecordingWrapper(t, filepath.Join(dir, "wrap-claude"), filepath.Join(dir, "argv"))
	}
	require.NoError(t, os.Symlink(v1, filepath.Join(source, "bin")))
	inst := NewInstance("worker", source)
	inst.Tool, inst.Command = "claude", "bin/wrap-claude"
	start := exec.Command("bash", "-c", inst.buildClaudeCommand(inst.Command))
	start.Dir = source
	out, err := start.CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.FileExists(t, filepath.Join(v1, "argv"))
	require.NoError(t, os.Remove(filepath.Join(v1, "argv")))
	require.NoError(t, os.Remove(filepath.Join(source, "bin")))
	require.NoError(t, os.Symlink(v2, filepath.Join(source, "bin")))
	inst.ClaudeDetectedAt = time.Now()
	restart := exec.Command("bash", "-c", inst.buildClaudeResumeCommand())
	restart.Dir = t.TempDir()
	out, err = restart.CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.NoFileExists(t, filepath.Join(v1, "argv"), "restart ran the old symlink target; stored %s", inst.Command)
	require.FileExists(t, filepath.Join(v2, "argv"), "stored %s", inst.Command)
}

// Only one plain word whose file name contains "claude" is a managed
// wrapper (it gets a session id and the launch options). Everything else runs
// as written.
func TestClaudeLaunchWrapperOneWordOnly(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	for _, tc := range []struct {
		command, wrapper string
		managed          bool
	}{
		{"wrap-claude", "", true},
		{"/opt/bin/claude-gw", "", true},
		{"./bin/wrap-claude", "", true},
		{"~/bin/wrap-claude", "", true},
		{"$HOME/bin/wrap-claude", "", true},
		{"${HOME}/bin/wrap-claude", "", true},
		{"My-Claude.sh", "", true},
		{"wrap-claude", "{command} --gateway A", false},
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
	inst.Tool, inst.Command = "claude", "./wrap-claude"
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
