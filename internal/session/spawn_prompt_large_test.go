package session

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"al.essio.dev/pkg/shellescape"
)

// tmux sends a client command in one message of at most 16 KiB and rejects a
// longer one with "command too long". A prompt that rides the launch command
// line (Codex's positional [PROMPT], agy's --prompt-interactive, the DeepSeek
// headless task) therefore stopped the session from starting at all once it
// neared that size: a Claude -> Codex handoff (up to 32000 chars) or
// `launch -c codex -m <large message>`.
const tmuxCommandLimitBytes = 16 << 10

// largeSpawnPrompt is ~20 KB with characters a careless shell round trip would
// mangle: quotes, $, backticks, newlines, a trailing newline.
func largeSpawnPrompt() string {
	var b strings.Builder
	for b.Len() < 20000 {
		b.WriteString("line with 'single' \"double\" $HOME `tick` \\ back; && || * ?\n")
	}
	b.WriteString("TAIL-MARKER")
	return b.String()
}

// promptOperand returns the final operand of a launch command that carries
// prompt: either the prompt quoted inline, or a command substitution that
// reads it back. before is what must precede it (" " or a flag).
func promptOperand(t *testing.T, command, before, prompt string) string {
	t.Helper()
	operand := ""
	if quoted := shellescape.Quote(prompt); strings.HasSuffix(command, before+quoted) {
		operand = quoted
	} else if idx := strings.LastIndex(command, before+`"$(`); idx >= 0 {
		operand = command[idx+len(before):]
	}
	if operand == "" {
		t.Fatalf("no prompt operand after %q at the end of %.300q", before, command)
	}
	return operand
}

// deliveredOperand runs operand through bash the way the launch does, and
// returns the single argv element it produces.
func deliveredOperand(t *testing.T, operand string) string {
	t.Helper()
	script := `set -- ` + operand + `; [ "$#" -eq 1 ] || { echo "argc=$#" >&2; exit 3; }; printf '%s' "$1"`
	out, err := exec.Command("bash", "-c", script).Output()
	if err != nil {
		t.Fatalf("operand did not expand to exactly one argument: %v", err)
	}
	return string(out)
}

func assertLaunchCommandFitsAndDelivers(t *testing.T, command, before, prompt string) {
	t.Helper()
	if n := len(command); n >= tmuxCommandLimitBytes {
		t.Fatalf("launch command is %d bytes; tmux rejects commands of %d bytes or more (\"command too long\")", n, tmuxCommandLimitBytes)
	}
	if got := deliveredOperand(t, promptOperand(t, command, before, prompt)); got != prompt {
		t.Fatalf("delivered prompt differs: got %d bytes, want %d bytes", len(got), len(prompt))
	}
}

func TestCodexLargeInitialPromptFitsTmuxCommandLimit(t *testing.T) {
	withTempHome(t)
	inst := &Instance{ID: "codex-large-1", Title: "t", Tool: "codex", Command: "codex"}
	prompt := largeSpawnPrompt()

	cmd, embedded := inst.buildCodexCommandWithPrompt("codex", prompt)
	if !embedded {
		t.Fatalf("large prompt must still be delivered as codex's argument, not typed")
	}
	assertLaunchCommandFitsAndDelivers(t, cmd, " ", prompt)
}

func TestCodexLargePromptStagedFileIsPrivateAndConsumed(t *testing.T) {
	withTempHome(t)
	inst := &Instance{ID: "codex-large-2", Title: "t", Tool: "codex", Command: "codex"}
	prompt := largeSpawnPrompt()

	cmd, _ := inst.buildCodexCommandWithPrompt("codex", prompt)
	path := ""
	for _, f := range strings.Fields(cmd) {
		if path == "" && strings.Contains(f, ".prompt") {
			path = strings.Trim(f, `'")`)
		}
	}
	if path == "" {
		t.Fatalf("no staged prompt file in %.300q", cmd)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("staged prompt file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("staged prompt file mode = %o, want 600", perm)
	}
	if got := deliveredOperand(t, promptOperand(t, cmd, " ", prompt)); got != prompt {
		t.Fatalf("delivered prompt differs: got %d bytes, want %d", len(got), len(prompt))
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("staged prompt file should remove itself once read; stat err = %v", err)
	}
}

// A short prompt is byte-identical to before: quoted inline, nothing staged.
func TestCodexShortPromptStaysInline(t *testing.T) {
	withTempHome(t)
	inst := &Instance{ID: "codex-short", Title: "t", Tool: "codex", Command: "codex"}
	cmd, embedded := inst.buildCodexCommandWithPrompt("codex", "do the thing")
	if !embedded || !strings.HasSuffix(cmd, " "+shellescape.Quote("do the thing")) {
		t.Fatalf("short prompt must stay an inline quoted operand; got %q", cmd)
	}
}

// The staged file lives on this host, so a launch that runs elsewhere keeps
// the inline form (unchanged behaviour there).
func TestCodexLargePromptOverSSHStaysInline(t *testing.T) {
	withTempHome(t)
	inst := &Instance{ID: "codex-ssh", Title: "t", Tool: "codex", Command: "codex", SSHHost: "box"}
	prompt := largeSpawnPrompt()
	cmd, _ := inst.buildCodexCommandWithPrompt("codex", prompt)
	if !strings.HasSuffix(cmd, " "+shellescape.Quote(prompt)) {
		t.Fatalf("an SSH launch must keep the prompt inline; got %.200q...", cmd)
	}
}

// Siblings: the other tools whose prompt rides the launch command line.
func TestAntigravityLargePromptFitsTmuxCommandLimit(t *testing.T) {
	withTempHome(t)
	inst := &Instance{ID: "agy-large", Tool: "antigravity", Command: "agy", AntigravitySessionID: "conv-a"}
	prompt := largeSpawnPrompt()
	cmd, embedded := inst.buildAntigravityCommandWithPrompt(prompt)
	if !embedded {
		t.Fatalf("large prompt must still be embedded for bare agy; got %.200q", cmd)
	}
	assertLaunchCommandFitsAndDelivers(t, cmd, " --prompt-interactive ", prompt)
}

func TestDeepSeekHeadlessLargeTaskFitsTmuxCommandLimit(t *testing.T) {
	withTempHome(t)
	// The profile rides on the instance: a config.toml another test left on
	// disk would otherwise win over an in-memory config.
	raw, err := MarshalToolOptions(&DeepSeekOptions{Profile: "headless"})
	if err != nil {
		t.Fatal(err)
	}
	inst := &Instance{ID: "ds-large", Tool: "deepseek", Title: "ds", ToolOptionsJSON: raw}
	prompt := largeSpawnPrompt()
	cmd, embedded := inst.buildDeepSeekCommandWithPrompt("deepseek", prompt)
	if !embedded {
		t.Fatalf("headless task must be embedded; got %.200q", cmd)
	}
	// The headless builder trims the task; the prompt has no outer whitespace.
	assertLaunchCommandFitsAndDelivers(t, cmd, " ", prompt)
}
