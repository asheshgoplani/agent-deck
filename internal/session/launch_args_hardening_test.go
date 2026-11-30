package session

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/shellwords"
)

// User text placed on a child's command line as a positional (an initial
// prompt, a startup query, an ssh destination) must never be read as one of
// that program's options, whatever it starts with.

const optionShapedText = "--dangerously-bypass-approvals-and-sandbox"

// lastWords splits a built command and returns its final n words.
func lastWords(t *testing.T, cmd string, n int) []string {
	t.Helper()
	words, ok := shellwords.Split(cmd)
	if !ok {
		t.Fatalf("command does not split into shell words: %q", cmd)
	}
	if len(words) < n {
		t.Fatalf("command has %d words, want at least %d: %q", len(words), n, cmd)
	}
	return words[len(words)-n:]
}

func TestCodexPromptFollowsEndOfOptions(t *testing.T) {
	for _, prompt := range []string{optionShapedText, "-c", "--config=notify=x", "plain words"} {
		i := codexInstance("codex", "codex")
		cmd, embedded := i.buildCodexCommandWithPrompt("codex", prompt)
		if !embedded {
			t.Fatalf("prompt %q should be embedded; got %q", prompt, cmd)
		}
		got := lastWords(t, cmd, 2)
		if got[0] != "--" || got[1] != prompt {
			t.Fatalf("prompt %q must be the only word after a \"--\"; tail = %q in %q", prompt, got, cmd)
		}
	}
}

func TestClaudeStartupQueryFollowsEndOfOptions(t *testing.T) {
	extraArgsTestEnv(t)
	for _, query := range []string{"--dangerously-skip-permissions", "-p", "explain the codebase"} {
		inst := NewInstanceWithTool("sq-dashdash", t.TempDir(), "claude")
		setExtraArgsField(t, inst, []string{"--add-dir", "/tmp/x"})
		setStartupQueryField(t, inst, query)
		cmd := inst.buildClaudeCommand("claude")
		got := lastWords(t, cmd, 2)
		if got[0] != "--" || got[1] != query {
			t.Fatalf("startup query %q must be the only word after a \"--\"; tail = %q in %q", query, got, cmd)
		}
	}
}

func TestDeepSeekHeadlessRefusesOptionShapedTask(t *testing.T) {
	withConfig(t, &UserConfig{DeepSeek: DeepSeekSettings{Profile: "headless"}})

	inst := &Instance{Tool: "deepseek", ID: "abc", Title: "ds"}
	cmd, embedded := inst.buildDeepSeekCommandWithPrompt("deepseek", "  "+optionShapedText)
	if embedded || strings.Contains(cmd, optionShapedText) {
		t.Fatalf("an option-shaped task must not be placed on the dsh command line; embedded=%v cmd=%q", embedded, cmd)
	}
	if inst.DeepSeekTask != "" {
		t.Fatalf("an option-shaped task must not be recorded for replay; got %q", inst.DeepSeekTask)
	}

	// A task recorded by an older build is not replayed either.
	stored := &Instance{Tool: "deepseek", ID: "abc", Title: "ds", DeepSeekTask: optionShapedText}
	if cmd, err := stored.deepSeekStartCommand(); err == nil {
		t.Fatalf("start with an option-shaped recorded task must be refused; got %q", cmd)
	}
	if cmd, err := stored.deepSeekRestartCommand(); err == nil {
		t.Fatalf("restart with an option-shaped recorded task must be refused; got %q", cmd)
	}

	// An ordinary task is unchanged.
	ok := &Instance{Tool: "deepseek", ID: "abc", Title: "ds"}
	if cmd, embedded := ok.buildDeepSeekCommandWithPrompt("deepseek", "run the tests"); !embedded || !strings.HasSuffix(cmd, " 'run the tests'") {
		t.Fatalf("ordinary task: embedded=%v cmd=%q", embedded, cmd)
	}
}

func TestDeepSeekHeadlessStartRefusesOptionShapedMessage(t *testing.T) {
	skipIfNoTmuxBinary(t)

	fake := fakeDshPath(t)
	t.Setenv("DSH_HOME", "")
	withConfig(t, &UserConfig{DeepSeek: DeepSeekSettings{
		Command:   fake,
		ConfigDir: filepath.Join(t.TempDir(), ".dsh"),
		Profile:   "headless",
	}})

	inst := NewInstanceWithTool("deepseek-dash-task", t.TempDir(), "deepseek")
	t.Cleanup(func() { _ = inst.Kill() })

	err := inst.StartWithMessage(optionShapedText)
	if err == nil {
		t.Fatal("StartWithMessage with an option-shaped headless task returned nil")
	}
	if !strings.Contains(err.Error(), "'-'") {
		t.Errorf("error %q does not say why the task was refused", err)
	}
	if inst.Exists() {
		t.Error("a session was spawned despite the refusal")
	}
}

func TestWrapForSSHEndsOptionsBeforeHost(t *testing.T) {
	inst := NewInstance("ssh-dashdash", "/tmp")
	inst.SSHHost = "user@example.com"
	words, ok := shellwords.Split(inst.wrapForSSH("true"))
	if !ok {
		t.Fatal("wrapped command does not split")
	}
	for idx, w := range words {
		if w == "user@example.com" {
			if idx == 0 || words[idx-1] != "--" {
				t.Fatalf("ssh host must follow a \"--\"; words = %q", words)
			}
			return
		}
	}
	t.Fatalf("host missing from %q", words)
}

func TestPrepareCommandRejectsOptionShapedSSHHost(t *testing.T) {
	for _, host := range []string{"-oProxyCommand=true", " -F/tmp/cfg", "user@host -oX=y"} {
		inst := NewInstance("ssh-bad-host", "/tmp")
		inst.SSHHost = host
		if cmd, _, err := inst.prepareCommand("true"); err == nil {
			t.Fatalf("host %q must be refused before any ssh command is built; got %q", host, cmd)
		}
	}
	good := NewInstance("ssh-good-host", "/tmp")
	good.SSHHost = "user@example.com"
	if _, _, err := good.prepareCommand("true"); err != nil {
		t.Fatalf("valid host refused: %v", err)
	}
}
