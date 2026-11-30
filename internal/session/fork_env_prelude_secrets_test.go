package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #3359 with #3360: a fork's first start gets the launch path's own env
// prelude, so a "secret:NAME" ref reaches the forked process exactly as it
// reaches a normally launched one: the value is in the process env, never on
// the command line or left on disk, and the secret (last layer) beats a lower
// layer's value for the same key. The prelude is built once, at start, so the
// one-time secret launch file is not written when the fork is created and is
// not consumed by a first copy before a second copy re-runs lower layers.
func TestFork_SecretRefsMatchNormalLaunch(t *testing.T) {
	skipIfNoTmuxBinary(t)
	stub, dumpDir := envDumpStub(t)
	envFile := filepath.Join(t.TempDir(), "shell.env")
	if err := os.WriteFile(envFile, []byte("export FORK_SEC_KEY=lower-plain\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const value = "fork-group-SECRET-7d1e"
	store := secretsUseConfig(t, &UserConfig{
		Shell:  ShellSettings{EnvFiles: []string{envFile}},
		Claude: ClaudeSettings{Command: stub},
		Groups: map[string]GroupSettings{
			"work": {Claude: GroupClaudeSettings{Env: map[string]string{"FORK_SEC_KEY": "secret:forkgrp"}}},
		},
	})
	secretsSet(t, store, "forkgrp", value)

	src := newForkSource(t)
	src.GroupPath = "work"
	forked, cmdStr, err := src.CreateForkedInstanceForTool("fork-sec", "", nil)
	if err != nil {
		t.Fatalf("CreateForkedInstanceForTool: %v", err)
	}
	if strings.Contains(cmdStr, value) || strings.Contains(forked.Command, value) {
		t.Fatalf("fork command carries the secret:\n%s", cmdStr)
	}
	// Nothing holds the value before the fork starts: a fork that is created
	// but never started leaves no launch file behind.
	secretsRequireNoCopyOnDisk(t, store, value)

	forkEnv := startForEnv(t, forked, dumpDir)

	launch := NewInstance("fork-sec", forked.ProjectPath)
	launch.GroupPath = forked.GroupPath
	launch.Tool = forked.Tool
	launchEnv := startForEnv(t, launch, dumpDir)

	if launchEnv["FORK_SEC_KEY"] != value {
		t.Fatalf("test setup: normal launch FORK_SEC_KEY = %q, want the secret", launchEnv["FORK_SEC_KEY"])
	}
	if forkEnv["FORK_SEC_KEY"] != value {
		t.Fatalf("fork FORK_SEC_KEY = %q, want the secret (normal launch has it)", forkEnv["FORK_SEC_KEY"])
	}
	if paneCmd := forked.GetTmuxSession().Command; strings.Contains(paneCmd, value) {
		t.Errorf("fork pane start command carries the secret")
	}
	if n := strings.Count(forked.GetTmuxSession().Command, "source '"+envFile+"'"); n != 1 {
		t.Errorf("fork start command sources the shell env file %d times, want once (one prelude)", n)
	}
	secretsRequireNoCopyOnDisk(t, store, value)
}
