package session

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/shellwords"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func TestShellFallback(t *testing.T) {
	for _, tc := range []struct{ command, want string }{
		{`bash -c 'KIND=custom agent.py; exec $SHELL -i'`, "agent.py"},
		{`bash -ic 'agent.py; exec "$SHELL" -i'`, "agent.py"},
		{`agent.py --x || exec bash`, "agent.py"},
		{"cd /x && ./agent\nzsh", "agent"},
		{`python3 /opt/agent.py; exec ${SHELL:-/bin/bash} -il`, "agent.py"},
		{`bash -c 'bash -c "agent; true"; bash -i'`, "agent"},
		{`if agent; then true; fi; zsh`, "agent"},
		// A shell on purpose.
		{"zsh", ""}, {"bash -i", ""}, {"$SHELL", ""}, {`bash -c 'zsh'`, ""}, {"cd /x; bash", ""}, {". ./env; exec bash -i", ""},
		{"if [ -f env ]; then . ./env; fi; bash -i", ""}, {"make env && bash", ""}, {"FOO=1; export FOO; fish", ""},
		// Nothing to see.
		{"agent.py", ""}, {"./start.sh", ""}, {"docker exec -it box bash", ""}, {"ssh box", ""}, {"agent; bash run.sh", ""},
		{"make-script | bash", ""}, {"nvim +'terminal agent; bash'", ""}, {"agent 'unterminated", ""}, {"", ""},
	} {
		if got := ShellFallback(tc.command); got != tc.want {
			t.Errorf("ShellFallback(%q) = %q, want %q", tc.command, got, tc.want)
		}
	}
}

// TestExitToShellOverSSH: no leftover shell on the remote host, and the user
// is told; the same session without ssh keeps it.
func TestExitToShellOverSSH(t *testing.T) {
	on := true
	inst := &Instance{Tool: "claude", ExitToShell: &on, SSHHost: "box"}
	if got := inst.wrapExitToShell("exec claude"); got != "exec claude" {
		t.Errorf("ssh command = %q, want it unchanged", got)
	}
	if got := inst.SpawnWarning(); !strings.Contains(got, "exit_to_shell does not apply over ssh") {
		t.Errorf("ssh warning = %q", got)
	}
	inst.SSHHost = ""
	got := inst.wrapExitToShell("exec claude")
	if commands, _ := shellwords.Commands(got); len(commands) != 2 || !strings.Contains(got, `exec "$SHELL" -i`) {
		t.Errorf("local command = %q, want the shell suffix", got)
	}
	if got := inst.SpawnWarning(); got != "" {
		t.Errorf("local warning = %q, want none", got)
	}
}

func TestSendGateNotes(t *testing.T) {
	writeStatusConfig(t, `
[shell]
exit_to_shell = true
[tools.falls]
command = "agent; bash -i"
[tools.opaque]
command = "./start.sh"
[tools.plain]
command = "zsh"
[tools.known]
command = "x"
compatible_with = "claude"
`)
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(SendGateNotes(cfg), "\n")
	for _, want := range []string{"exit_to_shell does not apply to ssh", "leaves a shell behind: falls.", "does not show whether it leaves a shell behind: opaque."} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
	for tool, want := range map[string]string{"falls": "agent", "opaque": "", "plain": "", "hermes": "hermes", "crush": "crush", "shell": ""} {
		if got := (&Instance{Tool: tool}).shellFallbackProgram(); got != want {
			t.Errorf("%s: fallback program %q, want %q", tool, got, want)
		}
	}
	if got := (&Instance{Tool: "opaque", Command: "opaque", Wrapper: "bash -c '{command}; exec bash'"}).shellFallbackProgram(); got != "start.sh" {
		t.Errorf("per-session wrapper: %q, want start.sh", got)
	}
}

// TestSendGateCoversEveryBuiltin: every built-in agent is checked before a
// send, and recognized by the program it runs as. A new tool needs a row.
func TestSendGateCoversEveryBuiltin(t *testing.T) {
	program := map[string]string{
		"antigravity": "agy", "claude": "claude", "opencode": "opencode", "gemini": "gemini", "codex": "codex",
		"pi": "pi", "omp": "omp", "copilot": "copilot", "crush": "crush", "muse": "muse", "cursor": "cursor-agent",
		"hermes": "hermes", "deepseek": "dsh", "devin": "devin", "aider": "aider", "kimi": "kimi",
	}
	for _, tool := range builtinTools() {
		if tool.Name == "shell" {
			continue
		}
		run, ok := program[tool.Name]
		if !ok {
			t.Errorf("%s: no row: name the program it runs as", tool.Name)
			continue
		}
		inst := &Instance{Tool: tool.Name}
		family := InputGateTool(tool.Name)
		if family == send.GateShell || (family == send.GateCustom && inst.shellFallbackProgram() == "") {
			t.Errorf("%s: a shell left behind by it is not checked (family %q)", tool.Name, family)
		}
		if !tmux.RunsAgent(family, inst.agentPrograms(), []string{"/usr/bin/" + run, "--x"}) {
			t.Errorf("%s: %q is not recognized", tool.Name, run)
		}
	}
}

func TestAgentPrograms(t *testing.T) {
	writeStatusConfig(t, `
[claude]
command = "ccr code"
[tools.router]
command = "bash -ic 'cd /x; FOO=1 ccr2 code; exec bash -i'"
compatible_with = "claude"
[tools.steps]
command = "git status; claude"
compatible_with = "claude"
[tools.after]
command = "ccr3 code || echo failed"
compatible_with = "claude"
[tools.plain]
command = "npx thing"
[tools.zsh]
command = "zsh"
`)
	for tool, want := range map[string]string{"claude": "claude ccr", "router": "router ccr2", "steps": "steps claude", "after": "after ccr3", "plain": "plain", "zsh": "", "shell": ""} {
		if got := strings.Join((&Instance{Tool: tool}).agentPrograms(), " "); got != want {
			t.Errorf("%s: programs %q, want %q", tool, got, want)
		}
	}
}
