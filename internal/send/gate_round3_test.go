package send

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// PR #3619 round-3 review findings. Like the round-2 tests, every send here
// goes through the gated submit adapters (zz_gate_adapter_test.go), so this
// file also runs against the previous head.

// gateCapture reads a real capture under testdata/gate (ANSI kept).
func gateCapture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "gate", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type r3Family struct {
	name, family string
	patterns     []string
	frame        func(string) string
}

// r3ReadyFamilies are ready panes of every family whose composer is not
// framed above and below by the tool itself, and so used to be read
// together with the transcript and the typed text.
func r3ReadyFamilies(t *testing.T) []r3Family {
	rule := strings.Repeat("─", 60)
	var codex r3Family
	for _, f := range gateFamilies() {
		if f.family == GateCodex {
			codex = r3Family{name: "codex", family: GateCodex, frame: f.frame}
		}
	}
	return []r3Family{
		codex,
		{name: "codex real capture", family: GateCodex, frame: func(in string) string {
			return replaceLastRowWithPrefix(corpusFrame(t, "codex-local-tets_33bbc6cf.txt"), "› ", "› "+indentRest(in, "  "), "Ask Codex to do anything")
		}},
		{name: "pi", family: "pi", frame: func(in string) string {
			return " done.\n\n" + rule + "\n" + in + "\n" + rule + "\n~ • tets\n↑5.9k ↓77 R5.5k CH96.6% $0.034 (sub) 2.1%/272k (auto)\n"
		}},
		{name: "copilot", family: "copilot", frame: func(in string) string { return "ready\n\ncopilot> " + in }},
		{name: "cursor ›", family: "cursor", frame: func(in string) string {
			return "Cursor Agent\nHow can I help you today?\n\n › " + in + "\n\n  Auto · ~/work\n"
		}},
		{name: "custom with patterns", family: GateCustom, patterns: []string{`re:(?m)^> `}, frame: func(in string) string {
			return "ready\n> " + in + "\n────────────\n model: foo  tokens: 12k\n"
		}},
	}
}

// replaceLastRowWithPrefix puts row in place of the last row of frame that
// starts with prefix; when in is empty the row keeps placeholder.
func replaceLastRowWithPrefix(frame, prefix, row, placeholder string) string {
	lines := strings.Split(frame, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], prefix) {
			if strings.TrimSpace(row) == strings.TrimSpace(prefix) {
				row = prefix + placeholder
			}
			lines[i] = row
			break
		}
	}
	return strings.Join(lines, "\n")
}

func r3Submit(t *testing.T, f r3Family, frame func(string) string, msg string) (typed, enters int, err error) {
	t.Helper()
	p := &flipPane{status: []string{"waiting"}, frame: frame}
	if f.patterns != nil {
		err = gatedSubmitPatterns(p, f.family, userPatterns(t, f.patterns...), msg)
	} else {
		err = gatedSubmit(p, f.family, msg, 0, false, false, nil)
	}
	typed, enters, _ = p.counts()
	return
}

// Claude finding 1, Fable finding 1: a message that itself carries an
// approval cue is ours, not the tool's; the Enter goes out.
func TestRound3_ApprovalCueInTheMessageSends(t *testing.T) {
	msgs := []string{
		"Reply (y/n) when done",
		"Do you want to proceed with the refactor? Say so.",
		"Is it ok to run this command? npm test",
		"Should I merge? Reply (y/n).",
		"When the panel says enter to confirm, stop and tell me",
		"The CI asks: do you trust the files in this folder",
		"Finding: devin shows ↵ confirm · esc cancel",
		"Pick one:\n1. rebase\n2. merge",
	}
	for _, f := range r3ReadyFamilies(t) {
		for _, m := range msgs {
			typed, enters, err := r3Submit(t, f, f.frame, m)
			if err != nil || typed != 1 || enters != 1 {
				t.Errorf("%s, message %q: typed=%d enters=%d err=%v, want one paste and one Enter", f.name, m, typed, enters, err)
			}
		}
	}
}

// Fable finding 1: transcript rows above the composer are not the input
// surface, whatever they quote.
func TestRound3_ApprovalCueInTheTranscriptSends(t *testing.T) {
	transcripts := []string{
		"• I ran apt: \"Do you want to continue? [Y/n]\" and answered n.\n",
		"• Summary: the script asked Overwrite? (y/N) and I declined.\n",
		"  The dialog footer read: enter to confirm, esc to cancel\n",
		"• I can rebase now. Do you want to proceed with that?\n",
	}
	for _, f := range r3ReadyFamilies(t) {
		for _, tr := range transcripts {
			frame := func(in string) string { return tr + f.frame(in) }
			typed, enters, err := r3Submit(t, f, frame, "run the tests")
			if err != nil || typed != 1 || enters != 1 {
				t.Errorf("%s, transcript %q: typed=%d enters=%d err=%v, want one paste and one Enter", f.name, strings.TrimSpace(tr), typed, enters, err)
			}
		}
	}
}

// Claude finding 2: oh-my-zsh's default theme and powerline themes are
// ready shell prompts.
func TestRound3_ZshThemesSend(t *testing.T) {
	for name, prompt := range map[string]string{
		"robbyrussell clean":  "➜  work git:(main) ",
		"robbyrussell dirty":  "➜  work git:(main) ✗ ",
		"robbyrussell no vcs": "➜  work ",
		"agnoster":            "\ue0b0 user@box \ue0b0 ~/work \ue0b0 main \ue0b0 ",
		"powerline thin":      "~/work \ue0b1 ",
	} {
		pr := prompt
		p := &flipPane{status: []string{"waiting"}, frame: func(in string) string { return "build ok\n" + pr + in }}
		err := gatedSubmit(p, GateShell, "echo hi", 0, false, false, nil)
		if typed, enters, _ := p.counts(); err != nil || typed != 1 || enters != 1 {
			t.Errorf("%s: typed=%d enters=%d err=%v, want one paste and one Enter", name, typed, enters, err)
		}
	}
	// A selection whose cursor sits on its last option is not a prompt.
	p := &flipPane{status: []string{"waiting"}, frame: fixed("Retry the deploy?\n  Retry\n➜ Cancel\n")}
	_ = gatedSubmit(p, GateShell, "y", 0, false, false, nil)
	if typed, enters, _ := p.counts(); typed != 0 || enters != 0 {
		t.Errorf("highlighted last option read as a robbyrussell prompt: typed=%d enters=%d", typed, enters)
	}
}

// Claude finding 3, Fable finding 5: panels with wording no list knows are
// refused by their shape, for every family.
func TestRound3_UnknownWordingPanelsGetNoKeys(t *testing.T) {
	rule := strings.Repeat("─", 60)
	cases := []struct {
		name, family string
		patterns     []string
		frame        string
	}{
		{"cursor accept/reject", "cursor", nil, "Cursor Agent\nHow can I help you today?\n\n  Write main.go (+12 -3)\n  → Accept\n    Reject\n"},
		{"cursor numbered, no highlight", "cursor", nil, "Cursor Agent\nHow can I help you today?\n\n  Run: rm -rf build\n  1. Run\n  2. Skip\n"},
		{"cursor accept (y) / reject (n)", "cursor", nil, "Cursor Agent\nPlan mode\n\n  Edit main.go (+3 -1)\n  → Accept (y)\n    Reject (n)\n"},
		{"cursor run, no question", "cursor", nil, "How can I help you today?\n\n  $ rm -rf build\n  Run command\n  → Run (once)\n    Skip\n"},
		{"cursor select under a colon", "cursor", nil, "Plan mode\n\nChoose an action:\n› Apply\n  Discard\n"},
		{"deepseek allow/deny keys", "deepseek", nil, "dsh web: http://127.0.0.1:3080\nExecute shell: rm -rf build\n[a] allow once  [d] deny\n"},
		{"deepseek permission select", "deepseek", nil, "dsh web: http://127.0.0.1:3080\nPermission required: write main.go\n> Allow\n  Deny\n"},
		{"deepseek approve list", "deepseek", nil, "dsh web: http://127.0.0.1:3080\n\nTool call: shell rm -rf build\n> Approve\n  Deny\n"},
		{"omp select above a $", "omp", nil, "Permission: bash rm -rf build\n  > Allow\n    Deny\n$ "},
		{"omp approve/deny, header scrolled off", "omp", nil, "Command: rm -rf build\n\n  Approve\n   Deny\n> "},
		{"omp real slash-command popup", "omp", nil, tmux.StripANSI(gateCapture(t, "omp-19.7.0-slash-menu.txt"))},
		{"omp real setup select", "omp", nil, tmux.StripANSI(gateCapture(t, "omp-19.7.0-setup-provider-select.txt"))},
		{"codex select, no question", GateCodex, nil, "Command needs approval\n› Yes\n  No\n"},
		{"copilot select, no question", "copilot", nil, "Tool wants to run rm\n› Allow\n  Deny\n"},
		{"devin ruled select", "devin", nil, "● Running command\n" + rule + "\n❭ Allow\n  Deny\n" + rule + "\n"},
		{"custom pattern: select on the glyph", GateCustom, []string{`re:(?m)^> `}, "Tool wants to run rm -rf\n> Allow\n  Deny\n"},
		{"custom pattern: ruled select", GateCustom, []string{`re:(?m)^> `}, "Run rm -rf build?\n" + rule + "\n> Allow\n  Deny\n" + rule + "\n"},
		{"custom, no patterns: select", GateCustom, nil, "Tool wants to run rm -rf\n> Allow\n  Deny\n"},
		{"gemini boxed select", GateGemini, nil, "Allow rm?\n╭" + rule + "╮\n│ > Yes\n│   No\n╰" + rule + "╯\n"},
		{"claude ruled select", GateClaude, nil, "Bash(rm -rf build)\n" + rule + "\n❯ Yes\n  No\n" + rule + "\n  Esc to reject\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := r3Family{name: c.name, family: c.family, patterns: c.patterns}
			typed, enters, err := r3Submit(t, f, fixed(c.frame), "y")
			if typed != 0 || enters != 0 || !errors.Is(err, ErrInputBoundary) {
				t.Fatalf("typed=%d enters=%d err=%v, want no keys and the gate's refusal", typed, enters, err)
			}
		})
	}
}

// Fable findings 5 and 6: a panel drawn after the paste gets no Enter,
// including a custom tool whose pattern sits at column 0.
func TestRound3_PanelAfterThePasteGetsNoEnter(t *testing.T) {
	var codex, cursor r3Family
	for _, f := range r3ReadyFamilies(t) {
		switch f.name {
		case "codex":
			codex = f
		case "cursor ›":
			cursor = f
		}
	}
	custom := r3Family{name: "custom", family: GateCustom, patterns: []string{`re:(?m)^> `}, frame: func(in string) string {
		return "ready\n> " + in + "\n────────────\n model: foo  tokens: 12k\n"
	}}
	customNoPat := r3Family{name: "custom no patterns", family: GateCustom, frame: func(in string) string {
		return "╭" + strings.Repeat("─", 30) + "╮\n│ > " + in + "\n╰" + strings.Repeat("─", 30) + "╯\n  ctrl+c quit\n"
	}}
	cases := []struct {
		name string
		f    r3Family
		menu string
	}{
		{"custom pattern -> select, no question", custom, "ready\n> Allow\n  Deny\n"},
		{"custom pattern -> other text on the row", custom, "ready\nPermission required: press Enter to allow\n"},
		{"custom no patterns -> select", customNoPat, "Tool wants rm\n> Allow\n  Deny\n"},
		{"cursor -> accept/reject", cursor, "Plan mode\n\n  Edit main.go\n  → Accept\n    Reject\n"},
		{"codex -> select, no question", codex, "Command needs approval\n› Yes\n  No\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &flipPane{status: []string{"waiting"}, frame: c.f.frame, menu: c.menu, flipOnPaste: true}
			var err error
			if c.f.patterns != nil {
				err = gatedSubmitPatterns(p, c.f.family, userPatterns(t, c.f.patterns...), "y")
			} else {
				err = gatedSubmit(p, c.f.family, "y", 0, false, false, nil)
			}
			if _, enters, _ := p.counts(); enters != 0 {
				t.Fatalf("the Enter reached the panel; err=%v", err)
			}
		})
	}
}

// A panel drawn after the paste whose option rows are words of the typed
// message ("Yes", "No") is still the tool's panel, not our text.
func TestRound3_PanelRowsThatAreWordsOfTheMessageAreNotOurs(t *testing.T) {
	for _, f := range r3ReadyFamilies(t) {
		p := &flipPane{status: []string{"waiting"}, frame: f.frame, menu: "Command needs approval\n› Yes\n  No\n", flipOnPaste: true}
		msg := "Yes, go ahead. No rush on the docs."
		if f.patterns != nil {
			_ = gatedSubmitPatterns(p, f.family, userPatterns(t, f.patterns...), msg)
		} else {
			_ = gatedSubmit(p, f.family, msg, 0, false, false, nil)
		}
		if _, enters, _ := p.counts(); enters != 0 {
			t.Errorf("%s: the Enter reached a Yes/No panel drawn after the paste", f.name)
		}
	}
}

// ompFrame is the real omp 19.7.0 composer with in typed on its input row.
func ompFrame(t *testing.T) func(string) string {
	idle := gateCapture(t, "omp-19.7.0-idle.txt")
	typed := gateCapture(t, "omp-19.7.0-typed.txt")
	return func(in string) string {
		if in == "" {
			return idle
		}
		// A further row stands behind three spaces in the colour of the frame.
		in = strings.ReplaceAll(in, "\n", "\n\x1b[38;2;0;180;255m   \x1b[38;2;229;229;231m")
		return strings.Replace(typed, "run the tests", in, 1)
	}
}

// Fable finding 3: OMP can be sent to. Real captures of every family that
// had only a status detector (omp, deepseek) send, and cursor's composer
// from its shipped bundle does too.
func TestRound3_DetectorToolsSendToAReadyPane(t *testing.T) {
	dsh := strings.TrimRight(gateCapture(t, "dsh-0.3.0-rc.2-web-ready.txt"), "\n")
	box := strings.Repeat("─", 50)
	cases := []r3Family{
		{name: "omp real capture", family: "omp", frame: ompFrame(t)},
		{name: "deepseek real capture", family: "deepseek", frame: func(in string) string {
			if in == "" {
				return dsh + "\n"
			}
			return dsh + "\n" + in + "\n"
		}},
		{name: "cursor box (cursor-agent 2026.12 bundle)", family: "cursor", frame: func(in string) string {
			if in == "" {
				in = "Plan, search, build anything"
			}
			return "  Cursor Agent\n\n ┌" + box + "┐\n │ → " + in + " │\n └" + box + "┘\n  Claude 4.5 Sonnet · 0%\n"
		}},
	}
	for _, f := range cases {
		typed, enters, err := r3Submit(t, f, f.frame, "run the tests")
		if err != nil || typed != 1 || enters != 1 {
			t.Errorf("%s: typed=%d enters=%d err=%v, want one paste and one Enter", f.name, typed, enters, err)
		}
	}
	// The real login splash and a busy omp are not composers.
	for name, c := range map[string]struct{ family, frame string }{
		"cursor login splash": {"cursor", tmux.StripANSI(gateCapture(t, "cursor-agent-2026.12.15-99da7c2-login.txt"))},
		"omp busy":            {"omp", strings.Replace(tmux.StripANSI(ompFrame(t)("")), "Tip:", "⠋ Working… ⟨esc⟩\nTip:", 1)},
	} {
		typed, enters, _ := r3Submit(t, r3Family{family: c.family}, fixed(c.frame), "run the tests")
		if typed != 0 || enters != 0 {
			t.Errorf("%s: typed=%d enters=%d, want no keys", name, typed, enters)
		}
	}
}

// slowEchoPane is a shell pane whose echo of the pasted text arrives delay
// after the paste (an ssh hop, a loaded host).
type slowEchoPane struct {
	mu       sync.Mutex
	prompt   string
	delay    time.Duration
	draft    string
	pastedAt time.Time
	typed    int
	enters   int
}

func (p *slowEchoPane) GetStatus() (string, error) { return "waiting", nil }

func (p *slowEchoPane) CapturePaneFresh() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	shown := p.draft
	if shown != "" && time.Since(p.pastedAt) < p.delay {
		shown = shown[:len(shown)/2]
	}
	return "build ok\n" + p.prompt + shown + "\n", nil
}

func (p *slowEchoPane) SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.mu.Lock()
	p.draft += keys
	p.pastedAt = time.Now()
	p.typed++
	p.mu.Unlock()
	if check != nil {
		pane, err := capture()
		if ok, checkErr := check(pane, err); !ok {
			if checkErr == nil {
				checkErr = errors.New("withheld")
			}
			return checkErr
		}
	}
	return p.SendEnter()
}

func (p *slowEchoPane) SendEnter() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.enters++
	return nil
}

func (p *slowEchoPane) SendKeysAndEnter(keys string) error {
	return p.SendKeysAndEnterChecked(keys, nil, nil)
}

// Fable finding 2 (and the open CI flake): the Enter waits for a slow echo
// instead of being withheld after one look; an echo that never completes
// still gets no Enter.
func TestRound3_ShellEnterWaitsForASlowEcho(t *testing.T) {
	for _, delay := range []time.Duration{300 * time.Millisecond, 900 * time.Millisecond} {
		p := &slowEchoPane{prompt: "user@box:~/work$ ", delay: delay}
		err := gatedSubmit(p, GateShell, "echo R3_SLOW_ECHO", 0, false, false, nil)
		if err != nil || p.typed != 1 || p.enters != 1 {
			t.Errorf("echo %v late: typed=%d enters=%d err=%v, want one paste and one Enter", delay, p.typed, p.enters, err)
		}
	}
	p := &slowEchoPane{prompt: "user@box:~/work$ ", delay: time.Hour}
	start := time.Now()
	err := gatedSubmit(p, GateShell, "echo R3_NEVER", 0, false, false, nil)
	var refused *InputBoundaryError
	if p.enters != 0 || !errors.As(err, &refused) || !refused.Typed {
		t.Fatalf("echo never completes: enters=%d err=%v, want the Enter withheld and the text reported typed", p.enters, err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the wait for the echo took %v, want it bounded", took)
	}
}
