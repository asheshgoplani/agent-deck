package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

var errInputPromptUnavailable = errors.New("input prompt unavailable")

// guardMenuOpen is session.InteractiveMenuOpen plus the numbered selection at
// the bottom of the pane (send.DialogSelection). The substate ranks an error
// or auth banner above the menu, so a permission dialog whose command text
// reads like one ("Please run /login", "model is currently unavailable")
// classified as no menu and passed on a visible prompt glyph.
func guardMenuOpen(tool, content string) bool {
	if session.InteractiveMenuOpen(tool, content) {
		return true
	}
	return numberedDialogOpen(content)
}

// numberedDialogOpen reports a numbered selection dialog at the bottom of the
// pane: a highlighted "❯ N." option AND another numbered option near it. The
// composer draws typed text as "❯ <text>" directly under a border line, with
// another border line below the draft, so a highlighted row inside the
// composer is a draft that starts with "1. ", not a dialog, even under a
// reply that ends in a numbered list. Any other highlighted row is searched
// across border lines: Claude's question picker draws one between its options
// and its last row ("Chat about this").
func numberedDialogOpen(content string) bool {
	if _, ok := send.DialogSelection(content); !ok {
		return false
	}
	lines := strings.Split(strings.TrimRight(content, "\n"), "\n")
	if len(lines) > 10 {
		lines = lines[len(lines)-10:]
	}
	for i, l := range lines {
		if !selectedNumberedOption.MatchString(l) || insideComposer(lines, i) {
			continue
		}
		for j, other := range lines {
			if j != i && numberedOption.MatchString(other) && !strings.Contains(other, "❯") {
				return true
			}
		}
	}
	return false
}

// insideComposer reports that line i is the composer's prompt line: the row
// right under the top border of the validated composer frame
// (send.ComposerBounds), so border-shaped pane output around a highlighted
// option cannot pass it off as a draft.
func insideComposer(lines []string, i int) bool {
	top, bottom := send.ComposerBounds(lines)
	return top >= 0 && i == top+1 && i < bottom
}

var selectedNumberedOption = regexp.MustCompile(`^\s*❯\s*\d+\.\s+\S`)

var numberedOption = regexp.MustCompile(`^\s+\d+\.\s+\S`)

// promptGuardTarget is used only while performSend holds the target send lock.
// Each transport call checks the current pane, including Enter after a paste.
type promptGuardTarget struct {
	sendRetryTarget
	tool         string
	steer        bool
	typedBatches int
	refused      bool
	menuOpen     bool
	working      bool   // refused in a running turn, nothing typed
	hold         string // the gate's reason to wait, seen with nothing typed
	refusalPane  string
}

// InputGate is the gate below the guard: it knows whether the Enter went out.
func (g *promptGuardTarget) InputGate() *send.GatedPane { return inputGateOf(g.sendRetryTarget) }

func (g *promptGuardTarget) check(raw string, captureErr error) error {
	if captureErr != nil {
		g.refused = true
		return fmt.Errorf("%w: pane unreadable: %v", errInputPromptUnavailable, captureErr)
	}
	detector := tmux.NewPromptDetector(session.PromptDetectorTool(g.tool))
	content := tmux.StripANSI(raw)
	if guardMenuOpen(g.tool, content) {
		g.menuOpen = true
		g.refused = true
		if g.typedBatches > 0 {
			g.refusalPane = content
		}
		return errInputPromptUnavailable
	}
	if session.IsClaudeCompatible(g.tool) && send.ComposerFrameRejected(content) {
		// Border lines that are not Claude's composer: the input box
		// cannot be located (no_prompt), whatever the idle detector saw.
		g.refused = true
		return errInputPromptUnavailable
	}
	if detector.HasPrompt(content) {
		return nil
	}
	if code := g.busyComposerRefusal(raw); code != "" {
		if code == send.ComposerCodeDialog {
			g.menuOpen = true // a menu drawn under a live spinner is still a menu
		}
		g.refused = true
		g.working = !g.menuOpen && g.typedBatches == 0 && send.Working(g.tool, content)
		if gate := g.InputGate(); gate != nil && !g.menuOpen && g.typedBatches == 0 {
			g.hold = gate.HoldReason()
		}
		return errInputPromptUnavailable
	}
	return nil
}

// busyComposerRefusal returns "" when a pane without an idle input prompt
// still takes this send (send.ComposerEmptyWhileBusy, for a harness that
// queues typed input during a turn), else a send.ComposerCode* refusal. A
// shown prompt suggestion passes; the typed text check then holds Enter
// until our message has replaced it.
func (g *promptGuardTarget) busyComposerRefusal(raw string) string {
	if g.steer && !session.IsClaudeCompatible(g.tool) {
		// HasPrompt deliberately excludes live turns. Steering still requires
		// positive evidence of a harness composer, never a shell or fallback.
		family := session.InputGateTool(g.tool)
		content := tmux.StripANSI(raw)
		switch family {
		case send.GateOpenCode, "opencode2":
			if send.OpenCodeSteerReady(content) {
				return ""
			}
		case send.GateShell, send.GateCustom:
			return send.ComposerCodeBusy
		default:
			if send.ComposerAtInput(family, content) {
				return ""
			}
		}
		return send.ComposerCodeBusy
	}
	// The composer parser is Claude's, whatever other harness may queue.
	if !session.IsClaudeCompatible(g.tool) || !session.AcceptsInputWhileBusy(g.tool) {
		return send.ComposerCodeBusy
	}
	return send.ComposerEmptyWhileBusy(raw).Code
}

// Once a batch has been typed, a redraw or missing prompt cannot safely
// revoke submission. Only a visible picker may withhold Enter.
func (g *promptGuardTarget) checkAfterTyping(raw string, captureErr error) error {
	if captureErr != nil {
		return nil
	}
	content := tmux.StripANSI(raw)
	if !guardMenuOpen(g.tool, content) {
		return nil
	}
	g.menuOpen = true
	g.refused = true
	g.refusalPane = content
	return errInputPromptUnavailable
}

func (g *promptGuardTarget) beforeBatch() error {
	raw, err := g.CapturePaneFresh()
	return g.check(raw, err)
}

func (g *promptGuardTarget) authorizeBatch() error {
	if g.typedBatches == 0 {
		if err := g.beforeBatch(); err != nil {
			return err
		}
	} else {
		raw, err := g.CapturePaneFresh()
		if guardErr := g.checkAfterTyping(raw, err); guardErr != nil {
			return guardErr
		}
	}
	g.typedBatches++
	return nil
}

func (g *promptGuardTarget) SendKeysAndEnter(keys string) error {
	return g.SendKeysAndEnterChecked(keys, nil, nil)
}

func (g *promptGuardTarget) SendKeysAndEnterChecked(keys string, _ func() (string, error), check tmux.PostPasteCheck) error {
	afterPaste := func(raw string, err error) (bool, error) {
		if guardErr := g.checkAfterTyping(raw, err); guardErr != nil {
			return false, guardErr
		}
		if check != nil {
			ok, checkErr := check(raw, err)
			if !ok {
				return false, checkErr
			}
		}
		return true, nil
	}
	if sender, ok := g.sendRetryTarget.(interface {
		SendKeysAndEnterCheckedGuarded(string, func() (string, error), tmux.PostPasteCheck, func() error) error
	}); ok {
		return sender.SendKeysAndEnterCheckedGuarded(keys, g.CapturePaneFresh, afterPaste, g.authorizeBatch)
	}
	if err := g.authorizeBatch(); err != nil {
		return err
	}
	return g.sendRetryTarget.SendKeysAndEnterChecked(keys, g.CapturePaneFresh, func(raw string, err error) (bool, error) {
		ok, checkErr := afterPaste(raw, err)
		if !ok {
			return false, checkErr
		}
		if guardErr := g.authorizeBatch(); guardErr != nil {
			return false, guardErr
		}
		return true, nil
	})
}

// SendEnterLast is SendEnter with last as the final look before the key. The
// guard looks first, as in SendEnter: its refusal ends the send.
func (g *promptGuardTarget) SendEnterLast(last func() error) error {
	if err := g.authorizeBatch(); err != nil {
		return err
	}
	if sender, ok := g.sendRetryTarget.(interface{ SendEnterLast(func() error) error }); ok {
		return sender.SendEnterLast(last)
	}
	if err := last(); err != nil {
		return err
	}
	return g.sendRetryTarget.SendEnter()
}

func (g *promptGuardTarget) SendEnter() error {
	if sender, ok := g.sendRetryTarget.(interface{ SendEnterChecked(func() error) error }); ok {
		return sender.SendEnterChecked(g.authorizeBatch)
	}
	if err := g.authorizeBatch(); err != nil {
		return err
	}
	return g.sendRetryTarget.SendEnter()
}

func (g *promptGuardTarget) SendCtrlC() error {
	if err := g.authorizeBatch(); err != nil {
		return err
	}
	return g.sendRetryTarget.SendCtrlC()
}

func (g *promptGuardTarget) SendKeysChunked(keys string) error {
	if sender, ok := g.sendRetryTarget.(interface {
		SendKeysChunkedChecked(string, func() error) error
	}); ok {
		return sender.SendKeysChunkedChecked(keys, g.authorizeBatch)
	}
	if err := g.authorizeBatch(); err != nil {
		return err
	}
	return g.sendRetryTarget.SendKeysChunked(keys)
}

func (g *promptGuardTarget) refusal() (string, error) {
	if g.typedBatches > 0 {
		pane := []rune(g.refusalPane)
		if len(pane) > 2048 {
			pane = pane[len(pane)-2048:]
		}
		return deliveryTypedNotSubmitted, fmt.Errorf("typed, not submitted: %d keystroke batch(es) typed before refusal; pane=%q", g.typedBatches, string(pane))
	}
	if g.menuOpen {
		return deliveryMenuOpen, fmt.Errorf("input prompt unavailable; no keys typed")
	}
	if g.hold != "" {
		return deliveryComposerBlocked, send.HeldError(g.tool, g.hold)
	}
	if g.working {
		return deliveryComposerBlocked, fmt.Errorf("input prompt unavailable; no keys typed: %s is working, try again when it is done", send.ToolLabel(g.tool))
	}
	return deliveryComposerBlocked, fmt.Errorf("input prompt unavailable; no keys typed")
}
