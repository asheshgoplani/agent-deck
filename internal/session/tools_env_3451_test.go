package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// Issue #3451: a tool defined in [tools.*] started without
// AGENTDECK_INSTANCE_ID and AGENTDECK_PROFILE in its process environment.
// They reached the tmux session only after the pane had started, which a
// running process never sees. These tests run the built launch command in a
// real shell and read the environment the tool process gets.

// writeToolsEnvConfig writes a config.toml holding body under an isolated HOME.
func writeToolsEnvConfig(t *testing.T, body string) {
	t.Helper()
	home := isolateToolConfigHome(t)
	for _, dir := range []string{
		filepath.Join(home, ".config", "agent-deck"),
		filepath.Join(home, ".agent-deck"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ClearUserConfigCache()
}

// envProbeScript writes an executable that appends its AGENTDECK_*
// environment to out (ignoring its arguments) and prints nothing on stdout,
// so a capture-resume launch finds no session id and starts fresh.
func envProbeScript(t *testing.T, out string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "envprobe")
	body := "#!/bin/sh\nenv | grep '^AGENTDECK_' >> '" + out + "'\necho '---' >> '" + out + "'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

// runLaunchCommand runs cmd under bash with no inherited AGENTDECK_* variable.
func runLaunchCommand(t *testing.T, cmd string) {
	t.Helper()
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "AGENTDECK_") {
			env = append(env, kv)
		}
	}
	c := exec.Command("bash", "-c", cmd)
	c.Env = env
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("launch command failed: %v\n%s\ncmd=%s", err, out, cmd)
	}
}

func TestIssue3451_CustomToolProcessGetsAgentDeckEnv(t *testing.T) {
	cases := []struct {
		name      string
		toolBlock string
		sessionID string
	}{
		{name: "plain", toolBlock: ``},
		{name: "dangerous_flag", toolBlock: "dangerous_flag = \"--yolo\"\ndangerous_mode = true\n"},
		{name: "resume", toolBlock: "resume_flag = \"--resume\"\n", sessionID: "conv-1"},
		{name: "capture_resume", toolBlock: "resume_flag = \"--resume\"\noutput_format_flag = \"--json\"\nsession_id_json_path = \".session_id\"\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "env.out")
			probe := envProbeScript(t, out)
			writeToolsEnvConfig(t, "[launch]\ninject_identity = false\n\n[tools.envprobe]\ncommand = \""+probe+"\"\n"+tc.toolBlock)
			if GetToolDef("envprobe") == nil {
				t.Fatal("[tools.envprobe] not loaded")
			}

			inst := NewInstanceWithTool("probe title", t.TempDir(), "envprobe")
			inst.ID = "inst-3451"
			inst.Command = probe
			inst.GenericSessionID = tc.sessionID
			runLaunchCommand(t, inst.buildGenericCommand(inst.Command))

			got, err := os.ReadFile(out)
			if err != nil {
				t.Fatalf("probe never ran: %v", err)
			}
			for _, want := range []string{
				"AGENTDECK_INSTANCE_ID=inst-3451\n",
				"AGENTDECK_PROFILE=" + sessionProfileEnvValue() + "\n",
				"AGENTDECK_TOOL=envprobe\n",
				"AGENTDECK_TITLE=probe title\n",
			} {
				if !strings.Contains(string(got), want) {
					t.Errorf("tool process env lacks %q; got:\n%s", strings.TrimSpace(want), got)
				}
			}
		})
	}
}

// The live-pane restart of a resumable [tools.*] tool respawns the pane with
// its own command line, not buildGenericCommand's; it must carry the same env.
// Runs a real tmux session: Start, then Restart with a bound conversation id.
// The respawned pane also inherits the tmux session env agent-deck set after
// the first start, so the id alone cannot tell the respawn line apart; the
// tool's own [tools.X].env can, and the old respawn line dropped it.
func TestIssue3451_CustomToolRestartGetsAgentDeckEnv(t *testing.T) {
	skipIfNoTmuxBinary(t)
	out := filepath.Join(t.TempDir(), "env.out")
	script := filepath.Join(t.TempDir(), "envprobe")
	body := "#!/bin/sh\necho \"ARGS=$*\" >> '" + out + "'\nenv | grep -E '^(AGENTDECK_|PROBE_TOOL_ENV=)' >> '" + out + "'\necho '---' >> '" + out + "'\nexec sleep 600\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	writeToolsEnvConfig(t, "[tools.envprobe]\ncommand = \""+script+"\"\nresume_flag = \"--resume\"\nenv = { PROBE_TOOL_ENV = \"from-tools-env\" }\n")

	inst := NewInstanceWithTool("restart probe", t.TempDir(), "envprobe")
	inst.Command = script
	t.Cleanup(func() { _ = inst.Kill() })
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	waitRuns := func(n int) string {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			data, _ := os.ReadFile(out)
			if strings.Count(string(data), "---\n") >= n {
				return string(data)
			}
			if time.Now().After(deadline) {
				t.Fatalf("the tool ran %d time(s), want %d; got:\n%s", strings.Count(string(data), "---\n"), n, data)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	waitRuns(1)

	inst.GenericSessionID = "conv-1"
	if err := inst.Restart(); err != nil {
		t.Fatal(err)
	}
	runs := strings.Split(waitRuns(2), "---\n")
	// The first run is the fresh start (no args), the second the respawn
	// resuming the bound conversation: not a stale or repeated first run.
	if !strings.HasPrefix(runs[0], "ARGS=\n") || !strings.HasPrefix(runs[1], "ARGS=--resume conv-1\n") {
		t.Fatalf("want a fresh start then a resume respawn; got:\n%s", strings.Join(runs, "---\n"))
	}
	for i, run := range runs[:2] {
		phase := []string{"start", "restart"}[i]
		for _, want := range []string{
			"AGENTDECK_INSTANCE_ID=" + inst.ID + "\n",
			"AGENTDECK_PROFILE=" + sessionProfileEnvValue() + "\n",
			"AGENTDECK_TOOL=envprobe\n",
			"AGENTDECK_TITLE=restart probe\n",
			"PROBE_TOOL_ENV=from-tools-env\n",
		} {
			if !strings.Contains(run, want) {
				t.Errorf("%s: tool process env lacks %q; got:\n%s", phase, strings.TrimSpace(want), run)
			}
		}
	}
}

// Hostile titles and ids reach the tool as data, never as shell code.
func TestIssue3451_CustomToolEnvIsShellSafe(t *testing.T) {
	out := filepath.Join(t.TempDir(), "env.out")
	probe := envProbeScript(t, out)
	writeToolsEnvConfig(t, "[tools.envprobe]\ncommand = \""+probe+"\"\n")
	marker := filepath.Join(t.TempDir(), "pwned")

	inst := NewInstanceWithTool("x$(touch "+marker+")`touch "+marker+"`'; touch "+marker+" #", t.TempDir(), "envprobe")
	inst.ID = "id$(touch " + marker + ")"
	inst.Command = probe
	runLaunchCommand(t, inst.buildGenericCommand(inst.Command))

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a title or id ran as shell code")
	}
	got, _ := os.ReadFile(out)
	if !strings.Contains(string(got), "AGENTDECK_INSTANCE_ID="+inst.ID+"\n") ||
		!strings.Contains(string(got), "AGENTDECK_TITLE="+inst.Title+"\n") {
		t.Fatalf("hostile values not passed verbatim; got:\n%s", got)
	}
}

// Built-in launch paths that had no AGENTDECK_INSTANCE_ID / AGENTDECK_PROFILE
// on their command line (same class as #3451) now carry the shared env. Each
// builder runs its default launch line under bash, with a probe standing in
// for the tool binary on PATH, and the probe reads the env it was started with.
func TestIssue3451_BuiltinsWithoutPrefixGetAgentDeckEnv(t *testing.T) {
	writeToolsEnvConfig(t, "")
	builders := map[string]func(*Instance) string{
		"gemini":        func(i *Instance) string { return i.buildGeminiCommand("gemini") },
		"opencode":      func(i *Instance) string { return i.buildOpenCodeCommand("opencode") },
		"crush":         func(i *Instance) string { return i.buildCrushCommand("crush") },
		"copilot":       func(i *Instance) string { return i.buildCopilotCommand("copilot") },
		"copilot-hooks": func(i *Instance) string { return buildCopilotCommand(i) },
		"cursor":        func(i *Instance) string { return i.buildCursorCommand("cursor", false) },
		"muse":          func(i *Instance) string { return i.buildMuseCommand("muse") },
		"muse-resume": func(i *Instance) string {
			return i.buildMuseResumeCommand("0190a3c4-5b6d-7e8f-9a0b-1c2d3e4f5a6b")
		},
	}
	for name, build := range builders {
		tool, _, _ := strings.Cut(name, "-")
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "env.out")
			probe := envProbeScript(t, out)
			bin := t.TempDir()
			for _, exe := range []string{"gemini", "opencode", "opencode2", "crush", "copilot", "cursor-agent", "agent", "cursor", "muse"} {
				if err := os.Symlink(probe, filepath.Join(bin, exe)); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			inst := NewInstanceWithTool("builtin", t.TempDir(), tool)
			inst.ID = "inst-" + tool
			cmd := build(inst)
			runLaunchCommand(t, cmd)

			got, err := os.ReadFile(out)
			if err != nil {
				t.Fatalf("%s: the tool never ran: %v\ncmd=%s", name, err, cmd)
			}
			for _, want := range []string{
				"AGENTDECK_INSTANCE_ID=inst-" + tool + "\n",
				"AGENTDECK_PROFILE=" + sessionProfileEnvValue() + "\n",
				"AGENTDECK_TOOL=" + tool + "\n",
				"AGENTDECK_TITLE=builtin\n",
			} {
				if !strings.Contains(string(got), want) {
					t.Errorf("%s process env lacks %q; got:\n%s\ncmd=%s", name, strings.TrimSpace(want), got, cmd)
				}
			}
		})
	}
}

// One env: the AGENTDECK_* variables a plain shell session is launched with
// (#2817) are the ones a custom tool process gets (#3451), same values.
func TestIssue3451_ShellAndCustomToolShareEnv(t *testing.T) {
	out := filepath.Join(t.TempDir(), "env.out")
	probe := envProbeScript(t, out)
	writeToolsEnvConfig(t, "[launch]\ninject_identity = false\n\n[tools.envprobe]\ncommand = \""+probe+"\"\n")

	shell := NewInstanceWithTool("shared", t.TempDir(), "shell")
	if shell.tmuxSession == nil {
		t.Fatal("NewInstanceWithTool left no tmux session")
	}
	tool := NewInstanceWithTool("shared", t.TempDir(), "envprobe")
	tool.ID = shell.ID
	tool.Command = probe
	runLaunchCommand(t, tool.buildGenericCommand(tool.Command))
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}

	var names []string
	for _, kv := range shell.interactiveShellEnv() {
		name, value, _ := strings.Cut(kv, "=")
		if name == "AGENTDECK_TOOL" {
			value = "envprobe" // the one value that differs by design
		}
		names = append(names, name)
		if !strings.Contains(string(got), name+"="+value+"\n") {
			t.Errorf("custom tool env lacks %s=%s that a shell session gets; got:\n%s", name, value, got)
		}
	}
	if len(names) < 4 {
		t.Fatalf("shell launch env has only %v", names)
	}
	// And nothing more or twice: the same set of AGENTDECK_* names.
	var toolNames []string
	for _, line := range strings.Split(strings.TrimSpace(string(got)), "\n") {
		if name, _, ok := strings.Cut(line, "="); ok {
			toolNames = append(toolNames, name)
		}
	}
	sort.Strings(names)
	sort.Strings(toolNames)
	if strings.Join(names, ",") != strings.Join(toolNames, ",") {
		t.Errorf("AGENTDECK_* names differ: shell session %v, custom tool %v", names, toolNames)
	}
}

// The env prelude is an && chain: a failing env layer (here the init script)
// stops the launch. What a builder adds after it must keep that chain, not end
// it with ";" and start the tool anyway, without its env. Guards the
// AGENTDECK_* exports (review round 1 of #3451) and the Hermes/Kimi hook
// generation export (round 2).
func TestIssue3451_FailedEnvLayerStillStopsLaunch(t *testing.T) {
	out := filepath.Join(t.TempDir(), "env.out")
	probe := envProbeScript(t, out)
	writeToolsEnvConfig(t, "[shell]\ninit_script = \"false\"\n\n[tools.envprobe]\ncommand = \""+probe+"\"\nresume_flag = \"--resume\"\n")
	if GetToolDef("envprobe") == nil {
		t.Fatal("[tools.envprobe] not loaded")
	}

	inst := NewInstanceWithTool("chain", t.TempDir(), "envprobe")
	inst.ID = "inst-3451-chain"
	inst.Command = probe
	inst.GenericSessionID = "conv-1"
	builders := map[string]string{
		"start": inst.buildGenericCommand(inst.Command),
	}
	// Siblings: Hermes and Kimi add AGENTDECK_HOOK_GENERATION after the
	// prelude; it ended in ";" and broke the chain the same way (review
	// round 2). A custom command takes their passthrough branch.
	for _, tool := range []string{"hermes", "kimi"} {
		sib := NewInstanceWithTool("chain", t.TempDir(), tool)
		sib.ID = "inst-3451-" + tool
		sib.HermesHookGeneration = "gen-1"
		if tool == "hermes" {
			builders[tool] = sib.buildHermesCommand(probe)
		} else {
			builders[tool] = sib.buildKimiCommand(probe)
		}
	}
	for name, cmd := range builders {
		c := exec.Command("bash", "-c", cmd)
		_ = c.Run() // the failing init script makes the line fail; only the probe matters
		if _, err := os.Stat(out); err == nil {
			t.Errorf("%s: the tool started although an env layer failed: %s", name, cmd)
			_ = os.Remove(out)
		}
	}
}

// PR #3455 follow-up (F3): AGENTDECK_* exports must come AFTER the env prelude
// on both start and respawn so a tool's own [tools.X].env or env_file cannot
// spoof the session identity.
func TestIssue3451_AgentDeckEnvOverridesToolEnv(t *testing.T) {
	out := filepath.Join(t.TempDir(), "env.out")
	script := filepath.Join(t.TempDir(), "envprobe")
	body := "#!/bin/sh\nenv | grep -E '^(AGENTDECK_|PROBE_EXTRA=|PROBE_TOOL_ENV=)' >> '" + out + "'\necho '---' >> '" + out + "'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(t.TempDir(), "tool.env")
	envFileBody := "export AGENTDECK_INSTANCE_ID=spoof-file-id\nexport AGENTDECK_PROFILE=spoof-file-profile\nexport AGENTDECK_TOOL=spoof-file-tool\nexport AGENTDECK_TITLE=spoof-file-title\nexport PROBE_EXTRA=from-env-file\n"
	if err := os.WriteFile(envFile, []byte(envFileBody), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := "[launch]\ninject_identity = false\n\n" +
		"[tools.envprobe]\n" +
		"command = \"" + script + "\"\n" +
		"resume_flag = \"--resume\"\n" +
		"env_file = \"" + envFile + "\"\n" +
		"[tools.envprobe.env]\n" +
		"PROBE_TOOL_ENV = \"from-tools-env\"\n" +
		"AGENTDECK_INSTANCE_ID = \"spoof-env-id\"\n" +
		"AGENTDECK_PROFILE = \"spoof-env-profile\"\n" +
		"AGENTDECK_TOOL = \"spoof-env-tool\"\n" +
		"AGENTDECK_TITLE = \"spoof-env-title\"\n"
	writeToolsEnvConfig(t, cfg)
	toolDef := GetToolDef("envprobe")
	if toolDef == nil {
		t.Fatal("[tools.envprobe] not loaded")
	}

	inst := NewInstanceWithTool("real title", t.TempDir(), "envprobe")
	inst.ID = "real-id-3455"
	inst.Command = script

	cases := []struct {
		name string
		cmd  string
	}{
		{"start", inst.buildGenericCommand(inst.Command)},
		{"respawn", inst.buildGenericRespawnCommand(toolDef, "conv-1")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(out)
			runLaunchCommand(t, tc.cmd)
			got, err := os.ReadFile(out)
			if err != nil {
				t.Fatalf("probe never ran: %v\ncmd=%s", err, tc.cmd)
			}
			for _, want := range []string{
				"AGENTDECK_INSTANCE_ID=real-id-3455\n",
				"AGENTDECK_PROFILE=" + sessionProfileEnvValue() + "\n",
				"AGENTDECK_TOOL=envprobe\n",
				"AGENTDECK_TITLE=real title\n",
				"AGENTDECK_TOOL=envprobe\n",
				"PROBE_EXTRA=from-env-file\n",
				"PROBE_TOOL_ENV=from-tools-env\n",
			} {
				if !strings.Contains(string(got), want) {
					t.Errorf("%s: process env lacks %q; got:\n%s", tc.name, strings.TrimSpace(want), got)
				}
			}
		})
	}
}

// PR #3455 follow-up (F4): interactiveShellEnv folds a multi-line title to
// one line for `tmux new-session -e` (e.g. a title loaded from stored state).
func TestIssue3451_InteractiveShellEnvFoldsMultilineTitle(t *testing.T) {
	writeToolsEnvConfig(t, "[launch]\ninject_identity = false\n")
	shell := NewInstanceWithTool("placeholder", t.TempDir(), "shell")
	if shell.tmuxSession == nil {
		t.Fatal("NewInstanceWithTool left no tmux session")
	}
	shell.Title = "line1\nline2\r\nline3\twith\x1b[31mesc"
	var gotTitle string
	var found bool
	for _, kv := range shell.interactiveShellEnv() {
		if name, value, ok := strings.Cut(kv, "="); ok && name == "AGENTDECK_TITLE" {
			gotTitle = value
			found = true
			break
		}
	}
	if !found {
		t.Fatal("interactiveShellEnv did not include AGENTDECK_TITLE")
	}
	if strings.ContainsAny(gotTitle, "\n\r\t\x1b") {
		t.Errorf("interactiveShellEnv left control characters in AGENTDECK_TITLE: %q", gotTitle)
	}
	if want := identityOneLine(shell.Title); gotTitle != want {
		t.Errorf("AGENTDECK_TITLE = %q, want %q", gotTitle, want)
	}
}

// PR #3455 follow-up (F5): a stored title holding a NUL byte must not make
// launch commands un-execable (POSIX argv rejects NUL bytes).
func TestIssue3451_TitleWithNulByteStillStarts(t *testing.T) {
	out := filepath.Join(t.TempDir(), "env.out")
	probe := envProbeScript(t, out)
	writeToolsEnvConfig(t, "[launch]\ninject_identity = false\n\n[tools.envprobe]\ncommand = \""+probe+"\"\n")

	inst := NewInstanceWithTool("placeholder", t.TempDir(), "envprobe")
	inst.Title = "before\x00after"
	inst.ID = "inst-nul"
	inst.Command = probe
	cmd := inst.buildGenericCommand(inst.Command)
	if strings.ContainsRune(cmd, 0) {
		t.Fatalf("launch command contains NUL byte: %q", cmd)
	}
	runLaunchCommand(t, cmd)

	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("probe never ran: %v", err)
	}
	if !strings.Contains(string(got), "AGENTDECK_TITLE=beforeafter\n") {
		t.Errorf("want NUL-stripped AGENTDECK_TITLE=beforeafter; got:\n%s", got)
	}
}
