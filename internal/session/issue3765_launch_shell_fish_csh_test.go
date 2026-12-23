package session

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3765: with launch_shell on and fish, csh or tcsh as $SHELL, no
// launch reached its agent. fish stopped at the POSIX setup (`unset` is not a
// fish command) and tcsh refuses -l together with -c.
//
// Where the shells come from: the stub-* variants run everywhere, so CI always
// covers the two refusals above. The others run the real binaries from PATH
// (fish, tcsh, tcsh under the name csh as on macOS, and Debian's bsd-csh) and
// skip when one is missing. Set AGENTDECK_REQUIRE_LAUNCH_SHELLS=1 to turn a
// missing binary into a failure.
type foreignLaunchShell struct {
	name   string
	lookup string // real binary to find on PATH; empty for a stub
	as     string // name the shell is started under
	stub   string
	login  bool // reads its login startup file for this launch
}

const (
	stubShellHead = `#!/bin/bash
export FROM_LOGIN=yes FROM_RC=yes
echo start >> "$STARTS"
flags=
while [[ $1 == -* ]]; do
  if [[ $1 == -c ]]; then script=$2; shift 2; break; fi
  flags+=$1; shift
done
[[ -n $script ]] || exit 0
`
	stubFish = stubShellHead + `if [[ $script == *"unset "* ]]; then echo "unset: command not found" >&2; exit 127; fi
script=${script//'$argv[1]'/'$1'}
eval "$script"
`
	stubTcsh = stubShellHead + `if [[ $flags == *l* ]]; then echo "Unknown option: -l" >&2; exit 1; fi
eval "$script"
`
)

var foreignLaunchShells = []foreignLaunchShell{
	{name: "stub-fish", as: "fish", stub: stubFish, login: true},
	{name: "stub-csh", as: "csh", stub: stubTcsh, login: true},
	{name: "stub-tcsh", as: "tcsh", stub: stubTcsh, login: true},
	{name: "fish", lookup: "fish", as: "fish", login: true},
	{name: "tcsh", lookup: "tcsh", as: "tcsh", login: true},
	{name: "tcsh-as-csh", lookup: "tcsh", as: "csh", login: true},
	// bsd-csh has no argv[0] login convention with -c; it reads ~/.cshrc only.
	{name: "bsd-csh", lookup: "bsd-csh", as: "csh"},
}

// install makes the shell $SHELL and writes startup files that export
// FROM_LOGIN and FROM_RC and add one line to $STARTS per shell started.
func (s foreignLaunchShell) install(t *testing.T) (starts string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), s.as)
	if s.lookup == "" {
		require.NoError(t, os.WriteFile(path, []byte(s.stub), 0o700))
	} else {
		real, err := exec.LookPath(s.lookup)
		if err != nil {
			if os.Getenv("AGENTDECK_REQUIRE_LAUNCH_SHELLS") == "1" {
				t.Fatalf("%s is required but not installed: %v", s.lookup, err)
			}
			t.Skipf("%s not installed", s.lookup)
		}
		require.NoError(t, os.Symlink(real, path))
	}
	starts = filepath.Join(t.TempDir(), "starts")
	t.Setenv("SHELL", path)
	t.Setenv("STARTS", starts)
	t.Setenv("TERM", "xterm")
	home := os.Getenv("HOME")
	if s.as == "fish" {
		conf := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "fish")
		require.NoError(t, os.MkdirAll(conf, 0o700))
		writeInstructions(t, conf, "config.fish",
			"set -gx FROM_RC yes\nstatus is-login; and set -gx FROM_LOGIN yes\necho start >> $STARTS\n")
		return starts
	}
	writeInstructions(t, home, ".cshrc", "setenv FROM_RC yes\necho start >> $STARTS\n")
	writeInstructions(t, home, ".login", "setenv FROM_LOGIN yes\n")
	return starts
}

// Text that looks like a hand-off or a staged read. It must reach the agent
// as data and must not change how the launch is wrapped.
const foreignShellDecoy = `it's "$argv[1]" ! $HOME; exec bash -c "$1"
if ! IFS= read -r _ad_codex_override < /nope; _ad_prompt=$(command -p cat < /nope)`

type foreignShellTool struct {
	tool, bin string
	hooks     bool // its setup unsets CLAUDE_JOB_DIR
	prompt    bool // build embeds the prompt in the command
	build     func(t *testing.T, i *Instance, prompt string) string
}

var foreignShellTools = []foreignShellTool{
	{"claude", "claude", true, false, func(_ *testing.T, i *Instance, _ string) string {
		return i.buildClaudeCommand("claude")
	}},
	{"codex", "codex", true, true, func(t *testing.T, i *Instance, prompt string) string {
		cmd, embedded := i.buildCodexCommandWithPrompt("codex", prompt)
		require.True(t, embedded)
		return cmd
	}},
	{"antigravity", "agy", true, true, func(t *testing.T, i *Instance, prompt string) string {
		cmd, embedded := i.buildAntigravityCommandWithPrompt(prompt)
		require.True(t, embedded)
		return i.buildAntigravityLaunchCommand(cmd)
	}},
	{"opencode", "opencode", false, false, func(_ *testing.T, i *Instance, _ string) string {
		return i.buildOpenCodeCommand("opencode")
	}},
}

func foreignShellInstance(t *testing.T, tool string, exitToShell bool) *Instance {
	t.Helper()
	t.Setenv("CODEX_HOME", t.TempDir())
	envFile := writeInstructions(t, t.TempDir(), "shell.env", "export FROM_ENVFILE='a b'\n")
	withConfig(t, &UserConfig{Shell: ShellSettings{
		EnvFiles:   []string{envFile},
		InitScript: `export FROM_INIT="${FROM_NOWHERE:-from init}"; unset FROM_PARENT`,
	}})
	return &Instance{
		ID: "issue3765-" + tool, Tool: tool, Title: foreignShellDecoy, ProjectPath: t.TempDir(),
		LaunchShell: boolPtr(true), ExitToShell: boolPtr(exitToShell),
	}
}

func TestLaunchShell_FishAndCshStartEveryAgent(t *testing.T) {
	for _, shell := range foreignLaunchShells {
		for _, tool := range foreignShellTools {
			for _, exitToShell := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/exit_to_shell=%v", shell.name, tool.tool, exitToShell), func(t *testing.T) {
					bin := remoteTestEnv(t)
					starts := shell.install(t)
					t.Setenv("CLAUDE_JOB_DIR", "/nope")
					t.Setenv("FROM_PARENT", "set")
					record := filepath.Join(t.TempDir(), "record")
					t.Setenv("RECORD", record)
					require.NoError(t, os.WriteFile(filepath.Join(bin, tool.bin), []byte(`#!/bin/sh
{ printf '%s|' "$FROM_LOGIN" "$FROM_RC" "$FROM_INIT" "$FROM_ENVFILE" "${FROM_PARENT-unset}" "${CLAUDE_JOB_DIR-unset}"
  env | grep -c '^_AD_'; printf '%s\0' "$@"; } > "$RECORD"
`), 0o700))

					inst := foreignShellInstance(t, tool.tool, exitToShell)
					prepared, _, err := inst.prepareCommand(tool.build(t, inst, foreignShellDecoy))
					require.NoError(t, err)
					_ = os.Remove(record) // a builder may probe the binary

					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					run := exec.CommandContext(ctx, "bash", "-c", prepared)
					run.Dir = inst.ProjectPath
					out, runErr := run.CombinedOutput()

					got, err := os.ReadFile(record)
					if err != nil {
						t.Fatalf("%s never started under %s: %v\n%s", tool.tool, shell.name, runErr, out)
					}
					require.NoError(t, runErr, "%s", out)
					env, args, _ := strings.Cut(string(got), "\n")
					login, jobDir := "", "/nope"
					if shell.login {
						login = "yes"
					}
					if tool.hooks {
						jobDir = "unset"
					}
					require.Equal(t, login+"|yes|from init|a b|unset|"+jobDir+"|0", env)
					if tool.prompt {
						require.Contains(t, args, foreignShellDecoy, "the prompt must reach the agent unchanged")
					}

					shells, err := os.ReadFile(starts)
					require.NoError(t, err)
					want := 1
					if exitToShell {
						want = 2
					}
					require.Equal(t, want, strings.Count(string(shells), "start\n"),
						"the login shell starts once, and again only for exit_to_shell")
				})
			}
		}
	}
}

// Under tmux the agent must own the terminal and must not ignore a signal it
// handles with launch_shell off: interactive shells ignore job-control
// signals, and an ignored signal survives exec.
func TestLaunchShell_FishAndCshAgentOwnsPane(t *testing.T) {
	skipIfNoTmuxBinary(t)
	run := func(t *testing.T, bin string, launchShell bool) (ignored uint64) {
		record := filepath.Join(t.TempDir(), "record")
		t.Setenv("RECORD", record)
		require.NoError(t, os.WriteFile(filepath.Join(bin, "claude"), []byte(`#!/bin/sh
sig=$(sed -n 's/^SigIgn:[[:space:]]*//p' /proc/self/status 2>/dev/null)
echo ready > "$RECORD.ready"
IFS= read -r line
echo "${sig:-0} typed=$line" > "$RECORD.tmp" && mv "$RECORD.tmp" "$RECORD"
`), 0o700))
		inst := foreignShellInstance(t, "claude", false)
		inst.LaunchShell = boolPtr(launchShell)
		prepared, _, err := inst.prepareCommand(inst.buildClaudeCommand("claude"))
		require.NoError(t, err)

		sock := fmt.Sprintf("ad-3765-%d-%d", os.Getpid(), time.Now().UnixNano()%1_000_000_000)
		ts := tmux.NewSession("pane", inst.ProjectPath)
		ts.SocketName = sock
		ts.RunCommandAsInitialProcess = true
		ts.OptionOverrides = map[string]string{"remain-on-exit": "on"}
		t.Cleanup(func() {
			_ = ts.Kill()
			_ = exec.Command("tmux", "-L", sock, "kill-server").Run()
		})
		require.NoError(t, ts.Start(prepared))
		wait := func(path string) []byte {
			for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				if data, err := os.ReadFile(path); err == nil {
					return data
				}
			}
			pane, _ := exec.Command("tmux", "-L", sock, "capture-pane", "-t", ts.Name, "-p").CombinedOutput()
			t.Fatalf("claude never got to %s, pane:\n%s", filepath.Base(path), pane)
			return nil
		}
		wait(record + ".ready")
		require.NoError(t, exec.Command("tmux", "-L", sock, "send-keys", "-t", ts.Name, "hello", "Enter").Run())
		var typed string
		_, err = fmt.Sscanf(string(wait(record)), "%x typed=%s", &ignored, &typed)
		require.NoError(t, err)
		require.Equal(t, "hello", typed)
		return ignored
	}
	for _, shell := range foreignLaunchShells {
		t.Run(shell.name, func(t *testing.T) {
			bin := remoteTestEnv(t)
			shell.install(t)
			direct := run(t, bin, false)
			require.Zero(t, run(t, bin, true)&^direct, "the login shell left extra signals ignored")
		})
	}
}

// A prompt too long for tmux's command line is staged under these shells too:
// bash reads it, so the reason to keep it inline is gone.
func TestLaunchShell_FishAndCshLongPrompt(t *testing.T) {
	for _, shell := range foreignLaunchShells {
		t.Run(shell.name, func(t *testing.T) {
			bin := remoteTestEnv(t)
			shell.install(t)
			record := remoteHarnessRecorder(t, bin, "agy")
			inst := foreignShellInstance(t, "antigravity", false)
			prompt := largeSpawnPrompt()
			cmd, embedded := inst.buildAntigravityCommandWithPrompt(prompt)
			require.True(t, embedded)
			prepared, _, err := inst.prepareCommand(inst.buildAntigravityLaunchCommand(cmd))
			require.NoError(t, err)
			require.Less(t, len(prepared), tmuxCommandLimitBytes)
			got := runLaunch(t, prepared, record, t.TempDir())
			require.Contains(t, got.args, "--prompt-interactive="+prompt)
		})
	}
}
