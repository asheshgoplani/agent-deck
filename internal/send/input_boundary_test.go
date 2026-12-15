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

// Codex review of PR #3606, finding 1. WaitForAgentReady decides on a
// capture, sleeps 300 ms and returns; the caller then pastes and presses
// Enter. These tests flip the pane from its ready prompt to a numbered menu
// in that gap (after the readiness wait returned, before the paste) and
// after the paste (before the Enter), and check that the menu gets neither
// the keys nor the Enter.

// flipPane is a pane whose capture is ready until flip() is called, then
// menu. It records what reached it.
type flipPane struct {
	mu      sync.Mutex
	status  []string
	statusN int
	ready   string
	menu    string
	flipped bool
	// flipOnPaste flips the pane when the keys land, before the Enter.
	flipOnPaste bool
	captureErr  error
	captures    int
	typed       []string
	enters      int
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
	return p.ready, nil
}

func (p *flipPane) SendEnter() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.enters++
	return nil
}

func (p *flipPane) paste(keys string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.typed = append(p.typed, keys)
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

func (p *flipPane) counts() (typed, enters, captures int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.typed), p.enters, p.captures
}

type boundaryFamily struct {
	tool     string // agent-deck tool name, for WaitForAgentReady
	detector string // session.PromptDetectorTool(tool)
	gates    PromptGates
	claude   bool // UsesClaudeDeliveryVerify
	ready    string
	menu     string
}

var claudeReadyFrame = "prior output\n" + strings.Repeat("─", 40) + "\n❯ \n" + strings.Repeat("─", 40) + "\n  ? for shortcuts\n"

func boundaryFamilies() []boundaryFamily {
	return []boundaryFamily{
		{
			tool: "claude", detector: "claude", gates: PromptGates{ClaudeComposer: true}, claude: true,
			ready: claudeReadyFrame,
			menu: "Read file\n\n Do you want to proceed?\n ❯ 1. Yes\n" +
				"   2. Yes, and don't ask again for this project\n" +
				"   3. No, and tell Claude what to do differently (esc)\n",
		},
		{
			tool: "codex", detector: "codex", gates: PromptGates{CodexPrompt: true},
			ready: issue3469Composer,
			menu:  issue3469ApprovalPicker,
		},
		{
			tool: "gemini", detector: "gemini",
			ready: "╭──────────────────────╮\n│ > Type your message  │\n╰──────────────────────╯\n",
			menu: "│ Allow execution of: 'rm'?           │\n│                                     │\n" +
				"│ ● 1. Yes, allow once                │\n│   2. Yes, allow always ...          │\n" +
				"│   3. No, suggest changes (esc)      │\n╰─────────────────────────────────────╯\n",
		},
		{
			tool: "antigravity", detector: "antigravity", gates: PromptGates{AntigravityComposer: true},
			ready: "────────────────\n>\n────────────────\n? for shortcuts\n",
			menu:  "Do you trust the contents of this project?\n> Yes, trust this folder\n  No, exit\n",
		},
		{
			tool: "shell", detector: "shell",
			ready: "build ok\n$ ",
			menu:  "$ ./deploy.sh\n? Overwrite the production config?\n❯ 1. Yes\n  2. No\n",
		},
		{
			tool: "my-custom-tool", detector: "my-custom-tool",
			ready: "ready\n> ",
			menu:  "Apply these changes?\n▸ 1. Apply\n  2. Discard\n",
		},
	}
}

func (f boundaryFamily) boundary() InputBoundary {
	return InputBoundary{Tool: f.detector, Gates: f.gates}
}

// launchSend is Instance.sendMessageWhenReady's sequence: the readiness
// wait, the pre-send probe, the typed submit. between runs after the wait
// returns and before anything else looks at the pane.
func launchSend(t *testing.T, f boundaryFamily, p *flipPane, between func()) error {
	t.Helper()
	if err := WaitForAgentReady(p, f.tool, 20*time.Second, f.gates); err != nil {
		t.Fatalf("%s: ready pane did not read ready: %v", f.tool, err)
	}
	if between != nil {
		between()
	}
	probe := ProbeComposer(p.CapturePaneFresh, f.claude)
	_, err := TypeAndSubmitReportAt(p, "run the tests", 0, probe.SuggestionShown, probe.ComposerEmpty, probe.FullBody, f.boundary())
	return err
}

// The menu opens in the gap after the readiness wait: no key, no Enter, and
// an error that says nothing was typed.
func TestInputBoundary_MenuAfterReadyGetsNoKeys(t *testing.T) {
	for _, f := range boundaryFamilies() {
		t.Run(f.tool, func(t *testing.T) {
			t.Parallel()
			p := &flipPane{status: []string{"active", "waiting"}, ready: f.ready, menu: f.menu}
			err := launchSend(t, f, p, p.flip)
			typed, enters, _ := p.counts()
			if typed != 0 || enters != 0 {
				t.Fatalf("%s: menu got %d paste(s) and %d Enter(s); err=%v", f.tool, typed, enters, err)
			}
			var refused *InputBoundaryError
			if !errors.As(err, &refused) || refused.Typed || !errors.Is(err, ErrInputBoundary) {
				t.Fatalf("%s: err=%v, want an untyped *InputBoundaryError", f.tool, err)
			}
			if !strings.Contains(err.Error(), "no keys typed") {
				t.Fatalf("%s: err=%q does not say nothing was typed", f.tool, err)
			}
			if !errors.Is(err, ErrMenuOpen) {
				t.Fatalf("%s: err=%v, want ErrMenuOpen", f.tool, err)
			}
		})
	}
}

// The menu opens while the keys land: the Enter is withheld and the error
// says the text was typed and left in place.
func TestInputBoundary_MenuAfterPasteWithholdsEnter(t *testing.T) {
	for _, f := range boundaryFamilies() {
		t.Run(f.tool, func(t *testing.T) {
			t.Parallel()
			p := &flipPane{status: []string{"active", "waiting"}, ready: f.ready, menu: f.menu, flipOnPaste: true}
			err := launchSend(t, f, p, nil)
			typed, enters, _ := p.counts()
			if enters != 0 {
				t.Fatalf("%s: Enter reached the menu (typed=%d enters=%d); err=%v", f.tool, typed, enters, err)
			}
			var ns *NotSubmittedError
			if !errors.As(err, &ns) || !errors.Is(err, ErrInputBoundary) {
				t.Fatalf("%s: err=%v, want *NotSubmittedError from the input boundary", f.tool, err)
			}
			if !strings.Contains(err.Error(), "Enter withheld") {
				t.Fatalf("%s: err=%q does not say Enter was withheld", f.tool, err)
			}
		})
	}
}

// An unreadable frame at the boundary refuses: before the paste nothing is
// typed, before the Enter the Enter is withheld.
func TestInputBoundary_UnreadableFrameRefuses(t *testing.T) {
	for _, f := range boundaryFamilies() {
		t.Run(f.tool, func(t *testing.T) {
			t.Parallel()
			p := &flipPane{status: []string{"active", "waiting"}, ready: f.ready, menu: "", captureErr: fmt.Errorf("can't find pane")}
			err := launchSend(t, f, p, p.flip)
			if typed, enters, _ := p.counts(); typed != 0 || enters != 0 || !errors.Is(err, ErrInputBoundary) {
				t.Fatalf("%s before paste: typed=%d enters=%d err=%v", f.tool, typed, enters, err)
			}

			p = &flipPane{status: []string{"active", "waiting"}, ready: f.ready, menu: "", captureErr: fmt.Errorf("can't find pane"), flipOnPaste: true}
			err = launchSend(t, f, p, nil)
			if _, enters, _ := p.counts(); enters != 0 || !errors.Is(err, ErrInputBoundary) {
				t.Fatalf("%s before Enter: enters=%d err=%v", f.tool, enters, err)
			}
		})
	}
}

// A pane that stays ready sends exactly once, with one Enter, at a cost of
// at most two captures over the unchecked send (one before the paste, one
// before the Enter when no other check reads that frame).
func TestInputBoundary_ReadyPaneUnchanged(t *testing.T) {
	for _, f := range boundaryFamilies() {
		t.Run(f.tool, func(t *testing.T) {
			t.Parallel()
			p := &flipPane{status: []string{"active", "waiting"}, ready: f.ready}
			if err := launchSend(t, f, p, nil); err != nil {
				t.Fatalf("%s: ready pane refused: %v", f.tool, err)
			}
			typed, enters, _ := p.counts()
			if typed != 1 || enters != 1 {
				t.Fatalf("%s: typed=%d enters=%d, want 1 and 1", f.tool, typed, enters)
			}

			plain := &flipPane{status: []string{"waiting"}, ready: f.ready}
			if _, err := TypeAndSubmitReport(plain, "run the tests", 0, false, false, nil); err != nil {
				t.Fatal(err)
			}
			checked := &flipPane{status: []string{"waiting"}, ready: f.ready}
			if _, err := TypeAndSubmitReportAt(checked, "run the tests", 0, false, false, nil, f.boundary()); err != nil {
				t.Fatal(err)
			}
			_, _, base := plain.counts()
			_, _, withBoundary := checked.counts()
			if extra := withBoundary - base; extra > 2 {
				t.Fatalf("%s: boundary cost %d extra captures, want at most 2", f.tool, extra)
			}
		})
	}
}

// Typed text that looks like a numbered list is ours, not a menu.
func TestInputBoundary_TypedNumberedListIsNotAMenu(t *testing.T) {
	msg := "please:\n1. run the tests\n2. fix lint"
	panes := map[string]string{
		"gemini":         "╭──────────────────────╮\n│ > 1. run the tests   │\n│   2. fix lint        │\n╰──────────────────────╯\n",
		"my-custom-tool": "> 1. run the tests\n  2. fix lint\n",
		"claude":         strings.Repeat("─", 40) + "\n❯ 1. run the tests\n  2. fix lint\n" + strings.Repeat("─", 40) + "\n",
	}
	for tool, pane := range panes {
		if err := (InputBoundary{Tool: tool}).BeforeEnter(pane, nil, msg); err != nil {
			t.Fatalf("%s: our typed list read as a menu: %v", tool, err)
		}
	}
	// A Claude reply that opens with a numbered list ("● 1.") is not a menu.
	reply := "● 1. Ran the tests\n  2. Fixed lint\n\n" + claudeReadyFrame
	if MenuOpenAtInput("claude", reply, "") {
		t.Fatal("a Claude reply with a numbered list read as a menu")
	}
}
