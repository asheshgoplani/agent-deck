package send

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// PR #3619 rework: the input gate. WaitForAgentReady decides on a capture,
// sleeps and returns; the caller then pastes and presses Enter. These tests
// flip a fake pane from its ready composer to a menu in that gap, and after
// the paste, and check the menu gets neither keys nor Enter. They also pin
// the rework's rules: an allow-list of ready composers (blank, partial and
// unknown frames refuse), evidence only from the input surface (ordinary
// transcript above a ready prompt never refuses), and no deciding by
// searching the message text in the pane.

// flipPane is a pane that draws family.frame(typed) until flip() is called,
// then menu. Typed text is echoed into the composer, as a real pane does.
type flipPane struct {
	mu      sync.Mutex
	status  []string
	statusN int
	frame   func(typed string) string
	menu    string
	flipped bool
	// flipOnPaste flips the pane when the keys land, before the Enter.
	flipOnPaste bool
	// flipOnEnter flips the pane when an Enter lands.
	flipOnEnter bool
	captureErr  error
	captures    int
	typed       []string
	enters      int
	draft       string
}

func (p *flipPane) flip() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flipped = true
}

func (p *flipPane) GetStatus() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.statusN
	if i >= len(p.status) {
		i = len(p.status) - 1
	}
	p.statusN++
	return p.status[i], nil
}

func (p *flipPane) CapturePaneFresh() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.captures++
	if p.flipped {
		return p.menu, p.captureErr
	}
	return p.frame(p.draft), nil
}

func (p *flipPane) SendEnter() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.enters++
	if p.flipOnEnter {
		p.flipped = true
	}
	return nil
}

func (p *flipPane) paste(keys string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.typed = append(p.typed, keys)
	p.draft += keys
	if p.flipOnPaste {
		p.flipped = true
	}
}

func (p *flipPane) SendKeysAndEnter(keys string) error {
	p.paste(keys)
	return p.SendEnter()
}

func (p *flipPane) SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.paste(keys)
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

func (p *flipPane) SendKeysChunked(content string) error {
	p.paste(content)
	return nil
}

func (p *flipPane) counts() (typed, enters, captures int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.typed), p.enters, p.captures
}

type gateFamily struct {
	tool   string // agent-deck tool name, for WaitForAgentReady
	family string // session.InputGateTool(tool)
	gates  PromptGates
	claude bool // UsesClaudeDeliveryVerify
	// frame draws the ready pane with typed in its composer.
	frame func(typed string) string
	menu  string
}

var claudeRule = strings.Repeat("─", 40)

func gateFamilies() []gateFamily {
	return []gateFamily{
		{
			tool: "claude", family: GateClaude, gates: PromptGates{ClaudeComposer: true}, claude: true,
			frame: func(in string) string {
				return "prior output\n" + claudeRule + "\n❯ " + indentRest(in, "  ") + "\n" + claudeRule + "\n  ? for shortcuts\n"
			},
			menu: "Read file\n\n Do you want to proceed?\n ❯ 1. Yes\n" +
				"   2. Yes, and don't ask again for this project\n" +
				"   3. No, and tell Claude what to do differently (esc)\n",
		},
		{
			tool: "codex", family: GateCodex, gates: PromptGates{CodexPrompt: true},
			frame: func(in string) string {
				if in == "" {
					in = "Ask Codex to do anything"
				}
				return "• Worked for 1m 2s · done 5:01 PM\n› " + indentRest(in, "  ") + "\n  gpt-6-sol · /work/sb · Context 100% left · weekly 87% left\n"
			},
			menu: issue3469ApprovalPicker,
		},
		{
			tool: "gemini", family: GateGemini,
			frame: func(in string) string {
				if in == "" {
					in = "Type your message"
				}
				return "╭──────────────────────────────────────────╮\n│ > " + indentRest(in, "│   ") + "\n╰──────────────────────────────────────────╯\n  ~/work   no sandbox   gemini-2.5-pro\n"
			},
			menu: "╭─────────────────────────────────────╮\n│ Allow execution of: 'rm'?           │\n│                                     │\n" +
				"│ ● 1. Yes, allow once                │\n│   2. Yes, allow always ...          │\n" +
				"│   3. No, suggest changes (esc)      │\n╰─────────────────────────────────────╯\n",
		},
		{
			tool: "antigravity", family: GateAntigravity, gates: PromptGates{AntigravityComposer: true},
			frame: func(in string) string {
				if in != "" {
					in = " " + in
				}
				return "────────────────\n>" + in + "\n────────────────\n? for shortcuts\n"
			},
			menu: "Do you trust the contents of this project?\n> Yes, trust this folder\n  No, exit\n",
		},
		{
			// The same composer while timers run; the cron row is wrapped with a
			// hanging indent, which on its own looks like an option and its sibling.
			tool: "antigravity", family: GateAntigravity, gates: PromptGates{AntigravityComposer: true},
			frame: func(in string) string {
				if in != "" {
					in = " " + in
				}
				return "────────────────\n>" + in + "\n────────────────\n" + antigravityTaskPane + "? for shortcuts\n"
			},
			menu: "Do you trust the contents of this project?\n> Yes, trust this folder\n  No, exit\n",
		},
		{
			tool: "shell", family: GateShell,
			frame: func(in string) string { return "build ok\nuser@box:~/work$ " + in },
			menu:  "$ ./deploy.sh\n? Overwrite the production config?\n❯ 1. Yes\n  2. No\n",
		},
		{
			tool: "my-custom-tool", family: GateShell,
			frame: func(in string) string { return "ready\n> " + in },
			menu:  "Apply these changes?\n▸ 1. Apply\n  2. Discard\n",
		},
	}
}

// indentRest prefixes every line of s after the first, the way a composer
// draws the continuation rows of a multi-line draft.
func indentRest(s, prefix string) string {
	return strings.ReplaceAll(s, "\n", "\n"+prefix)
}

// launchSend is Instance.sendMessageWhenReady's sequence: the readiness
// wait, the pre-send probe, the typed submit. between runs after the wait
// returns and before anything else looks at the pane.
func launchSend(t *testing.T, f gateFamily, p *flipPane, between func(), message string) error {
	t.Helper()
	if err := WaitForAgentReady(p, f.tool, 20*time.Second, f.gates); err != nil {
		t.Fatalf("%s: ready pane did not read ready: %v", f.tool, err)
	}
	if between != nil {
		between()
	}
	probe := ProbeComposer(p.CapturePaneFresh, f.claude)
	return gatedSubmit(p, f.family, message, 0, probe.SuggestionShown, probe.ComposerEmpty, probe.FullBody)
}

// The menu opens in the gap after the readiness wait: no key, no Enter, and
// an error that says nothing was typed.
func TestInputGate_MenuAfterReadyGetsNoKeys(t *testing.T) {
	for _, f := range gateFamilies() {
		t.Run(f.tool, func(t *testing.T) {
			t.Parallel()
			p := &flipPane{status: []string{"active", "waiting"}, frame: f.frame, menu: f.menu}
			err := launchSend(t, f, p, p.flip, "run the tests")
			typed, enters, _ := p.counts()
			if typed != 0 || enters != 0 {
				t.Fatalf("%s: menu got %d paste(s) and %d Enter(s); err=%v", f.tool, typed, enters, err)
			}
			var refused *InputBoundaryError
			if !errors.As(err, &refused) || refused.Typed || !errors.Is(err, ErrInputBoundary) {
				t.Fatalf("%s: err=%v, want an untyped *InputBoundaryError", f.tool, err)
			}
			if !strings.Contains(err.Error(), "no keys typed") || !errors.Is(err, ErrMenuOpen) {
				t.Fatalf("%s: err=%q, want ErrMenuOpen saying nothing was typed", f.tool, err)
			}
		})
	}
}

// The menu opens while the keys land: the Enter is withheld and the error
// says the text was typed and left in place.
func TestInputGate_MenuAfterPasteWithholdsEnter(t *testing.T) {
	for _, f := range gateFamilies() {
		t.Run(f.tool, func(t *testing.T) {
			t.Parallel()
			p := &flipPane{status: []string{"active", "waiting"}, frame: f.frame, menu: f.menu, flipOnPaste: true}
			err := launchSend(t, f, p, nil, "run the tests")
			typed, enters, _ := p.counts()
			if enters != 0 {
				t.Fatalf("%s: Enter reached the menu (typed=%d enters=%d); err=%v", f.tool, typed, enters, err)
			}
			var ns *NotSubmittedError
			if !errors.As(err, &ns) || !errors.Is(err, ErrInputBoundary) || !strings.Contains(err.Error(), "Enter withheld") {
				t.Fatalf("%s: err=%v, want *NotSubmittedError saying the gate withheld Enter", f.tool, err)
			}
		})
	}
}

// Claude review finding 1: text of the message must not hide a menu. The
// old check skipped a highlighted option whose label appeared anywhere in
// the message.
func TestInputGate_MessageTextCannotHideMenu(t *testing.T) {
	byTool := map[string]gateFamily{}
	for _, f := range gateFamilies() {
		byTool[f.tool] = f
	}
	cases := []struct {
		tool, menu, message string
	}{
		{"shell", "$ ./deploy.sh\n? Overwrite the production config?\n❯ 1. Yes\n  2. No\n", "Yesterday's build failed; please rerun it"},
		{"gemini", byTool["gemini"].menu, "If it asks, answer Yes, allow once and carry on"},
		{"my-custom-tool", "Apply these changes?\n▸ 1. Apply\n  2. Discard\n", "Apply the review notes"},
	}
	for _, c := range cases {
		t.Run(c.tool, func(t *testing.T) {
			f := byTool[c.tool]
			p := &flipPane{status: []string{"active", "waiting"}, frame: f.frame, menu: c.menu, flipOnPaste: true}
			err := launchSend(t, f, p, nil, c.message)
			if _, enters, _ := p.counts(); enters != 0 {
				t.Fatalf("%s: message %q hid the menu and its Enter went out; err=%v", c.tool, c.message, err)
			}
			if !errors.Is(err, ErrInputBoundary) {
				t.Fatalf("%s: err=%v, want the input gate's refusal", c.tool, err)
			}
		})
	}
}

// An unreadable frame refuses: before the paste nothing is typed, before
// the Enter the Enter is withheld.
func TestInputGate_UnreadableFrameRefuses(t *testing.T) {
	for _, f := range gateFamilies() {
		t.Run(f.tool, func(t *testing.T) {
			t.Parallel()
			p := &flipPane{status: []string{"active", "waiting"}, frame: f.frame, captureErr: fmt.Errorf("can't find pane")}
			err := launchSend(t, f, p, p.flip, "run the tests")
			if typed, enters, _ := p.counts(); typed != 0 || enters != 0 || !errors.Is(err, ErrInputBoundary) {
				t.Fatalf("%s before paste: typed=%d enters=%d err=%v", f.tool, typed, enters, err)
			}
			p = &flipPane{status: []string{"active", "waiting"}, frame: f.frame, captureErr: fmt.Errorf("can't find pane"), flipOnPaste: true}
			err = launchSend(t, f, p, nil, "run the tests")
			if _, enters, _ := p.counts(); enters != 0 || !errors.Is(err, ErrInputBoundary) {
				t.Fatalf("%s before Enter: enters=%d err=%v", f.tool, enters, err)
			}
		})
	}
}

// Codex review finding 2: a blank, half-drawn or unknown frame is not a
// ready composer. The gate is an allow-list, so these refuse with nothing
// typed. Unnumbered confirmations (y/N, an arrow on "Yes") are included:
// the old menu matcher only knew numbered menus.
func TestInputGate_AmbiguousFramesRefuse(t *testing.T) {
	ambiguous := map[string][]string{
		"claude":         {"", "prior output\n" + claudeRule + "\n", "Do you trust this folder?\n❯ Yes, proceed\n  No, exit\n"},
		"codex":          {"", "• Working (3s • esc to interrupt)\n", "Continue? (y/n)\n"},
		"gemini":         {"", "╭──────────────────╮\n│ > ", "Apply this change? (y/N) "},
		"antigravity":    {"", "────────────────\n>\n", "Sign in\n❯ Yes\n  No\n"},
		"shell":          {"", "Overwrite config? (y/N) ", "❯ Yes\n  No\n"},
		"my-custom-tool": {"", "Loading...", "Proceed? [Y/n] "},
	}
	for _, f := range gateFamilies() {
		for i, frame := range ambiguous[f.tool] {
			t.Run(fmt.Sprintf("%s/%d", f.tool, i), func(t *testing.T) {
				frame := frame
				p := &flipPane{status: []string{"waiting"}, frame: func(string) string { return frame }}
				err := gatedSubmit(p, f.family, "run the tests", 0, false, false, nil)
				if typed, enters, _ := p.counts(); typed != 0 || enters != 0 {
					t.Fatalf("%s: frame %q got %d paste(s) and %d Enter(s); err=%v", f.tool, frame, typed, enters, err)
				}
				if !errors.Is(err, ErrInputBoundary) {
					t.Fatalf("%s: frame %q err=%v, want the input gate's refusal", f.tool, frame, err)
				}
			})
		}
	}
}

// Codex review finding 4: ordinary option-like output above a ready prompt
// is transcript, not a menu. A stable ready pane must send, for every
// family.
func TestInputGate_StableReadyPaneWithOptionLikeTranscript(t *testing.T) {
	transcripts := []string{
		"Recent report:\n> 1. Compile sources\n  2. Run unit tests\n",
		"Options were:\n❯ 1. Yes\n  2. No\n● 1. Yes, allow once\n  2. Yes, allow always\n",
	}
	for _, f := range gateFamilies() {
		for i, transcript := range transcripts {
			t.Run(fmt.Sprintf("%s/%d", f.tool, i), func(t *testing.T) {
				f, transcript := f, transcript
				frame := func(in string) string { return transcript + f.frame(in) }
				p := &flipPane{status: []string{"active", "waiting"}, frame: frame}
				err := launchSend(t, gateFamily{tool: f.tool, family: f.family, gates: f.gates, claude: f.claude, frame: frame}, p, nil, "run the tests")
				typed, enters, _ := p.counts()
				if err != nil || typed != 1 || enters != 1 {
					t.Fatalf("%s: stable ready pane refused: typed=%d enters=%d err=%v", f.tool, typed, enters, err)
				}
			})
		}
	}
}

// A pane that stays ready sends exactly once, with one Enter, for at most
// two captures more than the unchecked send.
func TestInputGate_ReadyPaneUnchanged(t *testing.T) {
	for _, f := range gateFamilies() {
		t.Run(f.tool, func(t *testing.T) {
			t.Parallel()
			p := &flipPane{status: []string{"active", "waiting"}, frame: f.frame}
			if err := launchSend(t, f, p, nil, "run the tests"); err != nil {
				t.Fatalf("%s: ready pane refused: %v", f.tool, err)
			}
			if typed, enters, _ := p.counts(); typed != 1 || enters != 1 {
				t.Fatalf("%s: typed=%d enters=%d, want 1 and 1", f.tool, typed, enters)
			}
			plain := &flipPane{status: []string{"waiting"}, frame: f.frame}
			if _, err := TypeAndSubmitReport(plain, "run the tests", 0, false, false, nil); err != nil {
				t.Fatal(err)
			}
			checked := &flipPane{status: []string{"waiting"}, frame: f.frame}
			if err := gatedSubmit(checked, f.family, "run the tests", 0, false, false, nil); err != nil {
				t.Fatal(err)
			}
			_, _, base := plain.counts()
			_, _, gated := checked.counts()
			if extra := gated - base; extra > 2 {
				t.Fatalf("%s: gate cost %d extra captures, want at most 2", f.tool, extra)
			}
		})
	}
}

// Typed text that looks like a numbered list is ours, in the composer, not
// a menu.
func TestInputGate_TypedNumberedListIsNotAMenu(t *testing.T) {
	msg := "please:\n1. run the tests\n2. fix lint"
	for _, f := range gateFamilies() {
		t.Run(f.tool, func(t *testing.T) {
			p := &flipPane{status: []string{"waiting"}, frame: f.frame}
			if err := gatedSubmit(p, f.family, msg, 0, false, false, nil); err != nil {
				t.Fatalf("%s: our typed list was refused: %v", f.tool, err)
			}
			if _, enters, _ := p.counts(); enters != 1 {
				t.Fatalf("%s: enters=%d, want 1", f.tool, enters)
			}
		})
	}
}

// Claude review finding 4 / Codex finding 1: a retry Enter (a verify-loop
// nudge, a blind Enter) goes through the gate too. After a send, the pane
// turns into a menu: the retry Enter must not reach it. On a ready composer
// still holding our text it goes out.
func TestInputGate_RetryEnterIsGated(t *testing.T) {
	for _, f := range gateFamilies() {
		t.Run(f.tool, func(t *testing.T) {
			p := &flipPane{status: []string{"waiting"}, frame: f.frame, menu: f.menu}
			pane := gatedPane(p, f.family)
			if err := pane.SendKeysChunked("run the tests"); err != nil {
				t.Fatalf("%s: draft refused on a ready pane: %v", f.tool, err)
			}
			if err := pane.SendEnter(); err != nil {
				t.Fatalf("%s: retry Enter refused on a ready composer holding our text: %v", f.tool, err)
			}
			p.flip()
			_ = pane.SendEnter()
			attrib := EnterAttribution{Message: "run the tests"}
			raw, _ := p.CapturePaneFresh()
			attrib.NudgeEnter(pane, Captured(raw), tmux.StripANSI)
			if _, enters, _ := p.counts(); enters != 1 {
				t.Fatalf("%s: %d Enter(s) reached the pane, want only the one on the ready composer", f.tool, enters)
			}
		})
	}
}

// Codex review finding 5: a paste-only send (a draft, TUI "send output")
// goes through the gate: a menu gets no keys, before the first chunk or
// between chunks.
func TestInputGate_DraftIsGated(t *testing.T) {
	for _, f := range gateFamilies() {
		t.Run(f.tool, func(t *testing.T) {
			p := &flipPane{status: []string{"waiting"}, frame: f.frame, menu: f.menu}
			p.flip()
			_ = gatedPane(p, f.family).SendKeysChunked("1")
			if typed, _, _ := p.counts(); typed != 0 {
				t.Fatalf("%s: a draft typed %d batch(es) into an open menu", f.tool, typed)
			}
			c := &chunkPane{flipPane: flipPane{status: []string{"waiting"}, frame: f.frame, menu: f.menu}}
			_ = gatedPane(c, f.family).SendKeysChunked("first chunk|second chunk")
			if typed, _, _ := c.counts(); typed != 1 {
				t.Fatalf("%s: %d chunk(s) typed, want only the one before the menu opened", f.tool, typed)
			}
		})
	}
}

// chunkPane types a draft in two batches split at "|" and opens the menu
// after the first, the way a paced chunked send meets a menu mid-way.
type chunkPane struct{ flipPane }

func (c *chunkPane) SendKeysChunkedChecked(content string, before func() error) error {
	for i, chunk := range strings.Split(content, "|") {
		if before != nil {
			if err := before(); err != nil {
				return err
			}
		}
		c.paste(chunk)
		if i == 0 {
			c.flip()
		}
	}
	return nil
}

func (c *chunkPane) SendKeysChunked(content string) error {
	return c.SendKeysChunkedChecked(content, nil)
}

// A built-in tool without a composer reader (pi) is judged by its own prompt
// patterns in the bottom rows: its composer reads ready, a menu at the
// bottom or a blank frame does not, and a question-shaped prompt pattern
// (kimi's "Trust this folder?") is never taken for a composer.
func TestComposerAtInput_PatternTools(t *testing.T) {
	piReady := "─────────\n> \n─────────\n~/work • fix tests\n↑5.9k ↓77 R5.5k CH96.6% $0.017\n"
	if !ComposerAtInput("pi", piReady) {
		t.Fatal("pi composer not read as ready")
	}
	div := strings.Repeat("─", 40)
	pi10 := "⏺ pi is ready.\n\n✻ done\n\n" + div + "\n❯ run the tests\n" + div + "\n  0.0%/1.0M (auto) (fake) pi-fake • max\n"
	if !ComposerAtInput("pi", pi10) {
		t.Fatal("pi 1.0 composer (context-usage status line) not read as ready")
	}
	for name, frame := range map[string]string{
		"blank":                 "",
		"menu under the footer": piReady + "Allow bash?\n❯ 1. Yes\n  2. No\n",
	} {
		if ComposerAtInput("pi", frame) {
			t.Fatalf("pi %s read as a ready composer", name)
		}
	}
	if ComposerAtInput("kimi", "Trust this folder?\n") {
		t.Fatal("kimi's trust dialog read as a ready composer")
	}
}

// antigravityTaskPane is what Antigravity draws under its composer while a
// timer and a cron run, with the cron row wrapped.
const antigravityTaskPane = "  ● [16:57:58] 25m timer running\n" +
	"  ● [19:15:46] cron (7 10\n    26 12 *) running\n────────────────\n"

// A menu in the composer frame or among the task rows must refuse the send:
// with task rows the bottom two rules are not the composer's.
func TestAntigravityTaskRowsHideNoMenu(t *testing.T) {
	const (
		rule   = "────────────────\n"
		footer = "? for shortcuts\n"
	)
	if !ComposerAtInput(GateAntigravity, rule+">\n"+rule+antigravityTaskPane+footer) {
		t.Fatal("the idle pane with task rows is refused")
	}
	for name, menu := range map[string]string{
		"ascii cursor":              "Trust this folder?\n> Yes\n  No\n",
		"glyph cursor":              "Trust this folder?\n❯ Yes\n  No\n",
		"numbered":                  "Select login method:\n  1. Google OAuth\n  2. Use a Google Cloud project\n",
		"unknown wording":           "Allow this command?\n❯ Yes\n  No\n",
		"ends in running":           "Stop the timer?\n  Stop it\n❯ Keep it running\n",
		"numbered, ends in running": "Stop the timer?\n  1. Stop it\n  2. Keep it running\n",
	} {
		for where, pane := range map[string]string{
			"among the rows":  rule + ">\n" + rule + "  ● [16:57:58] 25m timer running\n" + menu + rule + footer,
			"under the rows":  rule + ">\n" + rule + antigravityTaskPane + menu,
			"over the footer": rule + ">\n" + rule + antigravityTaskPane + footer + menu,
		} {
			if ComposerAtInput(GateAntigravity, pane) {
				t.Errorf("%s %s: the pane reads as an input prompt:\n%s", name, where, pane)
			}
		}
	}
	for _, menu := range []string{"> Yes\n  No\n", "❯ Yes\n  No\n", "  Yes\n> No\n", "  Yes\n❯ No\n"} {
		for _, tasks := range []string{"", antigravityTaskPane} {
			pane := rule + ">\nTrust this folder?\n" + menu + rule + tasks + footer
			if ComposerAtInput(GateAntigravity, pane) {
				t.Errorf("a menu in the composer frame reads as an input prompt:\n%s", pane)
			}
		}
	}
	// A queued-input footer is taller than a plain one.
	queued := "esc to cancel\nworking\nPress up to edit queued messages\n? for shortcuts\ntip\n"
	if ComposerAtInput(GateAntigravity, rule+">\nTrust this folder?\n❯ Yes\n  No\n"+rule+"  ● [16:57:58] 25m timer running\n"+rule+queued) {
		t.Error("a menu in the composer frame over a queued footer reads as an input prompt")
	}
}

// The same menus opening after the paste get no Enter, while a message that
// is itself shaped like one is still submitted.
func TestAntigravityTaskRowsMenuAfterPaste(t *testing.T) {
	for _, f := range gateFamilies() {
		if f.tool != "antigravity" {
			continue
		}
		rule := "────────────────\n"
		quoted := "Do you trust the contents of this project?\n  Yes, trust this folder\n> No, exit"
		for name, menu := range map[string]string{
			"quoted at the end of the message": rule + ">\n" + quoted + "\n" + rule + antigravityTaskPane + "? for shortcuts\n",
			"cursor on the last option":        rule + ">\nTrust this folder?\n  Yes\n> No\n" + rule + antigravityTaskPane + "? for shortcuts\n",
			"numbered in the task rows":        rule + ">\n" + rule + "  ● [16:57:58] 25m timer running\nStop the timer?\n  1. Stop it\n  2. Keep it running\n" + rule + "? for shortcuts\n",
		} {
			p := &flipPane{status: []string{"active", "waiting"}, frame: f.frame, menu: menu, flipOnPaste: true}
			err := launchSend(t, f, p, nil, "Can you explain this prompt?\n"+quoted)
			if _, enters, _ := p.counts(); enters != 0 || !errors.Is(err, ErrInputBoundary) {
				t.Errorf("%s: enters=%d err=%v, want the Enter withheld", name, enters, err)
			}
		}
		msg := "the menu said:\n  Trust this folder?\n    Yes\n  > No"
		p := &flipPane{status: []string{"active", "waiting"}, frame: func(in string) string { return f.frame(indentRest(in, "  ")) }}
		if err := launchSend(t, f, p, nil, msg); err != nil {
			t.Errorf("a message shaped like a menu is refused: %v", err)
		}
		if typed, enters, _ := p.counts(); typed != 1 || enters == 0 {
			t.Errorf("a message shaped like a menu: typed=%d enters=%d", typed, enters)
		}
	}
}
