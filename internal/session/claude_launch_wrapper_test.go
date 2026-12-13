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
	for _, relative := range []string{"./wrap-claude", "bin/wrap-claude", "./wrap-claude with space"} {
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

func TestClaudeLaunchWrapperExplicitSelector(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	dir := t.TempDir()
	record := filepath.Join(dir, "argv")
	wrapper := filepath.Join(dir, "wrap-claude")
	writeRecordingWrapper(t, wrapper, record)
	const id = "aaaabbbb-cccc-4000-8000-111122223333"
	for _, flag := range []string{"--session-id", "--resume", "-r"} {
		t.Run(flag, func(t *testing.T) {
			inst := NewInstance("worker", dir)
			inst.Tool, inst.Command = "claude", wrapper+" --gateway 'team A' "+flag+" "+id
			if flag == "-r" {
				// Start adopts only the long forms; a restart sees the bound id.
				inst.ClaudeSessionID = id
				inst.markClaudeSessionIDVerified()
			}
			// Start adopts valid explicit selectors before it chooses a builder.
			if flag != "-r" {
				inst.ensureClaudeSessionIDFromDisk()
			}
			require.Equal(t, id, inst.ClaudeSessionID)
			cmd := inst.buildClaudeResumeCommand()
			require.Contains(t, cmd, wrapper)
			out, err := exec.Command("bash", "-c", cmd).CombinedOutput()
			require.NoError(t, err, "%s", out)
			argv, err := os.ReadFile(record)
			require.NoError(t, err)
			require.Equal(t, "--gateway\nteam A\n"+flag+"\n"+id+"\n", string(argv))
			inst.markClaudeSessionIDFromDiskScan(id)
			require.NotContains(t, inst.buildClaudeResumeCommand(), id, "unverified selectors must still be refused")
		})
	}
}

// Every selector a wrapper carries is its own: a restart runs the wrapper as
// written and never appends a second, competing conversation selector.
func TestClaudeLaunchWrapperRestartSelector(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	dir := t.TempDir()
	record := filepath.Join(dir, "argv")
	wrapper := filepath.Join(dir, "wrap-claude")
	writeRecordingWrapper(t, wrapper, record)
	const id = "aaaabbbb-cccc-4000-8000-111122223333"
	for _, selector := range []string{"-r " + id, "-r" + id, "-r", "-c", "--continue", "-r some-name"} {
		t.Run(selector, func(t *testing.T) {
			inst := NewInstance("worker", dir)
			inst.Tool, inst.Command = "claude", wrapper+" --gateway A "+selector
			inst.ClaudeSessionID = id
			inst.markClaudeSessionIDVerified()
			cmd := inst.buildClaudeResumeCommand()
			require.True(t, strings.HasSuffix(cmd, inst.Command), "%s", cmd)
			if err := os.Remove(record); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			out, err := exec.Command("bash", "-c", cmd).CombinedOutput()
			require.NoError(t, err, "%s", out)
			argv, err := os.ReadFile(record)
			require.NoError(t, err)
			require.Equal(t, "--gateway\nA\n"+strings.ReplaceAll(selector, " ", "\n")+"\n", string(argv))
			// An unverified id is still refused, never resumed through the wrapper.
			inst.markClaudeSessionIDFromDiskScan(id)
			require.NotContains(t, inst.buildClaudeResumeCommand(), inst.Command)
		})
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

func readArgv(t *testing.T, record string) []string {
	t.Helper()
	data, err := os.ReadFile(record)
	require.NoError(t, err)
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func runRecorded(t *testing.T, cmd, record string) []string {
	t.Helper()
	if err := os.Remove(record); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	out, err := exec.Command("bash", "-c", cmd).CombinedOutput()
	require.NoError(t, err, "%s", out)
	return readArgv(t, record)
}

// Wrapper words that need the shell (variables, command substitution) run
// as written: they are neither bound to a literal path nor persisted.
func TestClaudeLaunchWrapperShellExpansion(t *testing.T) {
	home := withIsolatedHomeAndConfig(t, "")
	wrapDir := filepath.Join(home, "w")
	require.NoError(t, os.MkdirAll(wrapDir, 0o700))
	record := filepath.Join(home, "argv")
	writeRecordingWrapper(t, filepath.Join(wrapDir, "wrap-claude"), record)
	writeRecordingWrapper(t, filepath.Join(wrapDir, "wrap-claude-x"), record)
	t.Setenv("WRAPDIR", wrapDir)
	t.Setenv("WRAPSUFFIX", "x")
	t.Setenv("PATH", wrapDir+":"+os.Getenv("PATH"))
	const id = "aaaabbbb-cccc-4000-8000-111122223333"
	for _, command := range []string{
		"$WRAPDIR/wrap-claude", "${WRAPDIR}/wrap-claude", `"$WRAPDIR"/wrap-claude`,
		"$HOME/w/wrap-claude-$WRAPSUFFIX", "wrap-claude-$WRAPSUFFIX", "$(printf %s \"$WRAPDIR\")/wrap-claude",
	} {
		t.Run(command, func(t *testing.T) {
			require.Empty(t, ClaudeLaunchWrapper("claude", command))
			inst := NewInstance("worker", t.TempDir())
			inst.Tool, inst.Command = "claude", command
			runRecorded(t, inst.buildClaudeCommand(inst.Command), record)
			require.Equal(t, command, inst.Command, "a shell-dependent wrapper must not be rewritten")
			inst.ClaudeSessionID = id
			inst.markClaudeSessionIDVerified()
			argv := runRecorded(t, inst.buildClaudeResumeCommand(), record)
			require.Contains(t, argv, id)
			require.Equal(t, command, inst.Command)
		})
	}
}
