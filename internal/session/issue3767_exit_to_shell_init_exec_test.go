package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Issue #3767: with exit_to_shell on, wrapExitToShell stripped the first exec
// in the launch command. An exec in [shell].init_script (`exec 3>FILE`, to
// keep a file descriptor open) comes before the agent's launcher, so it was
// the one stripped: the agent lost fd 3, and claude's own `exec env ...`
// launcher stayed, so the pane closed instead of falling back to the shell.
//
// These run the wrapped pane command through bash with a fake agent that
// writes to fd 3 and the fake $SHELL from exitToShellFakeEnv.
func TestExitToShell_InitScriptExecKeptForAgent(t *testing.T) {
	cases := []struct {
		tool, bin string
		build     func(*Instance) string
	}{
		{"claude", "claude", func(i *Instance) string { return i.buildClaudeCommand("claude") }},
		{"antigravity", "agy", func(i *Instance) string {
			return i.buildAntigravityLaunchCommand(i.buildAntigravityResumeCommand())
		}},
		// A prompt over the inline limit is staged: its read goes in front
		// of the env prelude.
		{"codex", "codex", func(i *Instance) string {
			cmd, _ := i.buildCodexCommandWithPrompt("codex", largeSpawnPrompt())
			return cmd
		}},
	}
	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			exitToShellTestEnv(t)
			dir := t.TempDir()
			fd3 := filepath.Join(dir, "fd3.out")
			oldCache := userConfigCache
			t.Cleanup(func() { userConfigCache = oldCache })
			userConfigCache = &UserConfig{Shell: ShellSettings{InitScript: "exec 3>" + fd3}}

			inst := NewInstanceWithTool("e2s-init-exec-"+tc.tool, dir, tc.tool)
			inst.ExitToShell = boolPtr(true)
			wrapped := inst.wrapExitToShell(tc.build(inst))

			env := exitToShellFakeEnv(t, tc.bin)
			agent := "#!/bin/sh\necho \"AGENT_RAN\"\necho FD3_OK >&3\nexit 0\n"
			bin := strings.SplitN(strings.TrimPrefix(env[0], "PATH="), ":", 2)[0]
			if err := os.WriteFile(filepath.Join(bin, tc.bin), []byte(agent), 0o755); err != nil {
				t.Fatal(err)
			}
			out := runPaneCommand(t, wrapped, dir, env)

			if !strings.Contains(out, "AGENT_RAN") {
				t.Fatalf("%s did not run, output:\n%s\ncommand:\n%s", tc.tool, out, wrapped)
			}
			if got, _ := os.ReadFile(fd3); !strings.Contains(string(got), "FD3_OK") {
				t.Fatalf("init_script's fd 3 was not open for %s, output:\n%s\ncommand:\n%s", tc.tool, out, wrapped)
			}
			if !strings.Contains(out, "SHELL_FALLBACK -i") {
				t.Fatalf("pane did not fall back to a shell after %s exited, output:\n%s\ncommand:\n%s", tc.tool, out, wrapped)
			}
		})
	}
}

// A recorded prelude the command does not start with belongs to another
// build. The command is left as it is: no exec is stripped by guesswork.
func TestExitToShell_PreludeMismatchLeavesCommandUnchanged(t *testing.T) {
	exitToShellTestEnv(t)

	inst := NewInstanceWithTool("e2s-mismatch", t.TempDir(), "claude")
	inst.ExitToShell = boolPtr(true)
	inst.envPrelude = "exec 3>/tmp/other && "

	raw := "exec 4>/tmp/x && exec env claude"
	if got := inst.wrapExitToShell(raw); got != raw {
		t.Fatalf("mismatched prelude must leave the command unchanged.\n raw: %s\n got: %s", raw, got)
	}
}
