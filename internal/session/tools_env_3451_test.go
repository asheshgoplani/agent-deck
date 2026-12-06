package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
// its own command, not buildGenericCommand; it must carry the same env.
func TestIssue3451_CustomToolRespawnGetsAgentDeckEnv(t *testing.T) {
	out := filepath.Join(t.TempDir(), "env.out")
	probe := envProbeScript(t, out)
	writeToolsEnvConfig(t, "[tools.envprobe]\ncommand = \""+probe+"\"\nresume_flag = \"--resume\"\n")
	toolDef := GetToolDef("envprobe")
	if toolDef == nil {
		t.Fatal("[tools.envprobe] not loaded")
	}

	inst := NewInstanceWithTool("respawn", t.TempDir(), "envprobe")
	inst.ID = "inst-3451-respawn"
	inst.Command = probe
	runLaunchCommand(t, inst.buildGenericRespawnCommand(toolDef, "conv-1"))

	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("probe never ran: %v", err)
	}
	for _, want := range []string{"AGENTDECK_INSTANCE_ID=inst-3451-respawn\n", "AGENTDECK_PROFILE=" + sessionProfileEnvValue() + "\n"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("respawned tool env lacks %q; got:\n%s", strings.TrimSpace(want), got)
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
		"gemini":   func(i *Instance) string { return i.buildGeminiCommand("gemini") },
		"opencode": func(i *Instance) string { return i.buildOpenCodeCommand("opencode") },
		"crush":    func(i *Instance) string { return i.buildCrushCommand("crush") },
		"copilot":  func(i *Instance) string { return i.buildCopilotCommand("copilot") },
		"cursor":   func(i *Instance) string { return i.buildCursorCommand("cursor", false) },
		"muse":     func(i *Instance) string { return i.buildMuseCommand("muse") },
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

// One builder: a plain shell session's launch env and a custom tool's command
// carry the same AGENTDECK_* names and values (#2817 / #3451).
func TestIssue3451_ShellAndCustomToolShareEnvBuilder(t *testing.T) {
	writeToolsEnvConfig(t, "[launch]\ninject_identity = false\n")
	inst := NewInstanceWithTool("shared", t.TempDir(), "shell")
	inst.ID = "inst-shared"
	pairs := inst.agentDeckSessionEnv()
	names := make([]string, 0, len(pairs))
	for _, kv := range pairs {
		name, _, _ := strings.Cut(kv, "=")
		names = append(names, name)
	}
	want := []string{"AGENTDECK_INSTANCE_ID", "AGENTDECK_TITLE", "AGENTDECK_TOOL", "AGENTDECK_PROFILE"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("agentDeckSessionEnv names = %v, want %v", names, want)
	}
	if inst.tmuxSession == nil {
		t.Fatal("NewInstanceWithTool left no tmux session")
	}
	shellEnv := strings.Join(inst.interactiveShellEnv(), "\n") + "\n"
	for _, kv := range pairs {
		if !strings.Contains(shellEnv, kv+"\n") {
			t.Errorf("shell launch env lacks %q: %s", kv, shellEnv)
		}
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
	toolDef := GetToolDef("envprobe")
	if toolDef == nil {
		t.Fatal("[tools.envprobe] not loaded")
	}

	inst := NewInstanceWithTool("chain", t.TempDir(), "envprobe")
	inst.ID = "inst-3451-chain"
	inst.Command = probe
	builders := map[string]string{
		"start":   inst.buildGenericCommand(inst.Command),
		"respawn": inst.buildGenericRespawnCommand(toolDef, "conv-1"),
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
