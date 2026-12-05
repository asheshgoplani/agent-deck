package session

import (
	"os"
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

// A wrapper with text after {command} (#601) appends that text after the
// built command. The prompt must not end options there, or the wrapper's
// flags would become operands (codex reads them as a subcommand).
func TestCodexPromptWithTrailingWrapperTextIsTyped(t *testing.T) {
	i := codexInstance("codex", "codex")
	i.Wrapper = "{command} --search"
	cmd, embedded := i.buildCodexCommandWithPrompt("codex", "do the thing")
	if embedded {
		t.Fatalf("prompt must be left to the typing path under a wrapper with trailing text; got %q", cmd)
	}
	wrapped, err := i.applyWrapper(cmd)
	if err != nil {
		t.Fatal(err)
	}
	words, ok := shellwords.Split(wrapped)
	if !ok {
		t.Fatalf("wrapped command does not split: %q", wrapped)
	}
	for _, w := range words {
		if w == "--" || w == "do the thing" {
			t.Fatalf("wrapped command must carry neither \"--\" nor the prompt; words=%q", words)
		}
	}
	if words[len(words)-1] != "--search" {
		t.Fatalf("wrapper flag must stay last; words=%q", words)
	}

	// A quoted placeholder has no trailing text: the prompt is still embedded.
	q := codexInstance("codex", "codex")
	q.Wrapper = `bash -lc "{command}"`
	if _, embedded := q.buildCodexCommandWithPrompt("codex", "do the thing"); !embedded {
		t.Fatal("a quoted placeholder must keep the embedded prompt")
	}
}

func TestClaudeStartupQueryWithTrailingWrapperText(t *testing.T) {
	extraArgsTestEnv(t)
	for _, query := range []string{"explain the codebase", "--dangerously-skip-permissions"} {
		inst := NewInstanceWithTool("sq-wrap", t.TempDir(), "claude")
		inst.Wrapper = "{command} --model opus"
		setStartupQueryField(t, inst, query)
		cmd := inst.buildClaudeCommand("claude")
		wrapped, err := inst.applyWrapper(cmd)
		if err != nil {
			t.Fatal(err)
		}
		got := lastWords(t, wrapped, 3)
		if strings.TrimLeft(got[0], " ") != query || got[1] != "--model" || got[2] != "opus" {
			t.Fatalf("query %q must be followed by the wrapper flags; tail = %q in %q", query, got, wrapped)
		}
		if strings.HasPrefix(got[0], "-") {
			t.Fatalf("query %q must not start with '-' on the command line; got %q", query, got[0])
		}
		if lastWords(t, wrapped, 4)[0] == "--" {
			t.Fatalf("no \"--\" may precede the query under a wrapper with trailing text; %q", wrapped)
		}
	}
}

// Every SSHRunner argv ends ssh's options before the host, so the host is
// the destination even if a caller skipped ValidateSSHHost.
func TestSSHRunnerArgvEndsOptionsBeforeHost(t *testing.T) {
	r := &SSHRunner{Host: "user@host", AgentDeckPath: "agent-deck"}
	for name, args := range map[string][]string{
		"base":    r.sshBaseArgs("true"),
		"channel": r.sshChannelArgs("true"),
		"attach":  r.buildAttachArgs("s1"),
	} {
		if len(args) < 3 || args[len(args)-3] != "--" || args[len(args)-2] != "user@host" {
			t.Fatalf("%s argv must end with \"--\", host, command; got %q", name, args)
		}
		for _, a := range args[:len(args)-3] {
			if a == "user@host" {
				t.Fatalf("%s argv has the host before \"--\": %q", name, args)
			}
		}
	}
}

// The Cursor trust seed runs its own ssh argv (not through SSHRunner); a host
// starting with "-" must still follow "--" so ssh reads it only as the host.
func TestCursorTrustRemoteScriptEndsOptionsBeforeHost(t *testing.T) {
	fakeBin := t.TempDir()
	argvFile := filepath.Join(t.TempDir(), "argv")
	if err := os.WriteFile(filepath.Join(fakeBin, "ssh"), []byte(`#!/bin/sh
cat >/dev/null
for a in "$@"; do printf '%s\n' "$a"; done > "$FAKE_SSH_ARGV"
`), 0o755); err != nil {
		t.Fatalf("write fake ssh: %v", err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_SSH_ARGV", argvFile)

	const host = "-oProxyCommand=touch /tmp/pwned"
	if _, err := runCursorTrustRemoteScript(host, "true\n"); err != nil {
		t.Fatalf("runCursorTrustRemoteScript: %v", err)
	}
	data, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatalf("fake ssh did not record its argv: %v", err)
	}
	args := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	n := len(args)
	if n < 4 || args[n-4] != "--" || args[n-3] != host || args[n-2] != "sh" || args[n-1] != "-s" {
		t.Fatalf("cursor trust ssh argv must end with \"--\", host, sh, -s; got %q", args)
	}
	for _, a := range args[:n-4] {
		if a == host {
			t.Fatalf("cursor trust ssh argv has the host before \"--\": %q", args)
		}
	}
}

// The Antigravity initial prompt is the value of --prompt-interactive. It is
// passed as one --prompt-interactive=<prompt> word, so a prompt starting with
// '-' can never be read by agy (or any flag parser) as a separate option.
func TestAntigravityPromptIsNeverAnOption(t *testing.T) {
	for _, prompt := range []string{optionShapedText, "-p", "--conversation=conv-other", "plain words"} {
		for _, command := range []string{"agy", "agy --mode plan"} {
			inst := &Instance{Tool: "antigravity", Command: command}
			got, embedded := inst.buildAntigravityCommandWithPrompt(prompt)
			if !embedded {
				t.Fatalf("%q: prompt not embedded: %q", command, got)
			}
			words, ok := shellwords.Split(got)
			if !ok || len(words) == 0 {
				t.Fatalf("cannot split %q", got)
			}
			if last := words[len(words)-1]; last != "--prompt-interactive="+prompt {
				t.Fatalf("%q with prompt %q: last word %q, want --prompt-interactive=<prompt>; command %q", command, prompt, last, got)
			}
			for _, w := range words[:len(words)-1] {
				if strings.Contains(w, prompt) {
					t.Fatalf("prompt %q leaked into another word %q of %q", prompt, w, got)
				}
			}
		}
	}
}

// The spawn diagnostics (prepare/tmux failure records, ownership receipt,
// fast-death watcher) get redactEmbeddedSpawnPrompt's copy of the command, so
// a prompt embedded on the command line must never survive into it, in any
// of the forms the builders emit.
func assertEmbeddedPromptRedacted(t *testing.T, cmd, prompt, wantSuffix string) {
	t.Helper()
	got := redactEmbeddedSpawnPrompt(cmd, prompt)
	if !strings.HasSuffix(got, wantSuffix) {
		t.Fatalf("prompt %q not redacted: %q does not end in %q (command %q)", prompt, got, wantSuffix, cmd)
	}
	if !strings.HasPrefix(cmd, strings.TrimSuffix(got, wantSuffix)) {
		t.Fatalf("redaction changed more than the prompt: %q from %q", got, cmd)
	}
	// Only the prompt word changes: the word count is the same, and the last
	// word's value (after "=" for an option-value word) is the placeholder.
	cmdWords, ok1 := shellwords.Split(cmd)
	gotWords, ok2 := shellwords.Split(got)
	if !ok1 || !ok2 || len(cmdWords) != len(gotWords) {
		t.Fatalf("redacted command %q does not keep the word shape of %q", got, cmd)
	}
	last := gotWords[len(gotWords)-1]
	if strings.HasPrefix(last, "--") && strings.Contains(last, "=") {
		last = last[strings.Index(last, "=")+1:]
	}
	if last != "[prompt redacted]" {
		t.Fatalf("prompt %q survives redaction: last word value %q in %q", prompt, last, got)
	}
}

// Antigravity passes the prompt as one --prompt-interactive=<prompt> word;
// the redacted copy keeps the flag name and drops only the prompt, for a
// quoted prompt and for a prompt shellescape leaves as a bare word.
func TestAntigravityEmbeddedPromptIsRedacted(t *testing.T) {
	for _, prompt := range []string{"my secret token is hunter2", "hunter2", "-p", optionShapedText, "  padded secret  "} {
		for _, command := range []string{"agy", "agy --mode plan"} {
			inst := &Instance{Tool: "antigravity", Command: command}
			cmd, embedded := inst.buildAntigravityCommandWithPrompt(prompt)
			if !embedded {
				t.Fatalf("%q: prompt %q not embedded: %q", command, prompt, cmd)
			}
			assertEmbeddedPromptRedacted(t, cmd, prompt, " --prompt-interactive='[prompt redacted]'")
			if want := command + " --prompt-interactive='[prompt redacted]'"; !strings.HasSuffix(redactEmbeddedSpawnPrompt(cmd, prompt), want) {
				t.Fatalf("redacted %q, want suffix %q", redactEmbeddedSpawnPrompt(cmd, prompt), want)
			}
		}
	}
}

// Codex's prompt follows "--" (changed in this branch); redaction still
// replaces it and keeps the "--".
func TestCodexEmbeddedPromptIsRedacted(t *testing.T) {
	for _, prompt := range []string{"my secret token is hunter2", "hunter2", "-c", optionShapedText} {
		i := codexInstance("codex", "codex")
		cmd, embedded := i.buildCodexCommandWithPrompt("codex", prompt)
		if !embedded {
			t.Fatalf("prompt %q not embedded: %q", prompt, cmd)
		}
		assertEmbeddedPromptRedacted(t, cmd, prompt, " -- '[prompt redacted]'")
	}
}

// DeepSeek headless embeds the trimmed task as the last positional.
func TestDeepSeekEmbeddedPromptIsRedacted(t *testing.T) {
	withConfig(t, &UserConfig{DeepSeek: DeepSeekSettings{Profile: "headless"}})
	for _, prompt := range []string{"my secret token is hunter2", "hunter2", "  padded secret  "} {
		inst := &Instance{Tool: "deepseek", ID: "abc", Title: "ds"}
		cmd, embedded := inst.buildDeepSeekCommandWithPrompt("deepseek", prompt)
		if !embedded {
			t.Fatalf("prompt %q not embedded: %q", prompt, cmd)
		}
		assertEmbeddedPromptRedacted(t, cmd, prompt, " '[prompt redacted]'")
	}
}
