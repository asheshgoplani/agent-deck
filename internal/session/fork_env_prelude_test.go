package session

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// #3359: `session fork` started a Claude fork with a command that had none
// of the env prelude (buildEnvSourceCommand) every other Claude launch gets,
// so a fork never sourced [claude].env_file, [shell].env_files, the group,
// tool or conductor env. A host that authenticates Claude through
// CLAUDE_CODE_OAUTH_TOKEN exported by such a file got an unauthenticated
// fork. These tests Start() a fork and a normally launched session of the
// same shape in the test tmux server, with [claude].command pointing at a
// stub that dumps its environment, and require the two environments to match.

// envDumpStub writes an executable stub `claude` that writes its environment,
// one VAR=value per line, to <dir>/<AGENTDECK_INSTANCE_ID>.env and exits.
// It returns the stub path and the dump dir.
func envDumpStub(t *testing.T) (string, string) {
	t.Helper()
	binDir := t.TempDir()
	dumpDir := t.TempDir()
	stub := filepath.Join(binDir, "claude-env-dump")
	script := "#!/bin/sh\nenv > " + shellQuote(dumpDir) + "/\"$AGENTDECK_INSTANCE_ID\".env.tmp && mv " +
		shellQuote(dumpDir) + "/\"$AGENTDECK_INSTANCE_ID\".env.tmp " + shellQuote(dumpDir) + "/\"$AGENTDECK_INSTANCE_ID\".env\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatalf("write claude stub: %v", err)
	}
	return stub, dumpDir
}

// startForEnv starts inst in the test tmux server and returns the
// environment the stub saw.
func startForEnv(t *testing.T, inst *Instance, dumpDir string) map[string]string {
	t.Helper()
	return startForEnvWith(t, inst, dumpDir, inst.Start)
}

func startForEnvWith(t *testing.T, inst *Instance, dumpDir string, start func() error) map[string]string {
	t.Helper()
	t.Cleanup(func() { _ = inst.Kill() })
	if err := start(); err != nil {
		t.Fatalf("Start(%s): %v", inst.Title, err)
	}
	dump := filepath.Join(dumpDir, inst.ID+".env")
	deadline := time.Now().Add(10 * time.Second)
	var data []byte
	for {
		var err error
		if data, err = os.ReadFile(dump); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("claude stub never ran for %s: %v", inst.Title, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	env := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			env[k] = v
		}
	}
	return env
}

// forkEnvPerSession lists variables whose value is per spawn by design: the
// instance id and title, the identity file named after the id, the
// conversation id and shell bookkeeping.
var forkEnvPerSession = map[string]bool{
	"AGENTDECK_INSTANCE_ID":   true,
	"AGENTDECK_IDENTITY_FILE": true,
	"AGENTDECK_TITLE":         true,
	"CLAUDE_SESSION_ID":       true,
	// Issue #3603: every launch gets its own token; both carry one.
	"AGENTDECK_LAUNCH_TOKEN": true,
	"TMUX":                   true,
	"TMUX_PANE":              true,
	"PWD":                    true,
	"OLDPWD":                 true,
	"SHLVL":                  true,
	"_":                      true,
}

func TestFork_EnvMatchesNormalLaunch(t *testing.T) {
	cases := []struct {
		name   string
		config func(home, stub string) string
		setup  func(t *testing.T)
		tool   string
		title  string
		group  string
		want   map[string]string
	}{
		{
			name: "claude env_file token, shell env_files, group env",
			config: func(home, stub string) string {
				return "[shell]\nenv_files = [" + tomlQuote(filepath.Join(home, "shell.env")) + "]\n" +
					"[claude]\ncommand = " + tomlQuote(stub) + "\nenv_file = " + tomlQuote(filepath.Join(home, "claude-token.env")) + "\n" +
					"[groups.\"work\".claude]\nenv = { GROUP_ONLY = \"group-value\" }\n"
			},
			title: "fork-test",
			group: "work",
			tool:  "claude",
			want: map[string]string{
				"CLAUDE_CODE_OAUTH_TOKEN": "token-from-env-file",
				"SHELL_FILE_VAR":          "from-shell-env-files",
				"GROUP_ONLY":              "group-value",
			},
		},
		{
			name: "custom claude-compatible tool env",
			config: func(home, stub string) string {
				return "[claude]\ncommand = " + tomlQuote(stub) + "\n[tools.myclaude]\ncommand = \"claude\"\ncompatible_with = \"claude\"\n" +
					"env = { TOOL_ONLY = \"tool-value\" }\n"
			},
			title: "fork-test",
			tool:  "myclaude",
			want:  map[string]string{"TOOL_ONLY": "tool-value"},
		},
		{
			name:   "conductor env",
			config: func(home, stub string) string { return "[claude]\ncommand = " + tomlQuote(stub) + "\n" },
			setup: func(t *testing.T) {
				if err := SetupConductor("forkenv", "default", false, false, "", "", "", "",
					map[string]string{"CONDUCTOR_ONLY": "conductor-value"}, ""); err != nil {
					t.Fatalf("setup conductor: %v", err)
				}
			},
			title: "conductor-forkenv",
			tool:  "claude",
			want:  map[string]string{"CONDUCTOR_ONLY": "conductor-value"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := withIsolatedHomeAndConfig(t, "")
			writeFile := func(name, body string) {
				if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0o600); err != nil {
					t.Fatalf("write %s: %v", name, err)
				}
			}
			writeFile("claude-token.env", "export CLAUDE_CODE_OAUTH_TOKEN=token-from-env-file\n")
			writeFile("shell.env", "export SHELL_FILE_VAR=from-shell-env-files\n")
			stub, dumpDir := envDumpStub(t)
			writeFile(filepath.Join(".agent-deck", "config.toml"), tc.config(home, stub))
			ClearUserConfigCache()
			if tc.setup != nil {
				tc.setup(t)
			}
			src := newForkSource(t)
			src.Tool = tc.tool
			src.GroupPath = tc.group
			forked, cmdStr, err := src.CreateForkedInstanceForTool(tc.title, "", nil)
			if err != nil {
				t.Fatalf("CreateForkedInstanceForTool: %v", err)
			}
			if !strings.Contains(cmdStr, "exec "+claudeExecEnvPrefix(forked)+stub+" ") {
				t.Fatalf("test setup: fork does not exec the stub:\n%s", cmdStr)
			}
			forkEnv := startForEnv(t, forked, dumpDir)

			launch := NewInstance(tc.title, forked.ProjectPath)
			launch.GroupPath = forked.GroupPath
			launch.Tool = forked.Tool
			launch.Account = forked.Account
			launchEnv := startForEnv(t, launch, dumpDir)

			for k, v := range tc.want {
				if launchEnv[k] != v {
					t.Fatalf("test setup: normal launch env %s = %q, want %q", k, launchEnv[k], v)
				}
				if forkEnv[k] != v {
					t.Errorf("fork env %s = %q, want %q (normal launch has it)\nfork cmd: %s", k, forkEnv[k], v, cmdStr)
				}
			}
			var diff []string
			for k, v := range launchEnv {
				if !forkEnvPerSession[k] && forkEnv[k] != v {
					diff = append(diff, "launch "+k+"="+v+" fork="+forkEnv[k])
				}
			}
			for k, v := range forkEnv {
				if _, ok := launchEnv[k]; !ok && !forkEnvPerSession[k] {
					diff = append(diff, "fork only "+k+"="+v)
				}
			}
			sort.Strings(diff)
			if len(diff) > 0 {
				t.Errorf("fork env differs from normal launch env:\n  %s\nfork cmd: %s", strings.Join(diff, "\n  "), cmdStr)
			}
			if _, ok := forkEnv["AGENTDECK_IDENTITY_FILE"]; ok != (launchEnv["AGENTDECK_IDENTITY_FILE"] != "") {
				t.Errorf("AGENTDECK_IDENTITY_FILE present in fork = %v, in launch = %v", ok, launchEnv["AGENTDECK_IDENTITY_FILE"] != "")
			}
		})
	}
}

// TestFork_StartWithMessageEnvHasPrelude: StartWithMessage has its own fork
// branch (an empty message still takes it; a real one waits for a prompt
// the stub never shows); a fork started through it gets the prelude too.
func TestFork_StartWithMessageEnvHasPrelude(t *testing.T) {
	home := withIsolatedHomeAndConfig(t, "")
	tokenFile := filepath.Join(home, "claude-token.env")
	if err := os.WriteFile(tokenFile, []byte("export CLAUDE_CODE_OAUTH_TOKEN=token-from-env-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stub, dumpDir := envDumpStub(t)
	if err := os.WriteFile(filepath.Join(home, ".agent-deck", "config.toml"),
		[]byte("[claude]\ncommand = "+tomlQuote(stub)+"\nenv_file = "+tomlQuote(tokenFile)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()

	forked, _, err := newForkSource(t).CreateForkedInstanceForTool("fork-msg", "", nil)
	if err != nil {
		t.Fatalf("CreateForkedInstanceForTool: %v", err)
	}
	env := startForEnvWith(t, forked, dumpDir, func() error { return forked.StartWithMessage("") })
	if env["CLAUDE_CODE_OAUTH_TOKEN"] != "token-from-env-file" {
		t.Fatalf("fork started with a message: CLAUDE_CODE_OAUTH_TOKEN = %q, want the env_file's token", env["CLAUDE_CODE_OAUTH_TOKEN"])
	}
}
