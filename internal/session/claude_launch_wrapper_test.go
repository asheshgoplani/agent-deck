package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

// A selector that already names this conversation (or a conversation by name)
// is the wrapper's own: a restart runs the wrapper as written and never
// appends a second, competing conversation selector.
func TestClaudeLaunchWrapperRestartSelector(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	dir := t.TempDir()
	record := filepath.Join(dir, "argv")
	wrapper := filepath.Join(dir, "wrap-claude")
	writeRecordingWrapper(t, wrapper, record)
	const id = "aaaabbbb-cccc-4000-8000-111122223333"
	for _, selector := range []string{"-r " + id, "-r" + id} {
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

// requireResumes checks argv is prefix, then exactly one selector naming id.
func requireResumes(t *testing.T, argv, prefix []string, id string) {
	t.Helper()
	require.GreaterOrEqual(t, len(argv), len(prefix)+2, "%q", argv)
	require.Equal(t, prefix, argv[:len(prefix)], "%q", argv)
	require.Contains(t, []string{"--resume", "--session-id"}, argv[len(prefix)], "%q", argv)
	require.Equal(t, id, argv[len(prefix)+1], "%q", argv)
	for _, arg := range argv[len(prefix)+2:] {
		require.NotContains(t, []string{"--resume", "--session-id", "-r", "-c", "--continue", "--fork-session", "--name"}, arg, "%q", argv)
	}
}

// A relative wrapper with a stale selector is anchored at the session folder,
// so the restart runs it even after a cd (a conversation moved to a worktree).
func TestClaudeLaunchWrapperSelectorDriftRelative(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	dir, elsewhere := t.TempDir(), t.TempDir()
	record := filepath.Join(dir, "argv")
	writeRecordingWrapper(t, filepath.Join(dir, "wrap-claude"), record)
	const old = "aaaabbbb-cccc-4000-8000-111122223333"
	const current = "aaaabbbb-cccc-4000-8000-444455556666"
	inst := NewInstance("worker", dir)
	inst.Tool, inst.Command = "claude", "./wrap-claude --resume "+old
	inst.ClaudeSessionID = current
	inst.markClaudeSessionIDVerified()
	cmd := inst.buildClaudeResumeCommand()
	require.Equal(t, "./wrap-claude --resume "+old, inst.Command, "the stored command is unchanged")
	run := exec.Command("bash", "-c", "cd "+shellQuote(elsewhere)+" && "+cmd)
	out, err := run.CombinedOutput()
	require.NoError(t, err, "%s", out)
	requireResumes(t, readArgv(t, record), []string{}, current)
}

// A wrapper's --fork-session belongs to its first start. Once the session owns
// the child conversation, restarts resume that child through the wrapper.
func TestClaudeLaunchWrapperForkSelectorIsOneShot(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	dir := t.TempDir()
	record := filepath.Join(dir, "argv")
	wrapper := filepath.Join(dir, "wrap-claude")
	writeRecordingWrapper(t, wrapper, record)
	const parent = "aaaabbbb-cccc-4000-8000-111122223333"
	const child = "aaaabbbb-cccc-4000-8000-444455556666"
	for _, selector := range []string{
		"--resume " + parent + " --fork-session",
		"--fork-session -r " + parent,
		"--session-id " + child + " --resume " + parent + " --fork-session",
	} {
		t.Run(selector, func(t *testing.T) {
			inst := NewInstance("worker", dir)
			inst.Tool, inst.Command = "claude", wrapper+" --gateway A "+selector
			inst.ClaudeSessionID = child
			inst.markClaudeSessionIDVerified()
			cmd := inst.buildClaudeResumeCommand()
			require.NotContains(t, cmd, "--fork-session")
			require.NotContains(t, cmd, parent)
			requireResumes(t, runRecorded(t, cmd, record), []string{"--gateway", "A"}, child)
		})
	}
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

// When a wrapper's explicit id no longer names the session's verified
// conversation, the restart keeps the wrapper and replaces only its selector.
func TestClaudeLaunchWrapperSelectorDrift(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	dir := t.TempDir()
	record := filepath.Join(dir, "argv")
	wrapper := filepath.Join(dir, "wrap-claude")
	writeRecordingWrapper(t, wrapper, record)
	const old = "aaaabbbb-cccc-4000-8000-111122223333"
	const current = "aaaabbbb-cccc-4000-8000-444455556666"
	for _, selector := range []string{"--resume " + old, "--resume=" + old, "-r " + old, "-r" + old, "--session-id " + old} {
		t.Run(selector, func(t *testing.T) {
			inst := NewInstance("worker", dir)
			inst.Tool, inst.Command = "claude", wrapper+" --gateway 'team A' "+selector+" --verbose"
			inst.ClaudeSessionID = current
			inst.markClaudeSessionIDVerified()
			cmd := inst.buildClaudeResumeCommand()
			require.Contains(t, cmd, wrapper, "the wrapper must still run")
			require.NotContains(t, cmd, old)
			argv := runRecorded(t, cmd, record)
			// The selector is replaced where it stood.
			requireResumes(t, argv, []string{"--gateway", "team A"}, current)
			require.Equal(t, "--verbose", argv[len(argv)-1], "%q", argv)
			// An unverified id is still refused: a fresh conversation, same wrapper.
			inst.markClaudeSessionIDFromDiskScan(current)
			cmd = inst.buildClaudeResumeCommand()
			require.Contains(t, cmd, wrapper)
			require.NotContains(t, cmd, old)
			require.NotContains(t, cmd, current)
		})
	}
}

// -c, --continue and the bare picker pick "the latest conversation in this
// folder", which can be another session's. Once the session owns a verified
// conversation, a restart resumes that one through the wrapper instead.
func TestClaudeLaunchWrapperContinueResumesOwnID(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	dir := t.TempDir()
	record := filepath.Join(dir, "argv")
	wrapper := filepath.Join(dir, "wrap-claude")
	writeRecordingWrapper(t, wrapper, record)
	const id = "aaaabbbb-cccc-4000-8000-111122223333"
	for _, selector := range []string{"-c", "--continue", "-r", "--resume", "-c --verbose"} {
		t.Run(selector, func(t *testing.T) {
			inst := NewInstance("worker", dir)
			inst.Tool, inst.Command = "claude", wrapper+" --gateway A "+selector
			inst.ClaudeSessionID = id
			inst.markClaudeSessionIDVerified()
			requireResumes(t, runRecorded(t, inst.buildClaudeResumeCommand(), record), []string{"--gateway", "A"}, id)
		})
	}
}

// A custom wrapper that ran as written at its first start keeps every one of
// its arguments on restart: agent-deck supplies only the conversation
// selector, never the configured launch options. In particular a wrapper
// started without the permission bypass never gains it on restart.
func TestClaudeLaunchWrapperRestartAddsNoLaunchOptions(t *testing.T) {
	const dangerous = "--dangerously-skip-permissions"
	const id = "aaaabbbb-cccc-4000-8000-444455556666"
	const old = "aaaabbbb-cccc-4000-8000-111122223333"
	for _, args := range []string{
		"--gateway A -c",
		"--gateway A --resume " + old,
		"--gateway A --resume " + old + " --fork-session",
		"--gateway A",
		"--gateway A -- 'initial prompt'",
	} {
		t.Run(args, func(t *testing.T) {
			withIsolatedHomeAndConfig(t, "")
			dir := t.TempDir()
			record := filepath.Join(dir, "argv")
			wrapper := filepath.Join(dir, "wrap-claude")
			writeRecordingWrapper(t, wrapper, record)
			inst := NewInstance("worker", dir)
			inst.Tool, inst.Command = "claude", wrapper+" "+args
			require.NoError(t, inst.SetClaudeOptions(&ClaudeOptions{Model: "managed-model", SkipPermissions: true}))
			start := runRecorded(t, inst.buildClaudeCommand(inst.Command), record)
			require.NotContains(t, start, dangerous)
			require.NotContains(t, start, "managed-model")

			inst.ClaudeSessionID = id
			inst.markClaudeSessionIDVerified()
			cmd := inst.buildClaudeResumeCommand()
			require.NotContains(t, cmd, dangerous)
			argv := runRecorded(t, cmd, record)
			require.NotContains(t, argv, dangerous, "%q", argv)
			require.NotContains(t, argv, "managed-model", "%q", argv)
			require.Contains(t, argv, id, "%q", argv)

			// A refused id starts a fresh conversation: same rule.
			inst.markClaudeSessionIDFromDiskScan(id)
			cmd = inst.buildClaudeResumeCommand()
			require.NotContains(t, cmd, dangerous)
			argv = runRecorded(t, cmd, record)
			require.NotContains(t, argv, dangerous, "%q", argv)
			require.NotContains(t, argv, "managed-model", "%q", argv)
		})
	}
}

// The replacement selector goes where the wrapper's own stood, or before
// "--": after it Claude reads every word as prompt text.
func TestClaudeLaunchWrapperSelectorBeforeEndOfOptions(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	dir := t.TempDir()
	record := filepath.Join(dir, "argv")
	wrapper := filepath.Join(dir, "wrap-claude")
	writeRecordingWrapper(t, wrapper, record)
	const id = "aaaabbbb-cccc-4000-8000-444455556666"
	const old = "aaaabbbb-cccc-4000-8000-111122223333"
	for _, args := range []string{
		"--gateway A -c -- 'initial prompt'",
		"--gateway A --resume " + old + " -- 'initial prompt'",
		"--gateway A -- 'initial prompt'",
		"--gateway A -- -c",
	} {
		t.Run(args, func(t *testing.T) {
			inst := NewInstance("worker", dir)
			inst.Tool, inst.Command = "claude", wrapper+" "+args
			inst.ClaudeSessionID = id
			inst.markClaudeSessionIDVerified()
			argv := runRecorded(t, inst.buildClaudeResumeCommand(), record)
			boundary := slices.Index(argv, "--")
			require.Positive(t, boundary, "%q", argv)
			requireResumes(t, argv[:boundary], []string{"--gateway", "A"}, id)
			_, operand, _ := strings.Cut(args, " -- ")
			want := []string{"initial prompt"}
			if operand == "-c" {
				want = []string{"-c"}
			}
			require.Equal(t, want, argv[boundary+1:], "%q", argv)
		})
	}
}

// A conversation named instead of numbered is a selector like an id: a fork
// by name is made once, and a restart resumes the session's own conversation.
func TestClaudeLaunchWrapperNamedSelectorResumesOwnID(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	dir := t.TempDir()
	record := filepath.Join(dir, "argv")
	wrapper := filepath.Join(dir, "wrap-claude")
	writeRecordingWrapper(t, wrapper, record)
	const id = "aaaabbbb-cccc-4000-8000-444455556666"
	for _, selector := range []string{
		"--resume 'Parent work' --fork-session",
		"--fork-session -r parent-work",
		"--resume=parent-work --fork-session",
		"-r some-name",
	} {
		t.Run(selector, func(t *testing.T) {
			inst := NewInstance("worker", dir)
			inst.Tool, inst.Command = "claude", wrapper+" --gateway A "+selector
			inst.ClaudeSessionID = id
			inst.markClaudeSessionIDVerified()
			argv := runRecorded(t, inst.buildClaudeResumeCommand(), record)
			require.NotContains(t, argv, "--fork-session", "%q", argv)
			requireResumes(t, argv, []string{"--gateway", "A"}, id)
		})
	}
}

// An unquoted brace expansion is the shell's: the word runs as written and is
// never bound to a literal path. Quoted or escaped braces are literal.
func TestClaudeLaunchWrapperBraceExpansion(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	dir := t.TempDir()
	record := filepath.Join(dir, "argv")
	wrapper := filepath.Join(dir, "wrap-claude")
	writeRecordingWrapper(t, wrapper, record)
	writeRecordingWrapper(t, wrapper+"-backup", record)
	command := wrapper + "{,-backup}"
	require.Equal(t, wrapper+"-backup", runRecorded(t, command, record)[0], "bash expands the word")
	require.Empty(t, ClaudeLaunchWrapper("claude", command))
	inst := NewInstance("worker", dir)
	inst.Tool, inst.Command = "claude", command
	built := inst.buildClaudeCommand(command)
	require.Equal(t, command, inst.Command, "a shell-dependent wrapper word must stay unbound")
	require.Equal(t, wrapper+"-backup", runRecorded(t, built, record)[0])
	for _, word := range []string{`a'{b,c}'`, `a"{b,c}"`, `a\{b,c}`} {
		require.False(t, wrapperNeedsShell(word), word)
	}
	require.True(t, wrapperNeedsShell("a{b,c}"))
}
