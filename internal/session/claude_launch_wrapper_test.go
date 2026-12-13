package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/shellwords"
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

// requireSelector checks argv is before, one selector naming id, then after.
func requireSelector(t *testing.T, argv, before []string, id string, after []string) {
	t.Helper()
	require.Len(t, argv, len(before)+2+len(after), "%q", argv)
	want := append(append(append([]string{}, before...), argv[len(before)], id), after...)
	require.Contains(t, []string{"--resume", "--session-id"}, argv[len(before)], "%q", argv)
	require.Equal(t, want, argv)
}

const (
	wrapperDangerous = "--dangerously-skip-permissions"
	wrapperOwnID     = "aaaabbbb-cccc-4000-8000-444455556666"
	wrapperOtherID   = "aaaabbbb-cccc-4000-8000-111122223333"
)

// newRecordedWrapperSession is a session whose custom command is wrapper plus
// args, with managed launch options a restart must never add to it.
func newRecordedWrapperSession(t *testing.T, args string) (inst *Instance, wrapper, record string) {
	t.Helper()
	withIsolatedHomeAndConfig(t, "")
	dir := t.TempDir()
	record = filepath.Join(dir, "argv")
	wrapper = filepath.Join(dir, "wrap-claude")
	writeRecordingWrapper(t, wrapper, record)
	inst = NewInstance("worker", dir)
	inst.Tool, inst.Command = "claude", strings.TrimSpace(wrapper+" "+args)
	require.NoError(t, inst.SetClaudeOptions(&ClaudeOptions{Model: "managed-model", SkipPermissions: true}))
	return inst, wrapper, record
}

func requireNoLaunchOptions(t *testing.T, cmd string, argv []string) {
	t.Helper()
	require.NotContains(t, cmd, wrapperDangerous)
	require.NotContains(t, argv, wrapperDangerous, "%q", argv)
	require.NotContains(t, argv, "managed-model", "%q", argv)
}

// restartStates sets the three states a restart can find the conversation in.
var restartStates = map[string]func(inst *Instance){
	"verified": func(inst *Instance) {
		inst.ClaudeSessionID = wrapperOwnID
		inst.markClaudeSessionIDVerified()
	},
	"refused": func(inst *Instance) { inst.markClaudeSessionIDFromDiskScan(wrapperOwnID) },
	"empty":   func(inst *Instance) {},
}

// A wrapper whose own top-level arguments (before "--") hold an exact
// conversation token owns its continuity: every restart runs it exactly as
// written, with nothing added, replaced, moved or removed.
func TestClaudeLaunchWrapperOwnSelectorRunsVerbatim(t *testing.T) {
	for _, args := range []string{
		"--gateway A --resume " + wrapperOtherID,
		"--gateway A --resume=" + wrapperOtherID,
		"--gateway A -r " + wrapperOtherID,
		"--gateway A --session-id " + wrapperOtherID,
		"--gateway A --session-id=" + wrapperOtherID,
		"--gateway A --session-id " + wrapperOwnID,
		"--gateway A -c",
		"--gateway A --continue --verbose",
		"--gateway A -r",
		"--gateway A --resume " + wrapperOtherID + " --fork-session",
		// Codex rereview4 #2: an early --fork-session moved the replacement
		// ahead of the wrapper's own options.
		"--fork-session --gateway B --resume 'Parent work'",
		"--gateway A --resume parent-work -- 'initial prompt'",
	} {
		for state, set := range restartStates {
			t.Run(state+"/"+args, func(t *testing.T) {
				inst, _, record := newRecordedWrapperSession(t, args)
				want, ok := shellwords.SplitSimple(args)
				require.True(t, ok)
				set(inst)
				cmd := inst.buildClaudeResumeCommand()
				require.True(t, strings.HasSuffix(cmd, inst.Command), "%s", cmd)
				argv := runRecorded(t, cmd, record)
				require.Equal(t, want, argv, "the wrapper must run exactly as written")
				requireNoLaunchOptions(t, cmd, argv)
			})
		}
	}
}

// Only exact whole tokens are conversation selectors. A wrapper option that
// merely starts like one is the wrapper's own and is never dropped or
// replaced (Codex rereview4 #1: `-read-only` was read as `-r ead-only` and
// replaced by the session id, removing a restriction on restart).
func TestClaudeLaunchWrapperSelectorLookalikesKeepArgs(t *testing.T) {
	for _, args := range []string{
		"-read-only",
		"--gateway A -read-only",
		"-rc",
		"-r" + wrapperOtherID,
		"-cx",
		"--resume-later",
		"--continued",
		"--session-idx",
		"--fork-sessions",
		"--no-resume",
	} {
		t.Run(args, func(t *testing.T) {
			inst, _, record := newRecordedWrapperSession(t, args)
			want, ok := shellwords.SplitSimple(args)
			require.True(t, ok)
			first := runRecorded(t, inst.buildClaudeCommand(inst.Command), record)
			require.Equal(t, want, first, "first start runs the command as written")

			restartStates["verified"](inst)
			cmd := inst.buildClaudeResumeCommand()
			argv := runRecorded(t, cmd, record)
			requireSelector(t, argv, want, wrapperOwnID, nil)
			requireNoLaunchOptions(t, cmd, argv)

			// A refused id: a fresh conversation, same wrapper, same args.
			inst.markClaudeSessionIDFromDiskScan(wrapperOwnID)
			cmd = inst.buildClaudeResumeCommand()
			argv = runRecorded(t, cmd, record)
			require.NotEqual(t, wrapperOwnID, inst.ClaudeSessionID)
			requireSelector(t, argv, want, inst.ClaudeSessionID, nil)
			requireNoLaunchOptions(t, cmd, argv)
		})
	}
}

// Without its own selector a wrapper gets `--resume <own id>` (or
// --session-id for a conversation with no data yet) immediately before the
// first "--", or at the end. A selector-like operand after "--" is the
// wrapper's own text (Codex rereview4 #3: `-- --fork-session` was classified
// as a baked fork and the wrapper was replaced by the managed command).
func TestClaudeLaunchWrapperSelectorBeforeEndOfOptions(t *testing.T) {
	for _, tc := range []struct {
		args          string
		before, after []string
	}{
		{"--gateway A", []string{"--gateway", "A"}, nil},
		{"--gateway A -- 'initial prompt'", []string{"--gateway", "A"}, []string{"--", "initial prompt"}},
		{"--gateway A -- -c", []string{"--gateway", "A"}, []string{"--", "-c"}},
		{"-- --fork-session", nil, []string{"--", "--fork-session"}},
		{"--gateway A -- --session-id " + wrapperOtherID, []string{"--gateway", "A"}, []string{"--", "--session-id", wrapperOtherID}},
		{"--gateway A -- --resume x -- y", []string{"--gateway", "A"}, []string{"--", "--resume", "x", "--", "y"}},
	} {
		t.Run(tc.args, func(t *testing.T) {
			inst, _, record := newRecordedWrapperSession(t, tc.args)
			restartStates["verified"](inst)
			cmd := inst.buildClaudeResumeCommand()
			argv := runRecorded(t, cmd, record)
			requireSelector(t, argv, tc.before, wrapperOwnID, tc.after)
			requireNoLaunchOptions(t, cmd, argv)
		})
	}
}

// A leading env and assignments are part of a plain argv.
func TestClaudeLaunchWrapperEnvPrefixRestart(t *testing.T) {
	withIsolatedHomeAndConfig(t, "")
	dir := t.TempDir()
	record := filepath.Join(dir, "argv")
	wrapper := filepath.Join(dir, "wrap-claude")
	writeRecordingWrapper(t, wrapper, record)
	inst := NewInstance("worker", dir)
	inst.Tool, inst.Command = "claude", "env FOO=1 "+wrapper+" --gateway A -- 'p q'"
	require.NoError(t, inst.SetClaudeOptions(&ClaudeOptions{Model: "managed-model", SkipPermissions: true}))
	restartStates["verified"](inst)
	cmd := inst.buildClaudeResumeCommand()
	argv := runRecorded(t, cmd, record)
	requireSelector(t, argv, []string{"--gateway", "A"}, wrapperOwnID, []string{"--", "p q"})
	requireNoLaunchOptions(t, cmd, argv)
}

// A command that is not a plain argv (sh -c, bash -c) restarts in main's
// shape: the command as written with the selector appended. Its words are
// never scanned for selectors (Claude rereview4: bash's own -c was read as
// --continue and replaced, so `bash --session-id ...` failed to start).
func TestClaudeLaunchWrapperShellCommandRestarts(t *testing.T) {
	for _, tc := range []struct {
		name, form string
		forwards   bool // "$@" passes the appended selector to the wrapper
	}{
		{"bash-forward", `bash -c '%s --gateway A "$@"' wrap`, true},
		{"sh-forward", `sh -c '%s --gateway A "$@"' wrap`, true},
		{"doc-remote-control", `bash -c 'exec %s remote-control --name X'`, false},
	} {
		for state, set := range restartStates {
			t.Run(tc.name+"/"+state, func(t *testing.T) {
				withIsolatedHomeAndConfig(t, "")
				dir := t.TempDir()
				record := filepath.Join(dir, "argv")
				wrapper := filepath.Join(dir, "wrap-claude")
				writeRecordingWrapper(t, wrapper, record)
				inst := NewInstance("worker", dir)
				inst.Tool = "claude"
				inst.Command = strings.Replace(tc.form, "%s", wrapper, 1)
				require.NoError(t, inst.SetClaudeOptions(&ClaudeOptions{Model: "managed-model", SkipPermissions: true}))
				set(inst)
				cmd := inst.buildClaudeResumeCommand()
				require.Contains(t, cmd, inst.Command+" --")
				out, err := exec.Command("bash", "-c", cmd).CombinedOutput()
				require.NoError(t, err, "restart must start: %s", out)
				argv := readArgv(t, record)
				requireNoLaunchOptions(t, cmd, argv)
				if tc.forwards {
					requireSelector(t, argv, []string{"--gateway", "A"}, inst.ClaudeSessionID, nil)
				} else {
					require.Equal(t, []string{"remote-control", "--name", "X"}, argv)
				}
			})
		}
	}
}

func TestWrapperOwnsConversation(t *testing.T) {
	for args, want := range map[string]bool{
		"w --resume x": true, "w --resume=x": true, "w -r": true, "w -r x": true,
		"w --continue": true, "w -c": true, "w --session-id x": true,
		"w --session-id=x": true, "w --fork-session": true,
		"w -read-only": false, "w -rx": false, "w -cr": false, "w --resumex": false,
		"w --continue=x": false, "w --fork-session=x": false, "w": false,
		"w -- --resume x": false, "w --gateway A -- -c": false,
	} {
		words, ok := shellwords.SplitSimple(args)
		require.True(t, ok)
		require.Equal(t, want, wrapperOwnsConversation(words), args)
	}
}

func TestPlainWrapperArgv(t *testing.T) {
	for command, want := range map[string]bool{
		"wrap --gateway A":             true,
		"FOO=1 wrap -- 'p q'":          true,
		"env -i FOO=1 wrap":            true,
		"~/bin/wrap -r":                true,
		"bash -c 'claude'":             false,
		"/bin/sh -c 'claude \"$@\"' x": false,
		"env FOO=1 zsh -c claude":      false,
		"wrap $FLAGS":                  false,
		"wrap *.md":                    false,
		"wrap{,-b}":                    false,
		"wrap | tee log":               false,
		"wrap; date":                   false,
		"FOO=1":                        false,
	} {
		_, _, ok := plainWrapperArgv(command)
		require.Equal(t, want, ok, command)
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
