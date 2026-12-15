package send

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// ErrInputBoundary is wrapped by every refusal of the input boundary check
// (InputBoundary): the pane no longer showed what the send was cleared for
// when the paste or its Enter was about to go out.
var ErrInputBoundary = errors.New("input prompt changed before the send")

// InputBoundary re-checks the pane at the two moments a send acts on it:
// immediately before the paste and immediately before the submitting Enter.
//
// WaitForAgentReady decides readiness on a capture that can be 300 ms old
// when it returns, and the caller then pastes and presses Enter. A trust or
// approval menu drawn in that gap took the keys, and the Enter picked its
// highlighted option (Codex review of PR #3606, finding 1). The boundary
// closes that gap down to one capture and one tmux call.
//
// The zero value (Tool == "") checks nothing: a caller that has no tool, and
// every caller written before the check, sends exactly as before.
type InputBoundary struct {
	// Tool is the prompt-detector tool (session.PromptDetectorTool): "claude"
	// for Claude-compatible tools, "codex" for Codex-compatible ones, the
	// tool name otherwise.
	Tool string
	// Gates are the composer gates readiness used. When set, the pane must
	// still show that composer before the paste. Leave them zero when the
	// send did not wait for readiness (--no-wait): only an open menu or an
	// unreadable pane refuses then.
	Gates PromptGates
	// Cursor adds the cursor composer gate WaitForAgentReady applies by
	// tool name.
	Cursor bool
}

// InputBoundaryError is the refusal. Typed reports whether the message had
// already been typed (the Enter was withheld) or nothing was typed.
type InputBoundaryError struct {
	Typed  bool
	Menu   bool
	Reason string
}

func (e *InputBoundaryError) Error() string {
	if e.Typed {
		return fmt.Sprintf("%s after typing; Enter withheld, the typed text is left in place", e.Reason)
	}
	return fmt.Sprintf("%s; input prompt unavailable; no keys typed", e.Reason)
}

// Unwrap makes a menu refusal errors.Is(ErrMenuOpen), the verdict
// WaitForAgentReady gives a menu it sees itself.
func (e *InputBoundaryError) Unwrap() []error {
	if e.Menu {
		return []error{ErrInputBoundary, ErrMenuOpen}
	}
	return []error{ErrInputBoundary}
}

// Enabled reports whether the boundary checks anything.
func (b InputBoundary) Enabled() bool { return b.Tool != "" }

// BeforePaste judges the capture taken immediately before the paste. An
// unreadable pane, an open menu, or a gated composer that is gone refuses;
// nothing has been typed.
func (b InputBoundary) BeforePaste(raw string, captureErr error) error {
	if !b.Enabled() {
		return nil
	}
	if captureErr != nil {
		return &InputBoundaryError{Reason: fmt.Sprintf("pane unreadable before the paste (%v)", captureErr)}
	}
	content := tmux.StripANSI(raw)
	if MenuOpenAtInput(b.Tool, content, "") {
		return &InputBoundaryError{Menu: true, Reason: "interactive menu open before the paste"}
	}
	if !b.composerShown(content) {
		return &InputBoundaryError{Reason: "input prompt not visible before the paste"}
	}
	return nil
}

// BeforeEnter judges the capture taken after the paste, immediately before
// the Enter. An unreadable pane or an open menu withholds the Enter. The
// composer is not required here: the typed text changes how it is drawn.
// Numbered rows that are lines of message are our own text, not a menu.
func (b InputBoundary) BeforeEnter(raw string, captureErr error, message string) error {
	if !b.Enabled() {
		return nil
	}
	if captureErr != nil {
		return &InputBoundaryError{Typed: true, Reason: fmt.Sprintf("pane unreadable before Enter (%v)", captureErr)}
	}
	if MenuOpenAtInput(b.Tool, tmux.StripANSI(raw), message) {
		return &InputBoundaryError{Typed: true, Menu: true, Reason: "interactive menu open before Enter"}
	}
	return nil
}

func (b InputBoundary) composerShown(content string) bool {
	switch {
	case b.Gates.CodexPrompt:
		return codexComposerReady(content)
	case b.Gates.AntigravityComposer:
		return tmux.NewPromptDetector("antigravity").HasPrompt(content)
	case b.Gates.ClaudeComposer:
		return HasCurrentComposerPrompt(content)
	case b.Cursor:
		return tmux.NewPromptDetector("cursor").HasPrompt(content)
	}
	return true
}

// MenuOpenAtInput reports an open selection menu or dialog at the bottom of
// a pane (ANSI stripped) for detector tool. While one is open, typed keys
// and Enter choose an option. message, when non-empty, is text agent-deck
// has just typed: numbered rows that are its lines are not a menu.
//
// Claude and Codex use their own menu readers, plus Claude's numbered
// dialog (the cursor is "❯", and its replies start with "●", so a reply
// that opens with a numbered list is not a menu). Every other tool reads a
// highlighted numbered option with a second numbered option near it, the
// shape Gemini, Antigravity and most terminal prompts draw, and Antigravity
// adds its sign-in and workspace-trust rows.
func MenuOpenAtInput(tool, content, message string) bool {
	switch tool {
	case "codex":
		return tmux.CodexMenuOpen(content)
	case "claude":
		if tmux.NewPromptDetector("claude").ClassifySubstate(content) == tmux.SubstateInteractiveMenu {
			return true
		}
		return numberedMenuOpen(content, claudeSelectedRow, message)
	case "antigravity":
		if tmux.AntigravityMenuOpen(content) {
			return true
		}
	}
	return numberedMenuOpen(content, anySelectedRow, message)
}

var (
	claudeSelectedRow = regexp.MustCompile(`^[\s│┃|]*❯\s*\d+[.)]\s+(\S.*?)[\s│┃|]*$`)
	anySelectedRow    = regexp.MustCompile(`^[\s│┃|]*(?:❯|›|●|◉|▶|▸|►|→|>)\s*\d+[.)]\s+(\S.*?)[\s│┃|]*$`)
	plainOptionRow    = regexp.MustCompile(`^[\s│┃|]*\d+[.)]\s+(\S.*?)[\s│┃|]*$`)
)

// numberedMenuOpen reports a highlighted numbered option (selected) and a
// second, unhighlighted numbered option within the last rows of content. A
// highlighted row inside a Claude composer frame is a draft; rows whose
// text is a line of message are the text agent-deck just typed.
func numberedMenuOpen(content string, selected *regexp.Regexp, message string) bool {
	lines := tailLines(content, 12)
	typed := normalizeRow(message)
	ours := func(row string) bool {
		row = normalizeRow(row)
		return typed != "" && row != "" && strings.Contains(typed, row)
	}
	for i, l := range lines {
		m := selected.FindStringSubmatch(l)
		if m == nil || ours(m[1]) || insideComposerFrame(lines, i) {
			continue
		}
		for j, other := range lines {
			if j == i {
				continue
			}
			if o := plainOptionRow.FindStringSubmatch(other); o != nil && !ours(o[1]) {
				return true
			}
		}
	}
	return false
}

// insideComposerFrame reports that row i sits between two composer border
// lines: a draft that starts with "1. ", not a dialog.
func insideComposerFrame(lines []string, i int) bool {
	if i == 0 || !IsComposerBorderLine(lines[i-1]) {
		return false
	}
	for _, l := range lines[i+1:] {
		if IsComposerBorderLine(l) {
			return true
		}
	}
	return false
}

func normalizeRow(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// MenuOpenOnPane is MenuOpenAtInput on a raw capture (ANSI intact).
func MenuOpenOnPane(tool, raw string) bool {
	return MenuOpenAtInput(tool, tmux.StripANSI(raw), "")
}
