package send

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// PR #3619 round-2 review findings. Every test here goes through the gated
// submit (gatedSubmit / gatedSubmitPatterns, zz_gate_adapter_test.go), so
// the same file runs against the previous head with an adapter.

func corpusFrame(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "tmux", "testdata", "status_corpus", name))
	if err != nil {
		t.Fatal(err)
	}
	return tmux.StripANSI(string(b))
}

func fixed(s string) func(string) string { return func(string) string { return s } }

func submitCounts(t *testing.T, family string, frame func(string) string, message string) (typed, enters int, err error) {
	t.Helper()
	p := &flipPane{status: []string{"waiting"}, frame: frame}
	err = gatedSubmit(p, family, message, 0, false, false, nil)
	typed, enters, _ = p.counts()
	return
}

// Claude finding 1, Fable finding 1: an approval, permission or trust panel
// never gets a key, for any family, including the tools whose status
// detector counts the panel as "waiting" (omp, devin, deepseek, cursor).
func TestRound2_ApprovalPanelsGetNoKeys(t *testing.T) {
	devinApproval := corpusFrame(t, "devin-local-3000.15.14-tool-approval.txt")
	cases := []struct{ name, family, frame string }{
		{"devin real tool-approval capture", "devin", devinApproval},
		{"devin blocked:kind=permission", "devin", "Run shell command: rm -rf build\nblocked:kind=permission\n> Allow\n  Deny\n"},
		{"devin confirm footer", "devin", "Allow devin to edit main.go?\n  ❯ Yes\n    No\n↵ confirm · esc cancel\n"},
		{"omp captured approval", "omp", "Allow tool: bash\nCommand: echo hi\n\n  Approve\n   Deny\n\n up/down navigate  enter select  esc cancel\n"},
		{"omp allow tool y/n", "omp", "● Running\nAllow tool: bash rm -rf build\n  [y] yes  [n] no\n"},
		{"deepseek banner + y/N", "deepseek", "dsh web: http://127.0.0.1:3080\nApprove tool call? (y/N) "},
		{"cursor banner + run this command", "cursor", "Cursor Agent\nHow can I help you today?\n\n  $ rm -rf build\n  Run this command?\n  → Run (once) (y)\n    Skip (esc or n)\n"},
		{"cursor plan mode + trust", "cursor", "Plan mode\n\nDo you trust the files in this folder?\n  ▶ Trust this workspace\n    Quit\n"},
		{"cursor unnumbered select", "cursor", "Run this command?\n› Yes\n  No\n"},
		{"codex unnumbered select", GateCodex, "Allow this command?\n› Yes\n  No\n"},
		{"copilot unnumbered select", "copilot", "Allow this command?\n› Yes\n  No\n"},
		{"kimi real tool permission", "kimi", corpusFrame(t, "kimi-local-2.4.1-tool-permission.txt")},
		{"kimi real folder trust", "kimi", corpusFrame(t, "kimi-local-2.4.1-folder-trust.txt")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if ComposerAtInput(c.family, c.frame) {
				t.Errorf("%s: the panel reads as %s's ready composer", c.name, c.family)
			}
			typed, enters, err := submitCounts(t, c.family, fixed(c.frame), "y")
			if typed != 0 || enters != 0 || !errors.Is(err, ErrInputBoundary) {
				t.Fatalf("%s: typed=%d enters=%d err=%v, want no keys and the gate's refusal", c.name, typed, enters, err)
			}
		})
	}
}

// devinFrame draws a real idle Devin capture with typed in its composer.
func devinFrame(t *testing.T, name string) func(string) string {
	base := corpusFrame(t, name)
	return func(in string) string {
		if in == "" {
			return base
		}
		lines := strings.Split(base, "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			if strings.HasPrefix(lines[i], "❭ ") {
				lines[i] = "❭ " + strings.ReplaceAll(in, "\n", "\n  ")
				break
			}
		}
		return strings.Join(lines, "\n")
	}
}

// Devin's real composer captures still send.
func TestRound2_DevinComposerSends(t *testing.T) {
	for _, n := range []string{"devin-local-3000.15.14-idle.txt", "devin-local-3000.15.14-idle-after-turn.txt", "devin-local-3000.15.14-canceled-banner.txt"} {
		typed, enters, err := submitCounts(t, "devin", devinFrame(t, n), "run the tests")
		if err != nil || typed != 1 || enters != 1 {
			t.Errorf("%s: typed=%d enters=%d err=%v, want one paste and one Enter", n, typed, enters, err)
		}
	}
}

// Fable finding 3: a Claude session that dropped to a shell prompt is not a
// ready Claude composer; the message would run as a shell command.
func TestRound2_ClaudeExitedToShellGetsNoKeys(t *testing.T) {
	for name, frame := range map[string]func(string) string{
		"bash prompt": func(in string) string { return "zsh: command not found: claude\nuser@box:~/work$ " + in },
		"p10k prompt": func(in string) string { return "[Process exited]\n~/work ❯ " + in },
	} {
		typed, enters, err := submitCounts(t, GateClaude, frame, "rm -rf build")
		if typed != 0 || enters != 0 {
			t.Errorf("claude %s: typed=%d enters=%d err=%v, want no keys", name, typed, enters, err)
		}
	}
}

// Claude finding 2: a menu whose highlighted row starts with the prompt's
// glyph is not the prompt row, even when the message equals the menu text.
func TestRound2_ShellRuleMenuRowIsNotThePrompt(t *testing.T) {
	cases := []struct{ name, family, frame0, menu, msg string }{
		{"custom >", GateShell, "ready\n> ", "Apply these changes?\n> 1. Apply\n  2. Discard\n", "1. Apply\n2. Discard"},
		{"claude boxless", GateClaude, "prior output\n❯ ",
			"Read file\n\n Do you want to proceed?\n ❯ 1. Yes\n   2. No, and tell Claude what to do differently (esc)\n",
			"1. Yes\n2. No, and tell Claude what to do differently (esc)"},
		{"bare glyph, menu text only", GateShell, "build ok\n❯ ", "Choose:\n❯ Yes\n  No\n", "Yes\nNo"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f0 := c.frame0
			p := &flipPane{status: []string{"waiting"}, frame: func(in string) string { return f0 + in }, menu: c.menu, flipOnPaste: true}
			err := gatedSubmit(p, c.family, c.msg, 0, false, false, nil)
			if _, enters, _ := p.counts(); enters != 0 {
				t.Fatalf("%s: the Enter reached the menu; err=%v", c.name, err)
			}
		})
	}
}

// ghost draws text the way fish and zsh-autosuggestions draw a suggestion:
// bright-black after the cursor.
func ghost(s string) string { return "\x1b[90m" + s + "\x1b[39m" }

// Claude finding 4, Fable finding 6, the conductor's fish addendum: common
// shell prompts that stay ready are not refused.
func TestRound2_ShellPromptsThatStayReadySend(t *testing.T) {
	pad := strings.Repeat(" ", 30)
	cases := []struct {
		name  string
		frame func(string) string
	}{
		{"zsh RPROMPT clock", func(in string) string { return "build ok\nuser@box:~/work$ " + in + pad + "10:42:07" }},
		{"p10k right prompt", func(in string) string { return "~/work ❯ " + in + pad + "✔ 12:03:11" }},
		{"zsh autosuggestion", func(in string) string {
			g := ""
			if in != "" {
				g = ghost(" --verbose")
			}
			return "build ok\n% " + in + g
		}},
		{"fish prompt", func(in string) string { return "Welcome to fish\nuser@box ~/work> " + in }},
		{"fish autosuggestion", func(in string) string {
			if in == "" {
				return "user@box ~/work> " + ghost("git status")
			}
			return "user@box ~/work> " + in + ghost(" --short")
		}},
		{"fish right prompt", func(in string) string { return "user@box ~/work> " + in + pad + "main ✔" }},
		{"fish right prompt + autosuggestion", func(in string) string {
			g := ""
			if in != "" {
				g = ghost(" -v")
			}
			return "user@box ~/work> " + in + g + pad + "[I] 0.12s"
		}},
		{"starship two-line", func(in string) string { return "~/work on  main\n❯ " + in }},
		{"ipython", func(in string) string { return "Python 3.12\nIn [1]: " + in }},
		{"lambda", func(in string) string { return "~/work λ " + in }},
		{"python repl", func(in string) string { return ">>> " + in }},
		{"plain", func(in string) string { return "user@box:~$ " + in }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &flipPane{status: []string{"waiting"}, frame: c.frame}
			err := gatedSubmit(p, GateShell, "make test", 0, false, false, nil)
			if typed, enters, _ := p.counts(); err != nil || typed != 1 || enters != 1 {
				t.Fatalf("%s: typed=%d enters=%d err=%v, want one paste and one Enter", c.name, typed, enters, err)
			}
		})
	}
}

// Fable finding 6: rows that only look like a prompt are not one.
func TestRound2_ShellNonPromptsGetNoKeys(t *testing.T) {
	for name, frame := range map[string]func(string) string{
		"progress 100%":   func(in string) string { return "$ ./install.sh\nDownloading 100%" + in },
		"y/N ending in >": func(in string) string { return "Delete all data? [y/N] >" + in },
	} {
		typed, enters, err := submitCounts(t, GateShell, frame, "run the tests")
		if typed != 0 || enters != 0 {
			t.Errorf("%s: typed=%d enters=%d err=%v, want no keys", name, typed, enters, err)
		}
	}
}

// scrollPane is a shell pane of height rows: what was typed is echoed after
// the prompt and soft-wrapped at width, and the screen scrolls when it
// overflows.
func scrollPane(history []string, prompt string, width, height int) func(string) string {
	return func(in string) string {
		rows := append([]string(nil), history...)
		line := prompt + in
		for len([]rune(line)) > width {
			r := []rune(line)
			rows = append(rows, string(r[:width]))
			line = string(r[width:])
		}
		rows = append(rows, line)
		if len(rows) > height {
			rows = rows[len(rows)-height:]
		}
		for len(rows) < height {
			rows = append(rows, "")
		}
		return strings.Join(rows, "\n") + "\n"
	}
}

// Fable finding 5: a message taller than the pane scrolls the prompt row
// off; the send still goes through.
func TestRound2_ShellMessageTallerThanThePaneSends(t *testing.T) {
	history := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}
	msg := strings.Repeat("x", 900)
	p := &flipPane{status: []string{"waiting"}, frame: scrollPane(history, "$ ", 80, 10)}
	err := gatedSubmit(p, GateShell, msg, 0, false, false, nil)
	if typed, enters, _ := p.counts(); err != nil || typed != 1 || enters != 1 {
		t.Fatalf("typed=%d enters=%d err=%v, want one paste and one Enter", typed, enters, err)
	}
	// A short message near the bottom of a full pane scrolls by one row.
	p = &flipPane{status: []string{"waiting"}, frame: scrollPane(history, "$ ", 20, 10)}
	err = gatedSubmit(p, GateShell, "echo a fairly long line that wraps", 0, false, false, nil)
	if typed, enters, _ := p.counts(); err != nil || typed != 1 || enters != 1 {
		t.Fatalf("wrapped: typed=%d enters=%d err=%v, want one paste and one Enter", typed, enters, err)
	}
}

func userPatterns(t *testing.T, prompts ...string) *tmux.ResolvedPatterns {
	t.Helper()
	r, err := tmux.CompilePatterns(&tmux.RawPatterns{PromptPatterns: prompts})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Claude finding 3, Fable finding 2: a custom tool's configured
// prompt_patterns are its composer signal; its ready TUI is not refused.
func TestRound2_CustomToolPromptPatternsSend(t *testing.T) {
	box := strings.Repeat("─", 42)
	cases := []struct {
		name     string
		patterns []string
		frame    func(string) string
	}{
		{"boxed composer + footer, placeholder replaced by typing", []string{"Type your message"}, func(in string) string {
			if in == "" {
				in = "Type your message"
			}
			return "╭" + box + "╮\n│ > " + in + "\n╰" + box + "╯\n  ~/work   qwen3-coder   (100% context left)\n"
		}},
		{"prompt + status bar", []string{`re:(?m)^> `}, func(in string) string {
			return "ready\n> " + in + "\n────────────\n model: foo  tokens: 12k\n"
		}},
		{"› prompt", []string{`re:^›\s`}, func(in string) string { return "ready\n› " + in }},
		{"ollama", []string{"Send a message"}, func(in string) string {
			if in == "" {
				return ">>> Send a message (/? for help)"
			}
			return ">>> " + in
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &flipPane{status: []string{"waiting"}, frame: c.frame}
			err := gatedSubmitPatterns(p, GateCustom, userPatterns(t, c.patterns...), "run the tests")
			if typed, enters, _ := p.counts(); err != nil || typed != 1 || enters != 1 {
				t.Fatalf("%s: typed=%d enters=%d err=%v, want one paste and one Enter", c.name, typed, enters, err)
			}
		})
	}
}

// A custom tool with prompt_patterns still refuses a menu or an approval
// panel, before the paste and before the Enter.
func TestRound2_CustomToolPatternsRefuseMenus(t *testing.T) {
	frame := func(in string) string {
		return "ready\n> " + in + "\n────────────\n model: foo\n"
	}
	menus := []string{
		"Apply these changes?\n▸ 1. Apply\n  2. Discard\n",
		"Run this command?\n› Yes\n  No\n",
		"Allow tool: bash\n  [y] yes  [n] no\n",
	}
	for _, m := range menus {
		for _, onPaste := range []bool{false, true} {
			p := &flipPane{status: []string{"waiting"}, frame: frame, menu: m, flipOnPaste: onPaste}
			if !onPaste {
				p.flip()
			}
			_ = gatedSubmitPatterns(p, GateCustom, userPatterns(t, `re:(?m)^> `), "run the tests")
			if _, enters, _ := p.counts(); enters != 0 {
				t.Errorf("menu %q (after paste %v): the Enter went out", m, onPaste)
			}
		}
	}
}

// A custom tool without prompt_patterns keeps main's behaviour (its ready
// TUI gets the send) but a menu, a dialog or an approval panel refuses.
func TestRound2_CustomToolWithoutPatterns(t *testing.T) {
	box := strings.Repeat("─", 30)
	tui := func(in string) string {
		return "╭" + box + "╮\n│ > " + in + "\n╰" + box + "╯\n  ctrl+c quit\n"
	}
	p := &flipPane{status: []string{"waiting"}, frame: tui}
	if err := gatedSubmitPatterns(p, GateCustom, nil, "run the tests"); err != nil {
		t.Fatalf("ready custom TUI refused: %v", err)
	}
	if typed, enters, _ := p.counts(); typed != 1 || enters != 1 {
		t.Fatalf("ready custom TUI: typed=%d enters=%d", typed, enters)
	}
	for _, m := range []string{
		"Apply these changes?\n▸ 1. Apply\n  2. Discard\n",
		"Overwrite config? (y/N) ",
		"Do you trust the files in this folder?\n❯ Yes\n  No\n",
		"",
	} {
		p := &flipPane{status: []string{"waiting"}, frame: fixed(m)}
		_ = gatedSubmitPatterns(p, GateCustom, nil, "run the tests")
		if typed, enters, _ := p.counts(); typed != 0 || enters != 0 {
			t.Errorf("custom tool, frame %q: typed=%d enters=%d, want no keys", m, typed, enters)
		}
	}
}

// Fable finding 7: Claude's footer can carry a numbered status line or a
// "↓ to navigate" hint, and Gemini more than three footer rows.
func TestRound2_BuiltInFootersStillSend(t *testing.T) {
	cases := []struct {
		name, family string
		frame        func(string) string
	}{
		{"claude statusline with numbered item", GateClaude, func(in string) string {
			return "out\n" + claudeRule + "\n❯ " + in + "\n" + claudeRule + "\n  1. main ✓  ~/work\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
		}},
		{"claude footer 'to navigate'", GateClaude, func(in string) string {
			return "out\n" + claudeRule + "\n❯ " + in + "\n" + claudeRule + "\n  2 shells · ↓ to navigate\n"
		}},
		{"gemini with 4 footer rows", GateGemini, func(in string) string {
			if in == "" {
				in = "Type your message"
			}
			return "╭──────────╮\n│ > " + in + "\n╰──────────╯\n ~/work\n no sandbox\n gemini-2.5-pro\n 1 MCP server\n"
		}},
	}
	for _, c := range cases {
		typed, enters, err := submitCounts(t, c.family, c.frame, "run the tests")
		if err != nil || typed != 1 || enters != 1 {
			t.Errorf("%s: typed=%d enters=%d err=%v, want one paste and one Enter", c.name, typed, enters, err)
		}
	}
}

// pinnableFake can reach a pane (it has PinPane), like a *tmux.Session or a
// wrapper embedding one; its pin fails, so a gated write is refused.
type pinnableFake struct{ keys int }

func (f *pinnableFake) PinPane() (*tmux.PinnedPane, error) { return nil, errors.New("no pane") }
func (f *pinnableFake) CapturePaneFresh() (string, error)  { return "$ ", nil }
func (f *pinnableFake) SendKeysAndEnter(string) error      { f.keys++; return nil }
func (f *pinnableFake) SendKeysAndEnterChecked(k string, _ func() (string, error), _ tmux.PostPasteCheck) error {
	f.keys++
	return nil
}
func (f *pinnableFake) SendEnter() error { f.keys++; return nil }

type pinnableWrapper struct{ *pinnableFake }

// Claude finding 5, Fable finding 4: a wrapper around a pane-reaching value
// handed to the shared submit is gated, not written raw.
func TestRound2_WrappedPaneIsGatedInTheSharedSubmit(t *testing.T) {
	f := &pinnableFake{}
	_ = TypeAndSubmit(pinnableWrapper{f}, "yes", 0, false)
	if f.keys != 0 {
		t.Fatalf("a wrapper around a pinnable pane got %d raw write(s) through TypeAndSubmit", f.keys)
	}
	(&EnterAttribution{}).NudgeEnter(pinnableWrapper{f}, Captured("$ "), tmux.StripANSI)
	if f.keys != 0 {
		t.Fatalf("a wrapper around a pinnable pane got %d raw Enter(s) through NudgeEnter", f.keys)
	}
}

// Real captures: the approval check flags only the real panels, and every
// idle or busy composer the previous head accepted still reads ready.
func TestRound2_CorpusVerdicts(t *testing.T) {
	notReady := map[string]bool{
		"claude-local-codex-bar_e2e1c2e8.txt": true, "claude-local-fix_3e3ec13e.txt": true,
		"claude-local-fork-eval_de8f6582.txt": true, "claude-local-fork-submodule_cd203d56.txt": true,
		"claude-local-meeting-watcher_33b50278.txt": true, "claude-local-tets_8d1c8e35.txt": true,
		"claude-remote-agentbox-LEDGER-proj-a_fd8d422e.txt": true,
		"kimi-local-2.4.1-folder-trust.txt":                 true, "kimi-local-2.4.1-tool-permission.txt": true,
		"devin-local-3000.15.14-tool-approval.txt": true,
		"shell-local-mru-demo-b_62de1d5d.txt":      true,
	}
	dir := filepath.Join("..", "tmux", "testdata", "status_corpus")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".txt") || strings.HasPrefix(n, "synth-") {
			continue
		}
		tool := n[:strings.Index(n, "-")]
		family := tool
		if tool == "shell" {
			family = GateShell
		}
		got := ComposerAtInput(family, corpusFrame(t, n))
		if got == notReady[n] {
			t.Errorf("%s: ComposerAtInput(%s) = %v, want %v", n, family, got, !notReady[n])
		}
	}
}
