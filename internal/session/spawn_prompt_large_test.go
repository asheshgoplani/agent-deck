package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// deliveredOperand runs the staged read and replaces the tool invocation
// with an argv check, preserving the actual final shell word.
func deliveredOperand(t *testing.T, command, before string) string {
	t.Helper()
	prefix, _, ok := strings.Cut(command, " || exit 1; ")
	idx := strings.LastIndex(command, before)
	if !ok || idx < 0 {
		t.Fatalf("no staged operand after %q in %.300q", before, command)
	}
	script := prefix + " || exit 1; set -- " + command[idx+len(before):] + `; [ "$#" -eq 1 ] || exit 3; printf '%s' "$1"`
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
	if got := deliveredOperand(t, command, before); got != prompt {
		t.Fatalf("delivered prompt differs: got %d bytes, want %d bytes", len(got), len(prompt))
	}
}

func TestCodexLargeInitialPromptFitsTmuxCommandLimit(t *testing.T) {
	withTempHome(t)
	inst := &Instance{ID: "codex-large-1", Title: "t", Tool: "codex", Command: "codex"}
	// Shell quoting alone can push a short input past tmux's limit.
	for _, prompt := range []string{largeSpawnPrompt(), strings.Repeat("'", 3700)} {
		cmd, embedded := inst.buildCodexCommandWithPrompt("codex", prompt)
		if !embedded {
			t.Fatal("large prompt must still be delivered as codex's argument, not typed")
		}
		assertLaunchCommandFitsAndDelivers(t, cmd, " -- ", prompt)
	}
}

// Find the file the launch command actually reads. This keeps the tests
// independent of the instance's bookkeeping, including on the pre-fix code.
func stagedPromptPath(t *testing.T, cmd string) string {
	t.Helper()
	dir, err := runtimeDataPath("start-prompts")
	if err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		path := filepath.Join(dir, file.Name())
		if strings.Contains(cmd, shellescape.Quote(path)) {
			return path
		}
	}
	t.Fatalf("no staged prompt file in %.300q", cmd)
	return ""
}

func TestCodexLargePromptStagedFileIsPrivateAndConsumed(t *testing.T) {
	withTempHome(t)
	inst := &Instance{ID: "codex-large-2", Title: "t", Tool: "codex", Command: "codex"}
	prompt := largeSpawnPrompt()

	cmd, _ := inst.buildCodexCommandWithPrompt("codex", prompt)
	path := stagedPromptPath(t, cmd)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("staged prompt file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("staged prompt file mode = %o, want 600", perm)
	}
	if got := deliveredOperand(t, cmd, " -- "); got != prompt {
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
	assertLaunchCommandFitsAndDelivers(t, cmd, " --prompt-interactive=", prompt)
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

func TestSpawnPromptPrivateStage(t *testing.T) {
	for _, kind := range []string{"loose", "file-link", "dir-link"} {
		t.Run(kind, func(t *testing.T) {
			withTempHome(t)
			dir, err := runtimeDataPath("start-prompts")
			if err != nil {
				t.Fatal(err)
			}
			target := t.TempDir()
			inst := &Instance{ID: "test", Tool: "codex"}
			prompt := largeSpawnPrompt()
			if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if kind == "dir-link" {
				if err := os.Symlink(target, dir); err != nil {
					t.Fatal(err)
				}
				cmd, _ := inst.buildCodexCommandWithPrompt("codex", prompt)
				if !strings.HasSuffix(cmd, " -- "+shellescape.Quote(prompt)) {
					t.Fatal("expected inline fallback for a directory symlink")
				}
				if files, err := os.ReadDir(target); err != nil || len(files) != 0 {
					t.Fatalf("expected empty symlink target, got %v, %v", files, err)
				}
				return
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			old := filepath.Join(dir, "test.prompt")
			if kind == "file-link" {
				if err := os.Symlink(filepath.Join(target, "unexpected"), old); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(old, []byte("old"), 0o644); err != nil {
				t.Fatal(err)
			}
			cmd, _ := inst.buildCodexCommandWithPrompt("codex", prompt)
			path := stagedPromptPath(t, cmd)
			for name, want := range map[string]os.FileMode{dir: 0o700, path: 0o600} {
				if info, err := os.Lstat(name); err != nil || info.Mode().Perm() != want || info.Mode()&os.ModeSymlink != 0 {
					t.Errorf("want private path %s with mode %o, got %v, %v", name, want, info, err)
				}
			}
			if _, err := os.Stat(filepath.Join(target, "unexpected")); !os.IsNotExist(err) {
				t.Fatal("wrote through an existing link")
			}
		})
	}
}

func TestSpawnPromptFailedLaunchCleansStage(t *testing.T) {
	skipIfNoTmuxBinary(t)
	for _, tool := range []string{"codex", "deepseek"} {
		t.Run(tool, func(t *testing.T) {
			fake := fakeDshPath(t)
			isolatedHomeDir(t)
			t.Setenv("DSH_HOME", "")
			withConfig(t, &UserConfig{DeepSeek: DeepSeekSettings{Command: fake, ConfigDir: t.TempDir(), Profile: "headless"}})
			i := NewInstanceWithTool("staged", filepath.Join(t.TempDir(), "gone"), tool)
			t.Cleanup(func() { clearSpawnFailureRecord(i.ID) })
			var err error
			if tool == "deepseek" {
				i.DeepSeekTask = largeSpawnPrompt()
				err = i.Start()
			} else {
				err = i.StartWithMessage(largeSpawnPrompt())
			}
			if err == nil || !strings.Contains(err.Error(), "failed to start tmux session") {
				t.Fatalf("expected tmux launch failure, got %v", err)
			}
			dir, err := runtimeDataPath("start-prompts")
			if err != nil {
				t.Fatal(err)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Fatalf("want empty staging directory, got %v, %v", files, err)
			}
		})
	}
}

func TestSpawnPromptRoundTripAndReplay(t *testing.T) {
	withTempHome(t)
	for _, prompt := range []string{largeSpawnPrompt() + "\n\n", strings.Repeat("'", 3700)} {
		i := &Instance{ID: "replay", Tool: "antigravity", Command: "agy"}
		cmd, _ := i.buildAntigravityCommandWithPrompt(prompt)
		if len(cmd) >= tmuxCommandLimitBytes {
			t.Errorf("quoted command too long: %d bytes", len(cmd))
		}
		run := func() ([]byte, error) {
			return exec.Command("bash", "-c", `agy() { printf '%s' "$1"; }; `+cmd).Output()
		}
		if out, err := run(); err != nil || string(out) != "--prompt-interactive="+prompt {
			t.Errorf("lost prompt bytes: got %d bytes, %v", len(out), err)
		}
		if out, err := run(); err == nil || len(out) != 0 {
			t.Errorf("replayed consumed prompt: %d bytes, %v", len(out), err)
		}
	}
}

func TestSpawnPromptInlineFallback(t *testing.T) {
	withTempHome(t)
	dir, err := runtimeDataPath("start-prompts")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	i := &Instance{ID: "fallback", Tool: "codex"}
	prompt := largeSpawnPrompt()
	cmd, embedded := i.buildCodexCommandWithPrompt("codex", prompt)
	if !embedded || cmd != i.buildCodexCommand("codex")+" -- "+shellescape.Quote(prompt) {
		t.Fatal("a staging error should preserve the original quoted operand")
	}
}

func TestSpawnPromptReaperOwnsOnlyThisLaunch(t *testing.T) {
	withTempHome(t)
	first := &Instance{ID: "retry", Tool: "codex"}
	next := &Instance{ID: first.ID, Tool: first.Tool}
	firstCmd, _ := first.buildCodexCommandWithPrompt("codex", largeSpawnPrompt())
	nextCmd, _ := next.buildCodexCommandWithPrompt("codex", largeSpawnPrompt())
	a, b := stagedPromptPath(t, firstCmd), stagedPromptPath(t, nextCmd)
	if a == b {
		t.Fatal("launches must own distinct staged paths")
	}
	first.finishSecretLaunchEnvFiles(os.ErrInvalid)
	if _, err := os.Stat(a); !os.IsNotExist(err) {
		t.Fatalf("failed launch retained its prompt: %v", err)
	}
	if _, err := os.Stat(b); err != nil {
		t.Fatalf("cleanup affected the next launch: %v", err)
	}
}

// systemd-run expands braced variables in the tmux command before the pane
// shell has read the staged file. Model that pass even on hosts without systemd.
func TestCodexStagedPromptSurvivesSystemdExpansion(t *testing.T) {
	withTempHome(t)
	inst := &Instance{ID: "codex-scope", Tool: "codex"}
	braced := regexp.MustCompile(`\$\{[^}]*\}`)
	for _, prompt := range []string{strings.Repeat("x", 14<<10), largeSpawnPrompt() + "\n\n", "x" + strings.Repeat("\n", (64<<10)-1)} {
		cmd, _ := inst.buildCodexCommandWithPrompt("codex", prompt)
		cmd = braced.ReplaceAllString(cmd, "")
		assertLaunchCommandFitsAndDelivers(t, cmd, " -- ", prompt)
	}
}
