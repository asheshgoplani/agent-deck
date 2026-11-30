package session

import (
	"strings"
	"testing"
)

// Devin CLI support (Cognition's `devin` binary). These tests define the
// Tool="devin" contract: launch-command building (bare binary, flag-free
// default), resume command building (`devin --resume <id>`), and the basic
// identity gates (icon, IsClaudeCompatible/IsDevinCompatible, builtin-name
// filter, registry Match).
//
// Binary: `devin`. Interactive TUI.
// Key flags: -c/--continue (most recent conversation), -r/--resume [<id>].
// Session store: ~/.local/share/devin/cli/sessions.db (see
// devin_discovery_test.go).

func TestGetDevinCommand_Default(t *testing.T) {
	// Bare `devin` may block on a workspace-trust prompt in a fresh directory;
	// the default stays flag-free so the operator answers it in the pane.
	if got := GetDevinCommand(); got != "devin" {
		t.Errorf("GetDevinCommand() = %q, want %q", got, "devin")
	}
}

func TestBuildDevinCommand_BareName(t *testing.T) {
	inst := &Instance{Tool: "devin"}
	cmd := inst.buildDevinCommand("devin")
	if cmd == "" {
		t.Fatal("buildDevinCommand(\"devin\") returned empty")
	}
	if !strings.HasSuffix(cmd, "devin") {
		t.Errorf("buildDevinCommand(\"devin\") = %q, want suffix %q", cmd, "devin")
	}
}

func TestBuildDevinCommand_Passthrough(t *testing.T) {
	inst := &Instance{Tool: "devin"}
	got := inst.buildDevinCommand("devin --respect-workspace-trust false")
	if !strings.HasSuffix(got, "devin --respect-workspace-trust false") {
		t.Errorf("buildDevinCommand passthrough = %q, want the custom command preserved", got)
	}
}

func TestBuildDevinCommand_WrongTool(t *testing.T) {
	inst := &Instance{Tool: "claude"}
	got := inst.buildDevinCommand("anything")
	if got != "anything" {
		t.Errorf("buildDevinCommand with wrong tool = %q, want %q", got, "anything")
	}
}

func TestBuildDevinResumeCommand(t *testing.T) {
	inst := &Instance{Tool: "devin", Command: "devin"}
	cmd := inst.buildDevinResumeCommand("luminous-macaroni")
	if !strings.HasSuffix(cmd, "devin --resume luminous-macaroni") {
		t.Errorf("buildDevinResumeCommand() = %q, want suffix %q", cmd, "devin --resume luminous-macaroni")
	}
}

func TestBuildDevinResumeCommand_QuotesID(t *testing.T) {
	inst := &Instance{Tool: "devin", Command: "devin"}
	cmd := inst.buildDevinResumeCommand("id with space")
	if !strings.Contains(cmd, "--resume") {
		t.Errorf("buildDevinResumeCommand() = %q, want a --resume flag", cmd)
	}
	if strings.HasSuffix(cmd, "--resume id with space") {
		t.Errorf("session id must be shell-quoted, got %q", cmd)
	}
}

func TestBuildDevinResumeCommand_EmptyIDFallsBackToFresh(t *testing.T) {
	inst := &Instance{Tool: "devin", Command: "devin"}
	cmd := inst.buildDevinResumeCommand("  ")
	if strings.Contains(cmd, "--resume") {
		t.Errorf("empty session id must not emit --resume (it would open devin's interactive picker), got %q", cmd)
	}
	if !strings.HasSuffix(cmd, "devin") {
		t.Errorf("empty session id must boot fresh, got %q", cmd)
	}
}

func TestBuildDevinResumeCommand_WrongTool(t *testing.T) {
	inst := &Instance{Tool: "claude"}
	if got := inst.buildDevinResumeCommand("sess-1"); got != "" {
		t.Errorf("buildDevinResumeCommand with wrong tool = %q, want empty", got)
	}
}

func TestBuildDevinResumeCommand_CustomCommandPreserved(t *testing.T) {
	// A session launched with a custom invocation must resume through it,
	// verbatim: no default substitution, mirroring the fresh passthrough path.
	inst := &Instance{Tool: "devin", Command: "devin --respect-workspace-trust false"}
	cmd := inst.buildDevinResumeCommand("sess-1")
	if !strings.HasSuffix(cmd, "devin --respect-workspace-trust false --resume sess-1") {
		t.Errorf("buildDevinResumeCommand() = %q, want custom command preserved with --resume suffix", cmd)
	}
}

func TestGetToolIcon_Devin(t *testing.T) {
	icon := GetToolIcon("devin")
	if icon == "" {
		t.Error("GetToolIcon(\"devin\") returned empty")
	}
	if icon == GetToolIcon("shell") {
		t.Errorf("GetToolIcon(\"devin\") = %q equals shell fallback (want a distinct icon)", icon)
	}
}

func TestIsClaudeCompatible_DevinNotCompatible(t *testing.T) {
	if IsClaudeCompatible("devin") {
		t.Error("IsClaudeCompatible(\"devin\") must be false")
	}
}

func TestIsDevinCompatible_Devin(t *testing.T) {
	if !IsDevinCompatible("devin") {
		t.Error("IsDevinCompatible(\"devin\") must be true")
	}
	if IsDevinCompatible("claude") {
		t.Error("IsDevinCompatible(\"claude\") must be false")
	}
}

func TestGetCustomToolNames_DevinIsBuiltin(t *testing.T) {
	oldCache := userConfigCache
	defer func() { userConfigCache = oldCache }()

	userConfigCache = &UserConfig{
		Tools: map[string]ToolDef{
			"devin":      {Command: "devin"},
			"my-wrapper": {Command: "claude"},
		},
	}

	names := GetCustomToolNames()
	for _, n := range names {
		if n == "devin" {
			t.Errorf("GetCustomToolNames() returned %q as custom; devin is built-in", n)
		}
	}
}

func TestNewInstanceWithTool_Devin(t *testing.T) {
	inst := NewInstanceWithTool("devin-test", "/tmp/devin-test-proj", "devin")
	if inst == nil {
		t.Fatal("NewInstanceWithTool returned nil")
	}
	if inst.Tool != "devin" {
		t.Errorf("inst.Tool = %q, want %q", inst.Tool, "devin")
	}
}

func TestMatchTool_Devin(t *testing.T) {
	r := Init(nil)
	for _, cmd := range []string{
		"devin",
		"devin -c",
		"devin --resume luminous-macaroni",
		"DEVIN",
		"/usr/local/bin/devin",
		"/usr/local/bin/devin --resume abc",
		// Compound launch chains keep the whole-line token match (same as pi):
		// agent-deck's own spawn wraps the tool in cd/env commands.
		"cd /tmp/proj && devin",
	} {
		if got := r.Match(cmd); got != "devin" {
			t.Errorf("Match(%q) = %q, want %q", cmd, got, "devin")
		}
	}
}

func TestMatchTool_Devin_Negative(t *testing.T) {
	// Whole-token match only: "devin" appears inside path and directory names
	// on Devin users' machines, and a substring arm would claim all of these.
	r := Init(nil)
	for _, cmd := range []string{
		"devin-tool",
		"/home/u/agent-deck/.worktrees/devin-tool/bin/x",
		"echo devintool",
		"git -C /tmp/devin-proj status",
		"cat devin.log",
		// Argument positions: only a command word classifies (review of #3346).
		"echo devin",
		"my-wrapper devin --x",
	} {
		if got := r.Match(cmd); got == "devin" {
			t.Errorf("Match(%q) = %q, should NOT match devin", cmd, got)
		}
	}
}
