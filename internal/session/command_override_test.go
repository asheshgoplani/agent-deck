package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"al.essio.dev/pkg/shellescape"
)

// Tests for the uniform command/env_file override layer.
// Verifies GetToolCommand, buildCopilotCommand, and getToolEnvFile wiring.

func seedLocalPiSessionFile(t *testing.T, inst *Instance) {
	t.Helper()
	dir := filepath.Join(os.Getenv("HOME"), ".pi", "agent-deck", inst.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir Pi session dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write Pi session file: %v", err)
	}
}

func TestGetToolCommand_NoConfig(t *testing.T) {
	// With no config file on disk, GetToolCommand should return the bare tool name.
	tmpDir := t.TempDir()
	origHome := os.Getenv("HOME")
	os.Setenv("HOME", tmpDir)
	defer os.Setenv("HOME", origHome)
	ClearUserConfigCache()
	defer ClearUserConfigCache()

	tools := []string{"claude", "gemini", "opencode", "codex", "copilot", "hermes", "omp", "devin"}
	for _, tool := range tools {
		got := GetToolCommand(tool)
		if got != tool {
			t.Errorf("GetToolCommand(%q) with no config = %q, want %q", tool, got, tool)
		}
	}
}

func TestGetToolCommand_WithOverride(t *testing.T) {
	cfg := &UserConfig{
		Claude:      ClaudeSettings{Command: "/usr/local/bin/claude-custom"},
		Gemini:      GeminiSettings{Command: "gemini --custom-flag"},
		Antigravity: AntigravitySettings{Command: "/opt/bin/agy --mode plan"},
		OpenCode:    OpenCodeSettings{Command: "opencode-nightly"},
		Codex:       CodexSettings{Command: "codex --experimental"},
		Copilot:     CopilotSettings{Command: "gh copilot"},
		Hermes:      HermesSettings{Command: "hermes --model gpt-5.5-pro --provider openai"},
		OMP:         OMPSettings{Command: "omp --smol haiku"},
	}
	restore := resetUserConfigCache(t, cfg)
	defer restore()

	tests := []struct {
		tool     string
		expected string
	}{
		{"claude", "/usr/local/bin/claude-custom"},
		{"gemini", "gemini --custom-flag"},
		{"antigravity", "/opt/bin/agy --mode plan"},
		{"opencode", "opencode-nightly"},
		{"codex", "codex --experimental"},
		{"copilot", "gh copilot"},
		{"hermes", "hermes --model gpt-5.5-pro --provider openai"},
		{"omp", "omp --smol haiku"},
	}
	for _, tt := range tests {
		got := GetToolCommand(tt.tool)
		if got != tt.expected {
			t.Errorf("GetToolCommand(%q) = %q, want %q", tt.tool, got, tt.expected)
		}
	}
}

func TestAntigravityLaunchAndRestartEnvironment(t *testing.T) {
	requireTmux(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", home+string(os.PathListSeparator)+os.Getenv("PATH"))
	envFile := filepath.Join(home, "launch.env")
	if err := os.WriteFile(envFile, []byte("export AGY_TEST_FILE=sourced\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	restore := resetUserConfigCache(t, &UserConfig{Shell: ShellSettings{
		EnvFiles:   []string{envFile},
		InitScript: "export AGY_TEST_INIT=initialized",
	}})
	defer restore()
	stub := `#!/bin/sh
printf 'agy env: %s/%s/%s argv: %s\n' "$AGY_TEST_FILE" "$AGY_TEST_INIT" "$AGY_TEST_RESTART" "$*"
exec sleep 30
`
	if err := os.WriteFile(filepath.Join(home, "agy"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	inst := NewInstanceWithGroupAndTool("agy-env", home, "", "antigravity")
	inst.Command = "agy"
	t.Cleanup(func() { _ = inst.Kill() })
	if err := inst.StartWithMessage("hello"); err != nil {
		t.Fatal(err)
	}
	waitForPaneFull(t, inst, "agy env: sourced/initialized/ argv: --prompt-interactive=hello", 5*time.Second)
	if !inst.CanRestart() {
		t.Error("live Antigravity session should be restartable")
	}
	inst.Command = "agy --conversation test-conversation"
	if err := inst.RestartWithEnv(map[string]string{"AGY_TEST_RESTART": "overridden"}); err != nil {
		t.Fatal(err)
	}
	waitForPaneFull(t, inst, "agy env: sourced/initialized/overridden argv: --conversation test-conversation", 5*time.Second)

	fresh := NewInstanceWithGroupAndTool("agy-env-fresh", home, "", "antigravity")
	fresh.Command = "agy"
	t.Cleanup(func() { _ = fresh.Kill() })
	if err := fresh.Start(); err != nil {
		t.Fatal(err)
	}
	waitForPaneFull(t, fresh, "agy env: sourced/initialized/ argv:", 5*time.Second)
}

func TestAntigravityCommand(t *testing.T) {
	restore := resetUserConfigCache(t, &UserConfig{})
	defer restore()

	prompt := "What's next?\nKeep the $(literal) text."
	for _, tt := range []struct {
		command, wrapper string
		want             string
		embedded         bool
	}{
		{"antigravity", "", "agy --prompt-interactive=" + shellescape.Quote(prompt), true},
		{"antigravity --mode plan", "", "agy --mode plan --prompt-interactive=" + shellescape.Quote(prompt), true},
		{"agy", "{command} --conversation abc", "agy", false},
		{"/opt/bin/agy --conversation abc", "", "/opt/bin/agy --conversation abc --prompt-interactive=" + shellescape.Quote(prompt), true},
		{"my-agy-wrapper", "", "my-agy-wrapper", false},
		{"agy # my note", "", "agy # my note", false},
		{"agy 2>&1 | tee ~/agy.log", "", "agy 2>&1 | tee ~/agy.log", false},
		{"agy &", "", "agy &", false},
		{"sh -c 'agy'", "", "sh -c 'agy'", false},
		{"FOO=1 agy", "", "FOO=1 agy --prompt-interactive=" + shellescape.Quote(prompt), true},
	} {
		inst := &Instance{Tool: "antigravity", Command: tt.command, Wrapper: tt.wrapper}
		if got, embedded := inst.buildAntigravityCommandWithPrompt(prompt); got != tt.want || embedded != tt.embedded {
			t.Errorf("%q with wrapper %q: got (%q, %t), want (%q, %t)", tt.command, tt.wrapper, got, embedded, tt.want, tt.embedded)
		}
	}
}

func TestGetToolIcon_OMP(t *testing.T) {
	icon := GetToolIcon("omp")
	if icon == "" {
		t.Error("GetToolIcon(\"omp\") returned empty")
	}
	if icon == GetToolIcon("shell") {
		t.Errorf("GetToolIcon(\"omp\") = %q equals shell fallback (want a distinct icon)", icon)
	}
	if icon == GetToolIcon("pi") {
		t.Errorf("GetToolIcon(\"omp\") = %q must not collide with the unrelated \"pi\" tool's icon", icon)
	}
}

func TestGetToolCommand_EmptyOverrideFallsBack(t *testing.T) {
	// Empty Command fields should fall back to bare tool name.
	cfg := &UserConfig{
		Claude:   ClaudeSettings{Command: ""},
		Gemini:   GeminiSettings{Command: ""},
		OpenCode: OpenCodeSettings{Command: ""},
		Codex:    CodexSettings{Command: ""},
		Copilot:  CopilotSettings{Command: ""},
		Hermes:   HermesSettings{Command: ""},
	}
	restore := resetUserConfigCache(t, cfg)
	defer restore()

	tools := []string{"claude", "gemini", "opencode", "codex", "copilot", "hermes"}
	for _, tool := range tools {
		got := GetToolCommand(tool)
		if got != tool {
			t.Errorf("GetToolCommand(%q) with empty override = %q, want %q", tool, got, tool)
		}
	}
}

func TestGetToolCommand_UnknownTool(t *testing.T) {
	cfg := &UserConfig{}
	restore := resetUserConfigCache(t, cfg)
	defer restore()

	got := GetToolCommand("unknown-tool")
	if got != "unknown-tool" {
		t.Errorf("GetToolCommand(\"unknown-tool\") = %q, want %q", got, "unknown-tool")
	}
}

func TestGetClaudeCommand_DelegatesToGetToolCommand(t *testing.T) {
	cfg := &UserConfig{
		Claude: ClaudeSettings{Command: "claude-wrapper"},
	}
	restore := resetUserConfigCache(t, cfg)
	defer restore()

	got := GetClaudeCommand()
	if got != "claude-wrapper" {
		t.Errorf("GetClaudeCommand() = %q, want %q", got, "claude-wrapper")
	}
}

func TestBuildCopilotCommand_BareNameNoConfig(t *testing.T) {
	cfg := &UserConfig{}
	restore := resetUserConfigCache(t, cfg)
	defer restore()

	inst := &Instance{Tool: "copilot"}
	got := inst.buildCopilotCommand("copilot")
	// Should end with "copilot" (may have env prefix)
	if !strings.HasSuffix(got, "copilot") {
		t.Errorf("buildCopilotCommand(\"copilot\") = %q, want suffix \"copilot\"", got)
	}
}

func TestBuildCopilotCommand_BareNameWithOverride(t *testing.T) {
	cfg := &UserConfig{
		Copilot: CopilotSettings{Command: "gh copilot"},
	}
	restore := resetUserConfigCache(t, cfg)
	defer restore()

	inst := &Instance{Tool: "copilot"}
	got := inst.buildCopilotCommand("copilot")
	if !strings.HasSuffix(got, "gh copilot") {
		t.Errorf("buildCopilotCommand(\"copilot\") with override = %q, want suffix \"gh copilot\"", got)
	}
}

func TestBuildCopilotCommand_CustomCommandPassthrough(t *testing.T) {
	cfg := &UserConfig{
		Copilot: CopilotSettings{Command: "gh copilot"},
	}
	restore := resetUserConfigCache(t, cfg)
	defer restore()

	inst := &Instance{Tool: "copilot"}
	got := inst.buildCopilotCommand("copilot --verbose")
	// Custom command should pass through, NOT use the config override
	if !strings.HasSuffix(got, "copilot --verbose") {
		t.Errorf("buildCopilotCommand(\"copilot --verbose\") = %q, want suffix \"copilot --verbose\"", got)
	}
	if strings.Contains(got, "gh copilot") {
		t.Errorf("buildCopilotCommand should not apply config override for custom commands, got %q", got)
	}
}

func TestBuildCopilotCommand_WrongTool(t *testing.T) {
	inst := &Instance{Tool: "claude"}
	got := inst.buildCopilotCommand("some-command")
	if got != "some-command" {
		t.Errorf("buildCopilotCommand with wrong tool = %q, want %q", got, "some-command")
	}
}

func TestBuildPiCommand_UsesInstanceScopedSessionDir(t *testing.T) {
	tmpDir := t.TempDir()
	origHome := os.Getenv("HOME")
	os.Setenv("HOME", tmpDir)
	defer os.Setenv("HOME", origHome)

	// The identity file (identity_injection.go) is a controller-host path by
	// design and is skipped for --ssh sessions; disable it here so the
	// host-path assertion below stays about the Pi session dir alone.
	inst := &Instance{ID: "test-instance-id", Tool: "pi", IdentityInjectionDisabled: true}
	got := inst.buildPiCommand("pi")

	wantSessionDir := "${HOME}/.pi/agent-deck/test-instance-id"
	for _, want := range []string{
		"session_dir=" + wantSessionDir,
		"mkdir -p \"$session_dir\"",
		"AGENTDECK_INSTANCE_ID=test-instance-id",
		"pi --continue --session-dir \"$session_dir\"",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("buildPiCommand() = %q, want to contain %q", got, want)
		}
	}
	if strings.Contains(got, tmpDir) {
		t.Errorf("buildPiCommand() must use target-side $HOME, got host path in %q", got)
	}
}

func TestBuildPiCommand_QuotesInstanceIDPathComponent(t *testing.T) {
	inst := &Instance{ID: "test instance'id", Tool: "pi"}
	got := inst.buildPiCommand("pi")

	wantSessionDir := `${HOME}/.pi/agent-deck/` + shellescape.Quote(inst.ID)
	if !strings.Contains(got, "session_dir="+wantSessionDir) {
		t.Errorf("buildPiCommand() should quote instance ID path component %q, got %q", wantSessionDir, got)
	}
}

func TestBuildPiCommand_WrongTool(t *testing.T) {
	inst := &Instance{Tool: "claude"}
	got := inst.buildPiCommand("some-command")
	if got != "some-command" {
		t.Errorf("buildPiCommand with wrong tool = %q, want %q", got, "some-command")
	}
}

func seedLocalOMPSessionFile(t *testing.T, inst *Instance) {
	t.Helper()
	dir := filepath.Join(os.Getenv("HOME"), ".omp", "agent-deck", inst.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir omp session dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write omp session file: %v", err)
	}
}

func TestBuildOMPCommand_UsesInstanceScopedSessionDir(t *testing.T) {
	tmpDir := t.TempDir()
	origHome := os.Getenv("HOME")
	os.Setenv("HOME", tmpDir)
	defer os.Setenv("HOME", origHome)

	// Identity injection (added to main after this test was written) embeds
	// its own absolute, host-side file path in every built command by
	// design (the identity file lives on this machine regardless of tool).
	// Disable it here so this test stays focused on what it actually
	// checks: that the OMP session-dir template uses target-side $HOME
	// instead of a baked-in host path.
	inst := &Instance{ID: "test-instance-id", Tool: "omp", IdentityInjectionDisabled: true}
	got := inst.buildOMPCommand("omp")

	wantSessionDir := "${HOME}/.omp/agent-deck/test-instance-id"
	for _, want := range []string{
		"session_dir=" + wantSessionDir,
		"mkdir -p \"$session_dir\"",
		"AGENTDECK_INSTANCE_ID=test-instance-id",
		"omp --continue --session-dir \"$session_dir\"",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("buildOMPCommand() = %q, want to contain %q", got, want)
		}
	}
	if strings.Contains(got, tmpDir) {
		t.Errorf("buildOMPCommand() must use target-side $HOME, got host path in %q", got)
	}
}

func TestBuildOMPCommand_ConfiguredCommandWinsForInitialStartAndRestart(t *testing.T) {
	restore := resetUserConfigCache(t, &UserConfig{OMP: OMPSettings{Command: "/opt/omp-custom --channel nightly"}})
	defer restore()

	// TUI/Web creation persists the built-in preset literally. Both Start and
	// Restart dispatch through buildOMPCommand with this stored value.
	inst := &Instance{ID: "configured-omp", Tool: "omp", Command: "omp"}
	for _, phase := range []string{"initial start", "restart"} {
		got := inst.buildOMPCommand(inst.Command)
		if !strings.Contains(got, "/opt/omp-custom --channel nightly --continue") {
			t.Fatalf("%s ignored [omp].command flags: %q", phase, got)
		}
		if strings.Contains(got, " AGENTDECK_PROFILE=default omp --continue") {
			t.Fatalf("%s used persisted default instead of configured command: %q", phase, got)
		}
	}
}

func TestBuildOMPCommand_ExplicitSessionOverrideWinsOverConfig(t *testing.T) {
	restore := resetUserConfigCache(t, &UserConfig{OMP: OMPSettings{Command: "/opt/omp-configured --flag"}})
	defer restore()

	inst := &Instance{ID: "override-omp", Tool: "omp", Command: "/tmp/omp-session --local"}
	got := inst.buildOMPCommand(inst.Command)
	if !strings.Contains(got, "/tmp/omp-session --local --continue") {
		t.Fatalf("explicit per-session command was not preserved: %q", got)
	}
	if strings.Contains(got, "/opt/omp-configured") {
		t.Fatalf("configured command replaced explicit per-session override: %q", got)
	}
}

func TestBuildOMPCommand_QuotesInstanceIDPathComponent(t *testing.T) {
	inst := &Instance{ID: "test instance'id", Tool: "omp"}
	got := inst.buildOMPCommand("omp")

	wantSessionDir := `${HOME}/.omp/agent-deck/` + shellescape.Quote(inst.ID)
	if !strings.Contains(got, "session_dir="+wantSessionDir) {
		t.Errorf("buildOMPCommand() should quote instance ID path component %q, got %q", wantSessionDir, got)
	}
}

func TestBuildOMPCommand_WrongTool(t *testing.T) {
	inst := &Instance{Tool: "claude"}
	got := inst.buildOMPCommand("some-command")
	if got != "some-command" {
		t.Errorf("buildOMPCommand with wrong tool = %q, want %q", got, "some-command")
	}
}

func TestBuildOMPCommand_AppliesApprovalMode(t *testing.T) {
	cfg := &UserConfig{OMP: OMPSettings{ApprovalMode: "yolo"}}
	restore := resetUserConfigCache(t, cfg)
	defer restore()

	inst := &Instance{ID: "approval-test-id", Tool: "omp"}
	got := inst.buildOMPCommand("omp")

	if !strings.Contains(got, `--approval-mode yolo`) {
		t.Errorf("buildOMPCommand() = %q, want to contain %q", got, "--approval-mode yolo")
	}
}

func TestBuildOMPCommand_AppliesPerSessionModel(t *testing.T) {
	inst := &Instance{ID: "model-test-id", Tool: "omp"}
	if err := inst.SetOMPOptions(&OMPOptions{Model: "anthropic/claude-sonnet-4-6"}); err != nil {
		t.Fatal(err)
	}
	got := inst.buildOMPCommand("omp")
	if !strings.Contains(got, `omp --model anthropic/claude-sonnet-4-6 --continue`) {
		t.Errorf("buildOMPCommand() = %q, want per-session --model before lifecycle flags", got)
	}
}

func TestCanRestartOMP(t *testing.T) {
	inst := &Instance{Tool: "omp", Status: StatusWaiting}
	if !inst.CanRestart() {
		t.Fatal("omp sessions should be restartable so Agent Deck can relaunch with --continue")
	}
}

func TestCreateForkedPiInstance_UsesNativeForkAndPersistsBaseCommand(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	parent := NewInstanceWithTool("parent", "/tmp/project", "pi")
	parent.ID = "parent-pi-id"
	parent.GroupPath = "projects/pi"
	parent.Command = "pi"
	seedLocalPiSessionFile(t, parent)

	forked, cmd, err := parent.CreateForkedPiInstance("forked", "")
	if err != nil {
		t.Fatalf("CreateForkedPiInstance() failed: %v", err)
	}

	if forked.Tool != "pi" {
		t.Fatalf("forked.Tool = %q, want pi", forked.Tool)
	}
	if forked.GroupPath != "projects/pi" {
		t.Fatalf("forked.GroupPath = %q, want inherited group", forked.GroupPath)
	}
	if forked.Command != "pi" {
		t.Fatalf("forked.Command = %q, want base command for later --continue restarts", forked.Command)
	}
	if !forked.IsForkAwaitingStart {
		t.Fatal("forked Pi instance should carry IsForkAwaitingStart for first launch")
	}
	if forked.ForkStartCommand != cmd {
		t.Fatalf("ForkStartCommand should hold the first-start fork command")
	}

	for _, want := range []string{
		"parent_session_dir=${HOME}/.pi/agent-deck/parent-pi-id",
		"session_dir=${HOME}/.pi/agent-deck/" + forked.ID,
		`source_file=$(find "$parent_session_dir" -type f -name '*.jsonl' -exec ls -t {} +`,
		`AGENTDECK_INSTANCE_ID=` + forked.ID,
		`pi --fork "$source_file" --session-dir "$session_dir"`,
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("Pi fork command = %q, want to contain %q", cmd, want)
		}
	}
	if strings.Contains(cmd, "--continue") {
		t.Fatalf("Pi fork command must not include --continue: %s", cmd)
	}

	resumeCmd := forked.buildPiCommand(forked.Command)
	if !strings.Contains(resumeCmd, `pi --continue --session-dir "$session_dir"`) {
		t.Fatalf("Pi forked instance restart command should resume with --continue, got: %s", resumeCmd)
	}
	if strings.Contains(resumeCmd, "--fork") {
		t.Fatalf("Pi forked instance restart command must not replay --fork, got: %s", resumeCmd)
	}
}

func TestCreateForkedPiInstance_WorktreeOptions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	parent := NewInstanceWithTool("parent", "/tmp/project", "pi")
	parent.ID = "parent-pi-id"
	seedLocalPiSessionFile(t, parent)

	opts := &ClaudeOptions{
		WorkDir:          "/tmp/project-wt",
		WorktreePath:     "/tmp/project-wt",
		WorktreeRepoRoot: "/tmp/project",
		WorktreeBranch:   "fork/pi",
	}
	forked, _, err := parent.CreateForkedPiInstanceWithOptions("forked", "custom", opts)
	if err != nil {
		t.Fatalf("CreateForkedPiInstanceWithOptions() failed: %v", err)
	}
	if forked.ProjectPath != "/tmp/project-wt" {
		t.Fatalf("forked.ProjectPath = %q, want worktree path", forked.ProjectPath)
	}
	if forked.WorktreePath != "/tmp/project-wt" || forked.WorktreeRepoRoot != "/tmp/project" || forked.WorktreeBranch != "fork/pi" {
		t.Fatalf("forked worktree fields not copied: %+v", forked)
	}
}

func TestCanRestartPi(t *testing.T) {
	inst := &Instance{Tool: "pi", Status: StatusWaiting}
	if !inst.CanRestart() {
		t.Fatal("Pi sessions should be restartable so Agent Deck can relaunch with --continue")
	}
}

func TestCreateForkedOMPInstance_UsesNativeForkAndPersistsBaseCommand(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	parent := NewInstanceWithTool("parent", "/tmp/project", "omp")
	parent.ID = "parent-omp-id"
	parent.GroupPath = "projects/omp"
	parent.Command = "omp"
	seedLocalOMPSessionFile(t, parent)

	forked, cmd, err := parent.CreateForkedOMPInstanceWithOptions("forked", "", nil)
	if err != nil {
		t.Fatalf("CreateForkedOMPInstanceWithOptions() failed: %v", err)
	}

	if forked.Tool != "omp" {
		t.Fatalf("forked.Tool = %q, want omp", forked.Tool)
	}
	if forked.GroupPath != "projects/omp" {
		t.Fatalf("forked.GroupPath = %q, want inherited group", forked.GroupPath)
	}
	if forked.Command != "omp" {
		t.Fatalf("forked.Command = %q, want base command for later --continue restarts", forked.Command)
	}
	if !forked.IsForkAwaitingStart {
		t.Fatal("forked omp instance should carry IsForkAwaitingStart for first launch")
	}
	if forked.ForkStartCommand != cmd {
		t.Fatalf("ForkStartCommand should hold the first-start fork command")
	}

	for _, want := range []string{
		"parent_session_dir=${HOME}/.omp/agent-deck/parent-omp-id",
		"session_dir=${HOME}/.omp/agent-deck/" + forked.ID,
		`source_file=$(find "$parent_session_dir" -type f -name '*.jsonl' -exec ls -t {} +`,
		`AGENTDECK_INSTANCE_ID=` + forked.ID,
		`omp --fork "$source_file" --session-dir "$session_dir"`,
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("omp fork command = %q, want to contain %q", cmd, want)
		}
	}
	if strings.Contains(cmd, "--continue") {
		t.Fatalf("omp fork command must not include --continue: %s", cmd)
	}

	resumeCmd := forked.buildOMPCommand(forked.Command)
	if !strings.Contains(resumeCmd, `omp --continue --session-dir "$session_dir"`) {
		t.Fatalf("omp forked instance restart command should resume with --continue, got: %s", resumeCmd)
	}
	if strings.Contains(resumeCmd, "--fork") {
		t.Fatalf("omp forked instance restart command must not replay --fork, got: %s", resumeCmd)
	}
}

func TestCreateForkedOMPInstance_WorktreeOptions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	parent := NewInstanceWithTool("parent", "/tmp/project", "omp")
	parent.ID = "parent-omp-id"
	seedLocalOMPSessionFile(t, parent)

	opts := &ClaudeOptions{
		WorkDir:          "/tmp/project-wt",
		WorktreePath:     "/tmp/project-wt",
		WorktreeRepoRoot: "/tmp/project",
		WorktreeBranch:   "fork/omp",
	}
	forked, _, err := parent.CreateForkedOMPInstanceWithOptions("forked", "custom", opts)
	if err != nil {
		t.Fatalf("CreateForkedOMPInstanceWithOptions() failed: %v", err)
	}
	if forked.ProjectPath != "/tmp/project-wt" {
		t.Fatalf("forked.ProjectPath = %q, want worktree path", forked.ProjectPath)
	}
	if forked.WorktreePath != "/tmp/project-wt" || forked.WorktreeRepoRoot != "/tmp/project" || forked.WorktreeBranch != "fork/omp" {
		t.Fatalf("forked worktree fields not copied: %+v", forked)
	}
}

func TestCanForkOMP_RequiresLocalSessionFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	inst := &Instance{ID: "no-session-omp", Tool: "omp"}
	if inst.CanForkOMP() {
		t.Fatal("CanForkOMP() should be false with no local session JSONL")
	}
	seedLocalOMPSessionFile(t, inst)
	if !inst.CanForkOMP() {
		t.Fatal("CanForkOMP() should be true once a local session JSONL exists")
	}
}

func TestGetToolEnvFile_AllBuiltins(t *testing.T) {
	cfg := &UserConfig{
		Claude:   ClaudeSettings{EnvFile: "/tmp/claude.env"},
		Gemini:   GeminiSettings{EnvFile: "/tmp/gemini.env"},
		OpenCode: OpenCodeSettings{EnvFile: "/tmp/opencode.env"},
		Codex:    CodexSettings{EnvFile: "/tmp/codex.env"},
		Copilot:  CopilotSettings{EnvFile: "/tmp/copilot.env"},
		Hermes:   HermesSettings{EnvFile: "/tmp/hermes.env"},
	}
	restore := resetUserConfigCache(t, cfg)
	defer restore()

	tests := []struct {
		tool     string
		expected string
	}{
		{"claude", "/tmp/claude.env"},
		{"gemini", "/tmp/gemini.env"},
		{"opencode", "/tmp/opencode.env"},
		{"codex", "/tmp/codex.env"},
		{"copilot", "/tmp/copilot.env"},
		{"hermes", "/tmp/hermes.env"},
	}

	for _, tt := range tests {
		inst := &Instance{Tool: tt.tool}
		got := inst.getToolEnvFile()
		if got != tt.expected {
			t.Errorf("getToolEnvFile() for %q = %q, want %q", tt.tool, got, tt.expected)
		}
	}
}

func TestBuildCodexCommand_Passthrough(t *testing.T) {
	cfg := &UserConfig{
		Codex: CodexSettings{Command: "codex-nightly"},
	}
	restore := resetUserConfigCache(t, cfg)
	defer restore()

	inst := &Instance{Tool: "codex"}
	got := inst.buildCodexCommand("codex-custom --flag")
	// Custom command should pass through without flag injection
	if !strings.HasSuffix(got, "codex-custom --flag") {
		t.Errorf("buildCodexCommand passthrough = %q, want suffix \"codex-custom --flag\"", got)
	}
	// Should NOT contain --yolo (passthrough mode)
	if strings.Contains(got, "--yolo") {
		t.Errorf("buildCodexCommand passthrough should not inject --yolo, got %q", got)
	}
}

// TestBuildCodexCommand_PassthroughKeepsAgentdeckEnv asserts that the
// AGENTDECK_INSTANCE_ID / AGENTDECK_TITLE / AGENTDECK_TOOL env injection is
// preserved on the codex custom-command passthrough path. The uniform-command
// rework on #951 originally introduced an early-return that dropped this
// prefix; review flagged it as a behaviour regression (Claude/Codex hook
// subprocesses use AGENTDECK_INSTANCE_ID to find the spawning session), so
// the takeover restores the inline injection ahead of the passthrough
// early-return. Regression-pin so this never silently regresses again.
func TestBuildCodexCommand_PassthroughKeepsAgentdeckEnv(t *testing.T) {
	cfg := &UserConfig{
		Codex: CodexSettings{Command: "codex-nightly"},
	}
	restore := resetUserConfigCache(t, cfg)
	defer restore()

	inst := &Instance{
		ID:    "test-instance-id",
		Title: "test session",
		Tool:  "codex",
	}
	got := inst.buildCodexCommand("codex-custom --flag")

	if !strings.Contains(got, "AGENTDECK_INSTANCE_ID=test-instance-id") {
		t.Errorf("custom-command codex passthrough must include AGENTDECK_INSTANCE_ID, got %q", got)
	}
	if !strings.Contains(got, "AGENTDECK_TOOL=codex") {
		t.Errorf("custom-command codex passthrough must include AGENTDECK_TOOL=codex, got %q", got)
	}
	if !strings.Contains(got, `AGENTDECK_TITLE='test session'`) { // shell-quoted, not Go-%q (backticks in a title ran as commands)
		t.Errorf("custom-command codex passthrough must include AGENTDECK_TITLE, got %q", got)
	}
}

func TestBuildCodexCommand_BareNameUsesOverride(t *testing.T) {
	cfg := &UserConfig{
		Codex: CodexSettings{Command: "codex-nightly", YoloMode: true},
	}
	restore := resetUserConfigCache(t, cfg)
	defer restore()

	inst := &Instance{Tool: "codex"}
	got := inst.buildCodexCommand("codex")
	// Should use the override binary
	if !strings.Contains(got, "codex-nightly") {
		t.Errorf("buildCodexCommand bare name = %q, want to contain \"codex-nightly\"", got)
	}
}

func TestBuildGeminiCommand_UsesOverride(t *testing.T) {
	cfg := &UserConfig{
		Gemini: GeminiSettings{Command: "gemini-nightly"},
	}
	restore := resetUserConfigCache(t, cfg)
	defer restore()

	inst := &Instance{Tool: "gemini"}
	got := inst.buildGeminiCommand("gemini")
	if !strings.Contains(got, "gemini-nightly") {
		t.Errorf("buildGeminiCommand with override = %q, want to contain \"gemini-nightly\"", got)
	}
	if strings.Contains(got, "gemini-nightly-nightly") {
		t.Errorf("buildGeminiCommand doubled the override: %q", got)
	}
}
