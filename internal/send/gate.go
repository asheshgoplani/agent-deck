package send

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// The input gate: the one transport every automated keystroke into an agent
// pane goes through (PR #3619 rework).
//
// WaitForAgentReady decides readiness on a capture that can be 300 ms old
// when it returns, and every later check used to look at whichever pane the
// session target resolved to at that moment. A trust or approval menu drawn
// in the gap took the typed keys, and the Enter picked its highlighted
// option. The gate closes that with four rules:
//
//  1. It pins the pane by its immutable pane id once, and captures and
//     writes only that pane (tmux.PinnedPane).
//  2. It captures immediately before every key batch: each paste or chunk,
//     the vim insert keys, and the message's one Enter, after the
//     transport has staged its paste buffer.
//  3. It lets a batch through only when that capture positively shows the
//     tool's input composer as the current input surface (an allow-list per
//     tool family). A blank, partial, unknown or unreadable frame refuses.
//  4. It judges only the input surface at the bottom of the pane, as each
//     tool delimits it, never transcript rows above it. Rows that show this
//     operation's own text are ours only by position (round 4): a block
//     that starts on the surface's input row, under the same rows that were
//     above that row before the first batch, and shows the start of the
//     message. A shape that uses any other row is the tool's. Finding the
//     message in the pane never authorises a batch on its own.

// ErrInputBoundary is wrapped by every refusal of the input gate.
var ErrInputBoundary = errors.New("input prompt changed before the send")

// InputBoundaryError is the gate's refusal. Typed reports whether any key
// batch of this operation had already been sent (the rest, and the Enter,
// were withheld); Menu that the refused frame showed a selection menu.
type InputBoundaryError struct {
	Typed  bool
	Menu   bool
	Reason string
	// Hold is why the tool takes no message now (SetHold), "" for any other
	// refusal.
	Hold string
	// Final: trying again later does not help.
	Final bool
}

func (e *InputBoundaryError) Error() string {
	if e.Final && !e.Typed {
		return e.Reason
	}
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

// gateStage is what the next key batch is.
type gateStage int

const (
	// stageType: text (or the vim insert keys before it) is about to go out.
	stageType gateStage = iota
	// stageEnter: the Enter that submits what this operation typed.
	stageEnter
	// stageBareEnter: an Enter with nothing typed in the same operation (a
	// verify-loop nudge or a retry).
	stageBareEnter
)

// Gate families. session.InputGateTool maps an agent-deck tool name to one.
const (
	GateClaude      = "claude"
	GateCodex       = "codex"
	GateGemini      = "gemini"
	GateAntigravity = "antigravity"
	GateOpenCode    = "opencode"
	GateCrush       = "crush"
	// GateShell is the plain shell's family (and a raw pane's): its composer
	// is a prompt line at the bottom of the pane (gate_shell.go).
	GateShell = "shell"
	// GateCustom is a custom tool with no known composer. With
	// prompt_patterns configured, one of them in the bottom rows is its
	// composer; without, a shell-style prompt row is held to the shell rule
	// and anything else passes unless it shows a menu, a dialog or an
	// approval panel (main's behaviour, plus those refusals).
	GateCustom = "custom"
)

// detectorGateTools had only a status detector before round 3; each now
// has a reader of its own input surface (gate_tools.go).
var detectorGateTools = map[string]bool{"cursor": true, "deepseek": true, "omp": true, "devin": true}

// ComposerAtInput reports whether content (ANSI stripped) positively shows
// tool's input composer as the current input surface at the bottom of the
// pane. Text typed into the composer does not change the answer. Anything
// else, blank, half drawn, a dialog, a menu, an unknown shape, is false.
// tool is a gate family (session.InputGateTool).
func ComposerAtInput(tool, content string) bool {
	return composerAtInput(tool, content, nil, nil)
}

// inputSurface is content (ANSI stripped) as the gate judges it: without the
// jobs Antigravity lists between its composer and its footer, and with Codex's
// unattached lined composer in the layout composerAtInput reads.
func inputSurface(tool, content string) string {
	switch tool {
	case GateAntigravity:
		return tmux.WithoutAntigravityTasks(content)
	case GateCodex:
		return tmux.CodexPlainComposer(content)
	default:
		return content
	}
}

// composerAtInput is ComposerAtInput with the tool's resolved prompt
// patterns (the built-in defaults merged with the user's config.toml
// overrides and extras); nil means the defaults. own is the text this
// operation has already typed and where (nil before the first batch): rows
// that hold it at that place are ours, never the tool's (ownMarks). An approval, permission or trust panel at
// the input surface refuses for every family, before any family's own
// reader is asked (approvalPanel).
func composerAtInput(tool, content string, patterns *tmux.ResolvedPatterns, own *ownText) bool {
	content = inputSurface(tool, content)
	lines := trimmedLines(content)
	if box, ok := findInputBox(tool, lines); ok {
		takes, _ := box.takes(own)
		return takes
	}
	if _, panel := approvalPanel(tool, lines, patterns, own); panel {
		return false
	}
	ours := ownMarksFor(tool, lines, patterns, own)
	switch tool {
	case GateClaude:
		return claudeComposerAtBottom(content)
	case GateCodex:
		return !tmux.CodexMenuOpen(content) && codexCellAtBottom(content, ours)
	case GateGemini:
		return geminiInputBoxAtBottom(content)
	case GateAntigravity:
		whole, _ := antigravityDraftFooter(lines, own)
		return tmux.AntigravityComposerAtBottom(content) || whole
	case GateOpenCode, "opencode2":
		return tmux.AgentComposerVisible("opencode", content)
	case GateCrush:
		return false // its box is in inputBoxes, or there is none on the screen
	case "devin":
		return devinComposerAtBottom(content)
	case GateCustom:
		if patterns != nil && len(patterns.PromptStrings)+len(patterns.PromptRegexps) > 0 {
			return patternsAtBottom(patterns, content, own)
		}
		if _, ok := shellPromptRow(content); ok {
			return true
		}
		return customSurfaceClear(content, ours)
	}
	switch tool {
	case "cursor":
		return cursorComposerAtBottom(content, ours)
	case "deepseek":
		return deepseekReadyAtBottom(content, ours)
	case "omp":
		return ompComposerAtBottom(content, ours)
	}
	if patternGateTool(tool) {
		if patterns != nil {
			return patternsAtBottom(patterns, content, own)
		}
		return patternsAtBottom(defaultPatterns(tool), content, own)
	}
	_, ok := shellPromptRow(content)
	return ok
}

// devinComposerAtBottom: Devin's ruled composer, a "❭" row with a border
// rule right above it and one below its continuation rows, followed by at
// most Devin's two footer rows. Devin's tool-approval panel draws "❭ Allow"
// with no rules and a key-hint footer, so it never matches (captured live:
// status_corpus/devin-local-3000.15.14-*.txt).
func devinComposerAtBottom(content string) bool {
	lines := trimmedLines(content)
	cell := -1
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-12; i-- {
		if strings.HasPrefix(lines[i], "❭") {
			cell = i
			break
		}
	}
	if cell < 1 || !IsComposerBorderLine(lines[cell-1]) {
		return false
	}
	end := -1
	for i := cell + 1; i < len(lines); i++ {
		if IsComposerBorderLine(lines[i]) {
			end = i
			break
		}
		if strings.TrimSpace(lines[i]) != "" && !startsIndented(lines[i]) {
			return false
		}
	}
	if end < 0 || len(nonBlank(lines[end+1:])) > 2 {
		return false
	}
	for _, l := range lines[end+1:] {
		if dialogFooter(l) || optionRow.MatchString(l) {
			return false
		}
	}
	return true
}

// customSurfaceClear is the rule for a custom tool that configures no
// prompt_patterns and does not show a shell-style prompt row: main sent to
// such a pane without looking, and the gate keeps that, except that a blank
// pane, a dialog footer as the bottom row, or a panel whose rows reach the
// bottom row (approvalPanel, modeBottom) refuses. Lists and quotes in the
// transcript above the bottom row never refuse (round 4, conductor
// decision 3). session.GatedPane logs a warning that the tool has no prompt
// pattern to check. ours marks the rows of this operation's text.
func customSurfaceClear(content string, ours []bool) bool {
	lines := trimmedLines(content)
	if len(nonBlank(lines)) == 0 {
		return false
	}
	last := len(lines) - 1
	return !dialogFooter(lines[last]) || (last < len(ours) && ours[last])
}

// patternsAtBottom: one of the resolved prompt patterns matches the last
// rows of the pane, with no menu there that is not our text.
func patternsAtBottom(resolved *tmux.ResolvedPatterns, content string, own *ownText) bool {
	_, _, ok := patternRowAtBottom(resolved, content, own)
	return ok
}

// patternRowAtBottom finds the bottom-most of the last 8 rows that one of
// the prompt patterns matches, with no menu in those rows (a dialog's key
// hints are approvalPanel's: it reads them on the input surface only). It
// returns the row's index in trimmedLines and the text before the match. A
// pattern that is itself a question marks a dialog and is not used. own is
// this operation's text: a menu shape made only of its rows, typed at the
// matched row, is our text (round 4: "> 1. run the tests" typed at a "> "
// prompt).
func patternRowAtBottom(resolved *tmux.ResolvedPatterns, content string, own *ownText) (idx int, prefix string, ok bool) {
	idx, prefix, ok = patternRowAt(resolved, content)
	if !ok {
		return -1, "", false
	}
	lines := trimmedLines(content)
	ours := ownMarks(lines, region{start: idx, input: idx, end: len(lines) - 1, delimited: true}, own)
	if menuRowsAtBottomExcept(lines, ours) {
		return -1, "", false
	}
	return idx, prefix, true
}

// patternRowAt is patternRowAtBottom without the menu check.
func patternRowAt(resolved *tmux.ResolvedPatterns, content string) (idx int, prefix string, ok bool) {
	if resolved == nil {
		return -1, "", false
	}
	lines := trimmedLines(content)
	from := len(lines)
	for seen := 0; from > 0 && seen < 8; {
		from--
		if strings.TrimSpace(lines[from]) != "" {
			seen++
		}
	}
	for i := len(lines) - 1; i >= from; i-- {
		for _, p := range resolved.PromptStrings {
			if p != "" && !strings.Contains(p, "?") {
				if at := strings.Index(lines[i], p); at >= 0 {
					return i, lines[i][:at], true
				}
			}
		}
		for _, re := range resolved.PromptRegexps {
			if strings.Contains(re.String(), `\?`) {
				continue
			}
			if loc := re.FindStringIndex(lines[i]); loc != nil {
				return i, lines[i][:loc[0]], true
			}
		}
	}
	// Patterns that span rows (or anchor on the frame) are matched on the
	// bottom rows joined; they give no row anchor.
	bottom := strings.Join(lines[from:], "\n")
	for _, re := range resolved.PromptRegexps {
		if !strings.Contains(re.String(), `\?`) && re.MatchString(bottom) {
			return len(lines) - 1, "", true
		}
	}
	return -1, "", false
}

// patternGateTool: a built-in tool with no composer reader of its own (pi,
// kimi, copilot, ...): its input surface is one of its own prompt patterns
// in the bottom rows (patterns.go), with no menu there.
func patternGateTool(tool string) bool {
	return tool != GateShell && tmux.DefaultRawPatterns(tool) != nil
}

var (
	gatePatternsMu sync.Mutex
	gatePatterns   = map[string]*tmux.ResolvedPatterns{}
)

// menuShownAtInput is only a label for a refusal (menu_open rather than
// composer_blocked): the refusal itself comes from ComposerAtInput.
func menuShownAtInput(tool, content string) bool {
	switch tool {
	case GateCodex:
		return tmux.CodexMenuOpen(content)
	case GateAntigravity:
		if tmux.AntigravityMenuOpen(content) {
			return true
		}
	case GateClaude:
		if DialogOpen(content) {
			return true
		}
	}
	return menuRowsAtBottom(content)
}

// MenuOpenOnPane reports, for a raw capture, a selection menu at the bottom
// of the pane for gate family tool. It only labels; it never authorises.
func MenuOpenOnPane(tool, raw string) bool {
	content := tmux.StripANSI(raw)
	if ComposerAtInput(tool, content) {
		return false
	}
	_, panel := approvalPanel(tool, trimmedLines(content), nil, nil)
	return panel || menuShownAtInput(tool, content)
}

// --- Claude -----------------------------------------------------------------

// claudeComposerAtBottom: Claude's framed composer (a rule, the ❯ prompt
// line, a rule) with only Claude's footer below it, and no dialog rows in
// that footer.
func claudeComposerAtBottom(content string) bool {
	if !tmux.AgentComposerVisible("claude", content) {
		return false
	}
	lines := trimmedLines(content)
	_, bottom := ComposerBounds(lines)
	if bottom < 0 {
		return false
	}
	for _, l := range lines[bottom+1:] {
		// Claude's footer can carry a custom status line ("1. main ✓") and
		// "↓ to navigate" for background shells: only a highlighted option
		// or a dialog's confirm/cancel hint below the box is a dialog.
		if selectedOptionRow.MatchString(l) || claudeDialogFooter(l) {
			return false
		}
	}
	return true
}

func claudeDialogFooter(line string) bool {
	l := strings.ToLower(line)
	return strings.Contains(l, "enter to confirm") || strings.Contains(l, "esc to cancel") || strings.Contains(l, "enter to select")
}

// --- Codex ------------------------------------------------------------------

// codexCellAtBottom: the last column-0 "›" cell is the bottom of the pane:
// every non-blank row after it is indented (input continuation and the
// model footer).
func codexCellAtBottom(content string, ours []bool) bool {
	lines := trimmedLines(content)
	start := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], codexPromptGlyph) {
			start = i
			break
		}
	}
	if start < 0 {
		return false
	}
	for i := start + 1; i < len(lines); i++ {
		l := lines[i]
		if strings.TrimSpace(l) != "" && !startsIndented(l) {
			return false
		}
		if dialogFooter(l) && !ours[i] {
			return false
		}
	}
	return true
}

// --- Gemini -----------------------------------------------------------------

// geminiInputBoxAtBottom: the last box in the pane is Gemini's input box
// (its first row is the "> " prompt), and at most a short status footer
// follows it. Gemini's approval dialog is a box too, but its first row is
// the question, never the prompt.
func geminiInputBoxAtBottom(content string) bool {
	lines := trimmedLines(content)
	if n := len(lines); n > 0 && strings.HasPrefix(strings.TrimSpace(lines[n-1]), "gemini>") {
		return true
	}
	bottom := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "╰") {
			bottom = i
			break
		}
	}
	if bottom < 0 || len(nonBlank(lines[bottom+1:])) > 6 {
		return false
	}
	for _, l := range lines[bottom+1:] {
		if strings.ContainsAny(l, "│╭╮") || optionRow.MatchString(l) || dialogFooter(l) {
			return false
		}
	}
	top := -1
	for i := bottom - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "╭") {
			top = i
			break
		}
		if !strings.HasPrefix(strings.TrimSpace(lines[i]), "│") {
			return false
		}
	}
	if top < 0 || top+1 >= bottom {
		return false
	}
	first := strings.TrimSpace(strings.Trim(strings.TrimSpace(lines[top+1]), "│"))
	return first == ">" || strings.HasPrefix(first, "> ") || first == "!" || strings.HasPrefix(first, "! ")
}

// --- shared -----------------------------------------------------------------

// optionRow is a selection option row: a number with "." or ")" after an
// optional cursor glyph.
var optionRow = regexp.MustCompile(`^[\s│┃|]*(?:[❯›●◉▶▸►→>*]\s*)?\d+[.)]\s+\S`)

// selectedOptionRow is a highlighted option row.
var selectedOptionRow = regexp.MustCompile(`^[\s│┃|]*[❯›●◉▶▸►→>]\s*\d+[.)]\s+\S`)

func dialogFooter(line string) bool {
	l := strings.ToLower(line)
	return strings.Contains(l, "enter to confirm") || strings.Contains(l, "esc to cancel") ||
		strings.Contains(l, "enter to select") || strings.Contains(l, "to navigate")
}

// menuRowsAtBottom: a highlighted option row and another option row among
// the last 6 non-blank rows. Rows higher up are transcript.
func menuRowsAtBottom(content string) bool {
	rows := nonBlank(trimmedLines(content))
	if len(rows) > 6 {
		rows = rows[len(rows)-6:]
	}
	selected, options := false, 0
	for _, r := range rows {
		if selectedOptionRow.MatchString(r) {
			selected = true
		}
		if optionRow.MatchString(r) {
			options++
		}
	}
	return selected && options >= 2
}

func trimmedLines(content string) []string {
	lines := strings.Split(strings.ReplaceAll(content, "\r", ""), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func nonBlank(lines []string) []string {
	var out []string
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

func squash(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// --- the gated pane ---------------------------------------------------------

// gatedTransport is the pane surface the gate drives: every write takes a
// before hook that runs immediately before each key batch. *tmux.PinnedPane
// implements it; other targets are adapted by rawTransport.
type gatedTransport interface {
	CapturePaneFresh() (string, error)
	SendKeysAndEnterCheckedGuarded(keys string, capture func() (string, error), check tmux.PostPasteCheck, before func() error) error
	SendEnterChecked(before func() error) error
	SendKeysChunkedChecked(content string, before func() error) error
	SendDraftChecked(content string, before func() error) error
	SendCtrlCChecked(before func() error) error
}

// panePinner is implemented by *tmux.Session.
type panePinner interface {
	PinPane() (*tmux.PinnedPane, error)
}

// GatedPane is the gated transport (see the top of this file). It
// implements the send paths' target interfaces (TypedSender, EnterPresser,
// the CLI's sendRetryTarget, the TUI's conductorPane), so it drops in
// wherever a *tmux.Session was handed to an automated sender.
//
// One GatedPane serves one send operation and its retries: it pins the pane
// on first use and keeps it.
type GatedPane struct {
	raw      any
	tool     string
	patterns *tmux.ResolvedPatterns // the tool's resolved prompt patterns; nil: defaults

	mu       sync.Mutex
	resolved bool
	pane     gatedTransport
	pinErr   error
	prompt   *shellPrompt   // shell rule: the prompt row typing started on
	anchor   *patternAnchor // custom prompt_patterns: the row the pattern matched
	own      *ownText       // where this operation's text was typed (first batch)
	message  string         // what the current operation types
	typed    int            // key batches this operation sent
	boxHeld  bool           // BoxHeldMessage
	// kimiBoxed: Kimi's empty input box was on the screen before the first key.
	kimiBoxed bool
	inBox     time.Time     // when the box first held our whole "/command", or our text in Kimi's
	echo      time.Duration // EchoWait for this pane; 0: the default

	hold   func(content string) string // SetHold
	hermes bool                        // SetHermes
	held   bool                        // the last look: our text waits for Hermes (waitsFor)
	heldAt time.Time                   // the first look that met a turn, once in an operation
	noRow  bool                        // Hermes' status row was off when typing began
	coming time.Time                   // the first look that met only the start of our text
	unsure time.Time                   // the first look since the last turn that met anything else than our text in a free box

	ompAtRest bool // no turn ran in Oh My Pi when typing began

	entered     bool   // the message's Enter was handed to the pane; begin keeps it
	enteredText string // that message
	needsFrame  bool   // the message was changed for Claude's input box, see claudeBoxShown
}

// patternAnchor is where a custom tool's prompt pattern matched before the
// first batch: typing may replace a placeholder the pattern matched, so
// later batches need the same row, with the same text before the match,
// under unchanged rows.
type patternAnchor struct {
	idx    int
	prefix string
	above  []string
}

// Gated wraps target behind the input gate for gate family tool
// (session.InputGateTool). A *GatedPane is returned as is.
func Gated(target any, tool string) *GatedPane {
	return GatedWithPatterns(target, tool, nil)
}

// GatedWithPatterns is Gated with the tool's resolved prompt patterns (its
// defaults merged with the user's config.toml prompt_patterns and
// prompt_patterns_extra). They are the composer signal of a pattern tool
// and of a custom tool; nil means the built-in defaults.
func GatedWithPatterns(target any, tool string, patterns *tmux.ResolvedPatterns) *GatedPane {
	if g, ok := target.(*GatedPane); ok {
		return g
	}
	g := &GatedPane{raw: target, tool: tool, patterns: patterns}
	if tool == "kimi" {
		g.hold = kimiHold
	}
	return g
}

// InputGate marks a gated pane: the shared submit paths re-gate any target
// that can reach a real pane (it can pin one) unless it carries this.
// Wrappers that forward to a GatedPane return it.
func (g *GatedPane) InputGate() *GatedPane { return g }

// inputGated is implemented by *GatedPane and by wrappers that forward to
// one.
type inputGated interface{ InputGate() *GatedPane }

// ensureGated returns target unchanged when it is gated, or when it cannot
// reach a tmux pane (it cannot pin one: a test fake). Anything else, a raw
// *tmux.Session or a wrapper that embeds one, is gated with the shell rule,
// the strictest family.
func ensureGated(target any) any {
	if _, ok := target.(inputGated); ok {
		return target
	}
	if _, ok := target.(panePinner); ok {
		return Gated(target, GateShell)
	}
	return target
}

// Tool is the gate family.
func (g *GatedPane) Tool() string { return g.tool }

func (g *GatedPane) transport() (gatedTransport, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.resolved {
		g.resolved = true
		if p, ok := g.raw.(panePinner); ok {
			pinned, err := p.PinPane()
			if err != nil {
				g.pinErr = err
			} else {
				g.pane = pinned
			}
		} else {
			g.pane = rawTransport{g.raw}
		}
	}
	if g.pinErr != nil {
		return nil, &InputBoundaryError{Reason: fmt.Sprintf("pane could not be pinned (%v)", g.pinErr)}
	}
	return g.pane, nil
}

// CapturePaneFresh captures the pinned pane.
func (g *GatedPane) CapturePaneFresh() (string, error) {
	t, err := g.transport()
	if err != nil {
		return "", err
	}
	return t.CapturePaneFresh()
}

// GetStatus is the wrapped target's status.
func (g *GatedPane) GetStatus() (string, error) {
	if s, ok := g.raw.(interface{ GetStatus() (string, error) }); ok {
		return s.GetStatus()
	}
	return "", errors.New("target has no status")
}

// EnterPressed reports whether this message's Enter was handed to the pane. It
// stays true when the key's own command failed: the key may have gone out.
func (g *GatedPane) EnterPressed() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.entered
}

// noteEnter records, right before an Enter, whether the gate let it out. A plain
// terminal reads line after line and keeps no such record.
func (g *GatedPane) noteEnter(out bool) {
	if g.tool == GateShell {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.entered, g.enteredText = out, g.message
}

// oneEnter refuses every further key for a message whose Enter went out: typing
// it again, and a key with no text of its own (text ""). Another text is a new
// message.
func (g *GatedPane) oneEnter(text string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.entered {
		return nil
	}
	if text != "" && strings.TrimSpace(text) != strings.TrimSpace(g.enteredText) {
		g.entered, g.enteredText = false, ""
		return nil
	}
	return &InputBoundaryError{Typed: true, Reason: "Enter was already pressed for this message"}
}

func (g *GatedPane) begin(message string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.needsFrame = false
	g.message, g.typed, g.prompt, g.anchor, g.own, g.boxHeld, g.inBox, g.held, g.heldAt, g.coming, g.unsure = message, 0, nil, nil, nil, false, time.Time{}, false, time.Time{}, time.Time{}, time.Time{}
}

// A pane that is still drawing its input line (a shell or agent that has
// just started, or one mid-redraw) is read again for up to firstInputWait
// before the first batch is refused. Nothing is typed while it waits, and
// an open menu or an unreadable pane is refused at once.
var (
	firstInputWait = time.Second
	firstInputPoll = 50 * time.Millisecond
	// commandListWait is how long a "/command" has to be in the box, without
	// another one in an open list, before its Enter.
	commandListWait = 300 * time.Millisecond
	// noListWait is that time for a "/command" while no list is open.
	noListWait = 1500 * time.Millisecond
)

// hermesEnterWait is how long Hermes' box shows our text before the Enter:
// Hermes reads an Enter within 50 ms of the last change as a line break (seen
// in Hermes 0.21.7: _RAPID_INPUT_ENTER_WINDOW_S in hermes_cli/cli_tui_mixin.py).
const hermesEnterWait = 150 * time.Millisecond

// hermesRowOffRefusal is why a long message is not typed while Hermes shows no
// status row.
const hermesRowOffRefusal = "Hermes' status row is off, so agent-deck can't tell whether it is working. " +
	"Switch the row on or send a shorter message."

// How long our text waits in Hermes' box for its Enter: while the screen does
// not show it in a free box, as when Hermes draws it anew after a change of
// the window's width or before a turn, and while a turn runs that Hermes began by
// itself.
var (
	hermesUnsureWait = 3 * time.Second
	hermesTurnWait   = time.Minute
)

// judge decides whether the next batch, of stage, may go out: the pinned
// pane shows the tool's input surface, and no shell has taken the agent's
// place behind it. A pass counts the batch as sent.
func (g *GatedPane) judge(t gatedTransport, stage gateStage) error {
	for {
		again, err := g.judgeRound(t, stage)
		if err == nil || !again {
			return err
		}
	}
}

// judgeRound is one round of judge; again reports that Hermes stopped being
// ready between its looks, and that our text waits for it.
func (g *GatedPane) judgeRound(t gatedTransport, stage gateStage) (again bool, err error) {
	if err := g.judgeSurface(t, stage); err != nil {
		return false, g.nameLeftoverShell(t, err)
	}
	if err := g.refuseShellForeground(t, stage); err != nil {
		return false, err
	}
	if stage != stageEnter || len(boxShapes(g.tool)) == 0 && !g.hermes {
		return false, nil
	}
	if g.hermes {
		time.Sleep(hermesEnterWait)
	}
	// The screen is the last thing looked at before an Enter: a dialog can open
	// during the check above.
	_, err = g.judgeOnce(t, stage)
	g.mu.Lock()
	defer g.mu.Unlock()
	again = err != nil && g.held
	if err == nil || again {
		g.typed-- // the same batch
	}
	return again, err
}

// judgeSurface is judge's reading of the screen alone.
func (g *GatedPane) judgeSurface(t gatedTransport, stage gateStage) error {
	wait := firstInputWait
	if stage != stageType || g.typedCount() > 0 {
		wait = g.echoWait()
	}
	deadline := time.Now().Add(wait)
	for {
		retry, err := g.judgeOnce(t, stage)
		if g.waits() {
			deadline = time.Now().Add(wait)
		}
		if err == nil || !retry || time.Now().After(deadline) {
			return err
		}
		time.Sleep(firstInputPoll)
	}
}

// BoxHeldMessage reports that the input box held the whole message right
// before its Enter: it was not lost on the way, whatever the pane shows later.
func (g *GatedPane) BoxHeldMessage() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.boxHeld
}

func (g *GatedPane) waits() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.held
}

// waitsFor reports that our text, typed already, waits a while longer for its
// Enter after a look that refused it: why is HermesHold's answer, and pending
// that the text is still coming in. No picture alone refuses it but a question's.
func (g *GatedPane) waitsFor(why string, pending bool) bool {
	since, limit := &g.unsure, hermesUnsureWait
	switch {
	case tmux.HermesAsks(why):
		return false
	case why == tmux.HermesTurn:
		g.unsure = time.Time{}
		since, limit = &g.heldAt, hermesTurnWait
	case pending:
		since, limit = &g.coming, max(limit, g.echoLimit())
	}
	if since.IsZero() {
		*since = time.Now()
	}
	return time.Since(*since) < limit
}

func (g *GatedPane) typedCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.typed
}

// EchoWait bounds how long the gate re-reads a shell pane whose prompt row
// still shows only the start of what was typed (a slow echo: an ssh hop, a
// loaded host) before it withholds the Enter and reports the text typed
// but not submitted. It never presses Enter on a frame it has not judged.
// [send] echo_wait_ms in config.toml sets it (session.GatedPane).
var EchoWait = 2 * time.Second

// boxEchoWait is EchoWait for a program of the input box table: on a busy
// machine OpenCode shows typed text only after more than 2 s, and an Enter
// withheld by then leaves the text in the box.
const boxEchoWait = 10 * time.Second

// kimiEnterWait is how long Kimi's box has held our typed text before its Enter:
// Kimi Code 2.11.0 takes an Enter within 0.2 s of a typed key as a line break. A
// framed paste has no such time.
const kimiEnterWait = 500 * time.Millisecond

// kimiKeys reports a message that reaches Kimi's input box as typed keys. A screen
// that showed no such box before the first key, as with a prompt of the user's own,
// is judged by its prompt alone.
func (g *GatedPane) kimiKeys() bool {
	return g.kimiBoxed && tmux.TypedAsKeys(tmux.MessageText(g.message))
}

func (g *GatedPane) echoWait() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.echoLimit()
}

func (g *GatedPane) echoLimit() time.Duration {
	if g.echo > 0 {
		return g.echo
	}
	if len(boxShapes(g.tool)) > 0 || g.tool == "pi" || g.tool == "omp" || g.kimiKeys() || g.hermes {
		return max(EchoWait, boxEchoWait)
	}
	return EchoWait
}

// SetEchoWait sets this pane's EchoWait; d <= 0 keeps the default.
func (g *GatedPane) SetEchoWait(d time.Duration) *GatedPane {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.echo = d
	return g
}

// crushTurn is the last row of Crush 1.2.1 during a turn: key hints, but no menu.
var crushTurn = regexp.MustCompile(`esc cancel • tab focus chat[^\n]*\s*$`)

// SetHold gives the gate a tool's own rule for when it takes no message: why
// reads an ANSI-stripped screen and names the reason, "" when the tool is at
// rest. It is asked before every key batch.
func (g *GatedPane) SetHold(why func(content string) string) *GatedPane {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold = why
	return g
}

// SetHermes gives the gate Hermes' rules: it is sent a message at rest only,
// and the Enter goes out for our own text only.
func (g *GatedPane) SetHermes() *GatedPane {
	g.SetHold(tmux.HermesHold)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hermes = true
	return g
}

func heldSentence(tool, why string) string {
	return fmt.Sprintf("%s is working (%s), nothing was typed; use --queue or try again when it is done", ToolLabel(tool), why)
}

// HeldError is the refusal of a send that typed nothing because tool is busy.
func HeldError(tool, why string) error {
	return &InputBoundaryError{Menu: why == HoldQuestion, Hold: why, Reason: heldSentence(tool, why)}
}

// HoldReason is the rule's answer for the screen as it is now; an unreadable
// pane is a reason too. It types nothing.
func (g *GatedPane) HoldReason() string {
	g.mu.Lock()
	why := g.hold
	g.mu.Unlock()
	if why == nil {
		return ""
	}
	raw, err := g.CapturePaneFresh()
	if err != nil {
		return "its screen cannot be read"
	}
	return why(tmux.StripANSI(raw))
}

// judgeOnce is one capture and verdict. retry reports a refusal of the
// first batch for want of a ready input line (no menu, pane readable).
func (g *GatedPane) judgeOnce(t gatedTransport, stage gateStage) (retry bool, err error) {
	raw, captureErr := t.CapturePaneFresh()
	away := g.tool == GateCrush && cursorAway(t, g.tool, raw)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held = false
	holds, pending := "", false
	if g.hermes && stage == stageEnter {
		defer func() {
			g.held = err != nil && g.waitsFor(holds, pending)
			retry = g.held
		}()
	}
	first := stage == stageType && g.typed == 0
	if first {
		tool := g.tool
		if g.hermes {
			tool = "hermes"
		}
		if err := MessageRefusal(tool, g.message); err != nil {
			return false, &InputBoundaryError{Reason: err.Error()}
		}
	}
	refuse := func(menu bool, reason string) error {
		return &InputBoundaryError{Typed: g.typed > 0 || stage == stageEnter, Menu: menu, Reason: reason}
	}
	if captureErr != nil {
		return false, refuse(false, fmt.Sprintf("pane unreadable before %s (%v)", stageName(stage), captureErr))
	}
	// The rows above the input row are remembered with the first batch: both
	// frames in the one layout composerAtInput reads.
	content := inputSurface(g.tool, tmux.StripANSI(raw))
	if why, dialog := noCrushBox(g.tool, trimmedLines(content)); why != "" {
		g.logRefused(stage, "no input box")
		return first, refuse(dialog, why)
	}
	if dialogOver(g.tool, raw) {
		g.logRefused(stage, "dialog")
		return false, refuse(true, "a dialog is open in the session, checked before "+stageName(stage))
	}
	if g.hold != nil {
		why := g.hold(content)
		if g.hermes && stage == stageEnter && why == "" && (g.noRow || tmux.HermesRowGone(content)) &&
			(!tmux.HermesBoxSure(content) || hermesHidesState(content, g.message)) {
			why = tmux.HermesNoState
		}
		if why != "" {
			g.logRefused(stage, why)
			err := &InputBoundaryError{Typed: g.typed > 0 || stage == stageEnter, Menu: why == HoldQuestion, Hold: why, Reason: fmt.Sprintf("%s, checked before %s", why, stageName(stage))}
			if !err.Typed {
				err.Reason = heldSentence(g.tool, why)
			}
			holds = why
			return first, err
		}
	}
	if g.hermes && first && !hermesTextWaiting(raw, content) {
		_, _, g.noRow = tmux.HermesStatusOff(content)
		if hermesHidesState(content, g.message) {
			g.logRefused(stage, "status row off")
			return first, &InputBoundaryError{Final: true, Reason: hermesRowOffRefusal}
		}
	}
	var look crushLook
	if g.tool == GateCrush {
		if box, boxed := findInputBox(g.tool, trimmedLines(content)); boxed {
			look = crushLookAt(raw, box)
			if first && !box.working && strings.HasPrefix(trimmedLines(content)[box.bottom], "  ▼ YOLO ") && look.plain() {
				return first, refuse(false, crushPlainRefusal)
			}
		}
		if g.ownText() != nil && g.own.look.changed(look) {
			return false, refuse(false, crushShellRefusal)
		}
	}
	var ok bool
	if g.own != nil {
		g.own.hintReason = ""
		g.own.hintRow = 0
	}
	ok, pending = g.allows(raw, content, stage)
	ompWhy := ""
	if g.tool == "omp" {
		if _, over := approvalPanel(g.tool, trimmedLines(content), g.patterns, g.ownText()); over {
			ok, pending = false, false
		} else {
			ok, pending, ompWhy = g.ompJudge(raw, stage)
		}
	}
	if !ok {
		if _, boxed := findInputBox(g.tool, trimmedLines(content)); !boxed && !(pending && g.kimiKeys() && kimiTextOf(trimmedLines(content), tmux.MessageText(g.message))) {
			// What is in a known box is text, whatever it looks like.
			if why, panel := approvalPanel(g.tool, trimmedLines(content), g.patterns, g.ownText()); panel {
				if why == claudeEchoPending && stage == stageEnter {
					return true, refuse(false, why)
				}
				g.logRefused(stage, why)
				if first && crushTurn.MatchString(content) {
					return false, refuse(false, "Crush is working, nothing was typed")
				}
				return false, refuse(true, fmt.Sprintf("a question is open in the session: interactive menu open before %s (%s at the input surface)", stageName(stage), why))
			}
			if menuShownAtInput(g.tool, content) {
				g.logRefused(stage, "menu")
				return false, refuse(true, fmt.Sprintf("a question is open in the session: interactive menu open before %s", stageName(stage)))
			}
		}
		if box, boxed := findInputBox(g.tool, trimmedLines(content)); !pending && boxed && g.tool == GateCrush && g.ownText() != nil && !box.working {
			return false, refuse(false, "typed, not confirmed: the input box does not hold exactly the message")
		}
		if pending {
			if (stage == stageEnter || g.tool == GateCrush) && (len(boxShapes(g.tool)) > 0 || g.tool == "pi" || g.tool == "omp" || g.kimiKeys() || g.hermes) {
				return true, refuse(false, "typed, not confirmed: the input box did not show the whole message in time")
			}
			return true, refuse(false, fmt.Sprintf("no ready input prompt before %s: the typed text did not finish echoing", stageName(stage)))
		}
		if !first {
			g.logRefused(stage, "input surface not recognised")
			if g.hermes && stage == stageEnter {
				return false, refuse(false, "not sent: the input box holds other text as well")
			}
			if box, boxed := findInputBox(g.tool, trimmedLines(content)); boxed && g.own != nil && (box.offersAnother(g.own) != "" || box.unlisted(g.own) && box.holds() == g.own.want) {
				if entry := box.chosenEntry(g.own); entry == noEntry || entry == "" {
					return false, refuse(false, fmt.Sprintf("not sent: %s does not offer this command now", ToolLabel(g.tool)))
				}
				return false, refuse(false, fmt.Sprintf("not sent: %s would run %s instead", ToolLabel(g.tool), box.offersAnother(g.own)))
			}
		}
		if ompWhy != "" {
			return first, refuse(false, ompWhy)
		}
		if first && (g.tool == GateAntigravity && antigravityTextWaiting(trimmedLines(content)) || g.tool == "kimi" && kimiTextInBox(trimmedLines(content)) || g.hermes && hermesTextWaiting(raw, content)) {
			return first, refuse(false, "text is waiting in the input box, send or clear it in the session first")
		}
		if first && g.tool == "pi" {
			if why := piRefusal(content); why != "" {
				return first, refuse(strings.HasPrefix(why, "a question"), why)
			}
		}
		if first {
			if why := inputBoxRefusal(g.tool, trimmedLines(content)); why != "" && (!strings.HasPrefix(why, "no ready") || !questionLike(trimmedLines(content))) {
				return first, refuse(false, why)
			}
		}
		if first && questionLike(trimmedLines(content)) {
			return first, refuse(false, "not sent, it looks like a question is open in the session: no ready input prompt before the paste")
		}
		return first, refuse(false, fmt.Sprintf("no ready input prompt before %s", stageName(stage)))
	}
	if away {
		return true, refuse(false, "not sent, the input box does not have the cursor before "+stageName(stage))
	}
	if first && g.needsFrame && !claudeBoxShown(raw) {
		g.prompt = nil // recorded in this look, which does not count
		return true, refuse(false, "Claude's input box is not on the screen before "+stageName(stage))
	}
	if first && g.message != "" {
		// Where the text goes: from now on, rows hold our text only at this
		// place (ownMarks).
		g.own = newOwnText(g.tool, trimmedLines(content), g.patterns, g.message)
		if g.own != nil {
			g.own.look = look
			if g.tool == "pi" {
				_, _, plain := tmux.PiInputRows(content)
				g.own.piDivided = !plain
				if !plain && (strings.ContainsAny(g.message, "│\t") || strings.Count(g.message, "\n") >= 12) {
					return false, refuse(false, "cannot verify this message in a divided Pi input box")
				}
			}
		}
	}
	if p, ok := t.(*tmux.PinnedPane); ok && g.tool == GateClaude && g.own != nil && (stage == stageEnter || stage == stageBareEnter) {
		p.ExpectClaudeEditor(g.own.hintWidth, strings.Count(raw, "\n"), g.own.hintRow)
	}
	if stage == stageEnter {
		g.boxHeld = boxHoldsOwn(g.tool, trimmedLines(content), g.ownText()) || g.tool == "omp" || g.hermes || g.kimiKeys() // their own rules have seen it
	}
	g.typed++
	return false, nil
}

// logRefused records a refusal. Gated takes any tool name, so the name is kept
// on one line like every other name in the log.
func (g *GatedPane) logRefused(stage gateStage, reason string) {
	gateLog.Info("input_gate_refused", "tool", logging.SanitizeValue(g.tool), "stage", stageName(stage), "reason", reason)
}

// ownText is the text this operation has typed so far and where, nil
// before the first batch.
func (g *GatedPane) ownText() *ownText {
	if g.typed == 0 {
		return nil
	}
	return g.own
}

// allows is the verdict on one frame for the next batch, of stage. pending
// reports a shell prompt row that still shows only the start of the typed
// text (its echo has not finished): the gate reads it again for a while.
func (g *GatedPane) allows(raw, content string, stage gateStage) (ok, pending bool) {
	typed := g.ownText()
	if g.hermes && stage == stageEnter && typed != nil {
		if ok, pending := hermesBoxTakes(raw, content, typed); !ok {
			return false, pending
		}
		if hermesMayHide(content, typed) {
			return false, false
		}
	}
	if g.hermes && stage == stageType && g.typed == 0 && hermesTextWaiting(raw, content) {
		return false, false
	}
	switch {
	case g.prompt != nil:
		// A shell rule recorded its prompt row before the first batch.
		return shellSurfaceAllows(*g.prompt, raw, content, g.message, stage != stageType)
	case g.anchor != nil:
		return g.anchorAllows(content, stage), false
	}
	first := stage == stageType && g.typed == 0
	switch {
	case g.tool == GateShell || !knownComposerFamily(g.tool):
		return first && g.recordShellPrompt(raw), false
	case g.tool == GateCustom:
		_, panel := approvalPanel(GateCustom, trimmedLines(content), g.patterns, typed)
		if g.hasPatterns() {
			if !first {
				return composerAtInput(GateCustom, content, g.patterns, typed), false
			}
			idx, prefix, ok := patternRowAtBottom(g.patterns, content, nil)
			if ok && !panel {
				g.anchor = &patternAnchor{idx: idx, prefix: prefix, above: append([]string(nil), trimmedLines(content)[:idx]...)}
			}
			return ok && !panel, false
		}
		if first && !g.hermes && g.recordShellPrompt(raw) {
			return true, false
		}
		return !panel && customSurfaceClear(content, ownMarksFor(GateCustom, trimmedLines(content), g.patterns, typed)), false
	}
	if g.tool == "pi" {
		if ok, pending := piBoxTakes(content, typed); !ok {
			return false, pending
		}
	}
	if g.tool == "kimi" && first {
		lines := trimmedLines(content)
		box, _ := kimiBox(lines)
		if waiting, _ := kimiTextWaiting(lines); waiting && (box.prompt || box.scrolled) {
			return false, false // a frame without the prompt is the banner
		}
		g.kimiBoxed = box.prompt && kimiBoxLast(lines)
	}
	if stage == stageEnter && g.kimiKeys() {
		want := squash(tmux.MessageText(g.message))
		if box, _ := kimiBox(trimmedLines(content)); box.held != want && !box.endsOf(want) {
			g.inBox = time.Time{}
			return false, true
		}
		if g.inBox.IsZero() {
			g.inBox = time.Now()
		}
		if time.Since(g.inBox) < kimiEnterWait {
			return false, true
		}
		if kimiBoxLast(trimmedLines(content)) {
			return true, false // a long line hides the prompt from the look below
		}
	}
	if box, ok := findInputBox(g.tool, trimmedLines(content)); ok && stage == stageEnter && box.isEmpty() && typed != nil && !box.working {
		// Our text is not in the box yet.
		return false, true
	}
	if g.tool == GateCrush && stage == stageBareEnter && typed == nil {
		return false, false // nothing of ours can be in the box
	}
	if composerAtInput(g.tool, content, g.patterns, typed) {
		if !first && typed != nil && len(boxShapes(g.tool)) > 0 && strings.HasPrefix(typed.text, "/") {
			// The list of commands may be drawn a moment after the text.
			if g.inBox.IsZero() {
				g.inBox = time.Now()
			}
			wait := commandListWait
			box, _ := findInputBox(g.tool, trimmedLines(content))
			unlisted := box.unlisted(typed)
			if unlisted {
				wait = noListWait
			}
			if time.Since(g.inBox) < wait {
				return false, true
			}
			if unlisted && box.shape.hints == nil { // Copilot closes its list behind the space
				return false, false
			}
		}
		return true, false
	}
	if g.tool == GateAntigravity && !first {
		_, start := antigravityDraftFooter(trimmedLines(content), typed)
		return false, start
	}
	if box, ok := findInputBox(g.tool, trimmedLines(content)); ok {
		_, start := box.takes(typed)
		return false, start && !first
	}
	if g.tool == GateClaude && first {
		// A Claude build that draws its prompt without the rule-bounded box:
		// "❯" alone on the bottom row (or with only a dimmed suggestion),
		// held to the shell rule. A shell prompt with text before the glyph
		// ("user@box:~$", "~/work ❯") is a shell, not Claude, and refuses.
		if p, ok := readShellPrompt(raw); ok && strings.TrimSpace(p.row) == "❯" && p.rprompt == "" {
			g.prompt = &p
			return true, false
		}
		return g.claudeGhostPrompt(raw, content), false
	}
	return false, false
}

func (g *GatedPane) hasPatterns() bool {
	return g.patterns != nil && len(g.patterns.PromptStrings)+len(g.patterns.PromptRegexps) > 0
}

// recordShellPrompt reads the shell rule's empty prompt row and records it.
func (g *GatedPane) recordShellPrompt(raw string) bool {
	p, ok := readShellPrompt(raw)
	if ok {
		g.prompt = &p
	}
	return ok
}

// anchorAllows: a custom tool's pattern matches the bottom rows again, or
// the row it matched before the first batch is still there with the same
// text before the match and the same rows above it, and from that row down
// the pane shows the start of this operation's text (round 3: a pattern at
// column 0 has no text before it, so any row used to pass); in both cases
// with no approval panel or menu at the input surface.
func (g *GatedPane) anchorAllows(content string, stage gateStage) bool {
	typed := g.ownText()
	lines := trimmedLines(content)
	if _, panel := approvalPanel(GateCustom, lines, g.patterns, typed); panel || menuRowsAtBottomExcept(lines, ownMarksFor(GateCustom, lines, g.patterns, typed)) {
		return false
	}
	if patternsAtBottom(g.patterns, content, typed) {
		return true
	}
	a := g.anchor
	if a.idx >= len(lines) || !sameRows(lines[:a.idx], a.above) || !strings.HasPrefix(lines[a.idx], a.prefix) {
		return false
	}
	var shown strings.Builder
	for _, l := range lines[a.idx:] {
		shown.WriteString(stripBox(l))
	}
	head := []rune(squash(tmux.MessageText(g.message)))
	if len(head) > 24 {
		head = head[:24]
	}
	return strings.Contains(squash(shown.String()), string(head))
}

func knownComposerFamily(tool string) bool {
	switch tool {
	case GateClaude, GateCodex, GateGemini, GateAntigravity, GateOpenCode, "opencode2", GateCrush, GateCustom, "cursor", "deepseek", "omp":
		return true
	}
	return detectorGateTools[tool] || patternGateTool(tool)
}

// claudeGhostPrompt: before the first batch, a box-less Claude prompt on
// the bottom row that shows only a dimmed suggestion or placeholder
// (ComposerBodyIsSuggestion, read from the ANSI capture) is an empty
// prompt. The suggestion is replaced by what is typed, so the later batches
// are held to the shell rule against the bare "❯".
func (g *GatedPane) claudeGhostPrompt(raw, content string) bool {
	lines := trimmedLines(content)
	if len(lines) == 0 {
		return false
	}
	idx := len(lines) - 1
	last := strings.TrimSpace(lines[idx])
	if !strings.HasPrefix(last, "❯ ") || optionRow.MatchString(last) || !ComposerBodyIsSuggestion(raw) {
		return false
	}
	vis := trimmedLines(visibleText(raw))
	if len(vis) != len(lines) {
		return false
	}
	g.prompt = &shellPrompt{row: "❯", idx: idx, above: append([]string(nil), vis[:idx]...), height: paneHeight(visibleText(raw))}
	return true
}

func stageName(s gateStage) string {
	switch s {
	case stageEnter:
		return "Enter"
	case stageBareEnter:
		return "a bare Enter"
	}
	return "the paste"
}

// AwaitInput polls the pinned pane until it shows the tool's input composer
// (shell family: an empty prompt line), up to timeout, and reports whether
// it did. It types nothing; the gate still judges every batch afterwards.
func (g *GatedPane) AwaitInput(timeout, poll time.Duration) bool {
	t, err := g.transport()
	if err != nil {
		return false
	}
	if poll <= 0 {
		poll = 200 * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	for {
		if raw, err := t.CapturePaneFresh(); err == nil && g.inputShown(tmux.StripANSI(raw)) {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(poll)
	}
}

func (g *GatedPane) inputShown(content string) bool {
	if !knownComposerFamily(g.tool) || g.tool == GateShell {
		_, ok := shellPromptRow(content)
		return ok
	}
	return composerAtInput(g.tool, content, g.patterns, nil)
}

// SendKeysAndEnter types keys and presses Enter, both gated.
func (g *GatedPane) SendKeysAndEnter(keys string) error {
	return g.SendKeysAndEnterCheckedGuarded(keys, nil, nil, nil)
}

// SendKeysAndEnterChecked is SendKeysAndEnter with the caller's post-paste
// check; check sees a capture of the pinned pane.
func (g *GatedPane) SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error {
	return g.SendKeysAndEnterCheckedGuarded(keys, capture, check, nil)
}

// SendKeysAndEnterCheckedGuarded runs the caller's before hook and then the
// gate immediately before every key batch. The batches after the caller's
// check has passed are the submitting Enter.
func (g *GatedPane) SendKeysAndEnterCheckedGuarded(keys string, callerCapture func() (string, error), check tmux.PostPasteCheck, before func() error) error {
	t, err := g.transport()
	if err != nil {
		return err
	}
	t = g.guardSubmit(t)
	closed := closeNameList(g.tool, keys)
	needsFrame := g.tool == GateClaude && closed != keys
	if needsFrame {
		screen, err := t.CapturePaneFresh()
		needsFrame = err == nil && claudeBoxShown(screen)
	}
	if needsFrame || g.tool != GateClaude {
		keys = closed
	}
	if err := g.oneEnter(keys); err != nil {
		return err
	}
	g.begin(keys)
	g.mu.Lock()
	g.needsFrame = needsFrame
	g.mu.Unlock()
	pieces, typed := []string{keys}, 0
	if g.tool == GateCrush {
		if screen, err := t.CapturePaneFresh(); err == nil {
			pieces = crushPieces(g.tool, keys, screen)
		}
	}
	enterNext := false
	hook := func() error {
		if before != nil {
			if err := before(); err != nil {
				return err
			}
		}
		stage := stageType
		if enterNext {
			stage, typed = stageEnter, len(pieces)
		}
		g.expectPieces(pieces[:typed])
		err := g.judge(t, stage)
		if stage == stageEnter {
			g.noteEnter(err == nil)
		}
		return err
	}
	afterPaste := func(pane string, captureErr error) (bool, error) {
		if check != nil {
			if ok, err := check(pane, captureErr); !ok {
				return false, err
			}
		}
		enterNext = true
		return true, nil
	}
	// The transport hands the post-paste check a capture: the caller's own
	// (which may trim it), else the pinned pane's. Without a caller check
	// nothing reads it, so skip that capture. The gate's verdict never rests
	// on it: the gate takes its own capture of the pinned pane right before
	// the Enter.
	capture := t.CapturePaneFresh
	if callerCapture != nil {
		capture = callerCapture
	}
	if check == nil {
		capture = func() (string, error) { return "", nil }
	}
	for ; typed < len(pieces)-1; typed++ {
		if err := t.SendKeysChunkedChecked(pieces[typed], hook); err != nil {
			return err
		}
	}
	return g.submitResult(t.SendKeysAndEnterCheckedGuarded(pieces[typed], capture, afterPaste, hook))
}

// expectPieces sets what Crush's box must hold before the next key: the pieces
// typed so far.
func (g *GatedPane) expectPieces(typed []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.tool != GateCrush || g.own == nil || len(typed) == 0 {
		return
	}
	g.own.text = tmux.MessageText(strings.Join(typed, ""))
	g.own.want = squash(g.own.text)
	g.own.last = len(squash(tmux.MessageText(typed[len(typed)-1])))
}

// SendEnter presses a bare Enter, gated.
func (g *GatedPane) SendEnter() error { return g.SendEnterChecked(nil) }

// SendEnterChecked is SendEnter behind the caller's before hook too.
func (g *GatedPane) SendEnterChecked(before func() error) error {
	return g.bareEnter(func(t gatedTransport) error {
		if before != nil {
			if err := before(); err != nil {
				return err
			}
		}
		return g.judge(t, stageBareEnter)
	})
}

// SendEnterLast is SendEnter with last as the final look before the key, after
// the gate's own.
func (g *GatedPane) SendEnterLast(last func() error) error {
	return g.bareEnter(func(t gatedTransport) error {
		if err := g.judge(t, stageBareEnter); err != nil {
			return err
		}
		return last()
	})
}

func (g *GatedPane) guardSubmit(t gatedTransport) gatedTransport {
	if p, ok := t.(*tmux.PinnedPane); ok && g.tool == GateClaude {
		return p.GuardClaude()
	}
	return t
}

func (g *GatedPane) submitResult(err error) error {
	if errors.Is(err, tmux.ErrClaudeChanged) {
		g.noteEnter(false)
		g.mu.Lock()
		defer g.mu.Unlock()
		why := err.Error()
		if g.own != nil && g.own.hintReason != "" {
			why = fmt.Sprintf("a question is open in the session: interactive menu open before Enter (%s at the input surface)", g.own.hintReason)
		}
		return &InputBoundaryError{Typed: g.typed > 0, Menu: true, Reason: why}
	}
	return err
}

// bareEnter presses Enter once allowed lets it out.
func (g *GatedPane) bareEnter(allowed func(gatedTransport) error) error {
	t, err := g.transport()
	if err != nil {
		return err
	}
	if err := g.oneEnter(""); err != nil {
		return err
	}
	t = g.guardSubmit(t)
	return g.submitResult(t.SendEnterChecked(func() error {
		err := allowed(t)
		g.noteEnter(err == nil)
		return err
	}))
}

// SendKeysChunked types content without pressing Enter (a draft), gated
// before every batch.
func (g *GatedPane) SendKeysChunked(content string) error {
	return g.SendKeysChunkedChecked(content, nil)
}

// SendKeysChunkedChecked is SendKeysChunked behind the caller's before hook
// too.
func (g *GatedPane) SendKeysChunkedChecked(content string, before func() error) error {
	t, err := g.transport()
	if err != nil {
		return err
	}
	if err := g.oneEnter(content); err != nil {
		return err
	}
	g.begin(content)
	return t.SendKeysChunkedChecked(content, func() error {
		if before != nil {
			if err := before(); err != nil {
				return err
			}
		}
		return g.judge(t, stageType)
	})
}

// SendDraft pastes content as an unsent draft without pressing Enter, gated
// immediately before paste-buffer and never degrading to unframed send-keys.
func (g *GatedPane) SendDraft(content string) error {
	return g.SendDraftChecked(content, nil)
}

// SendDraftChecked is SendDraft behind the caller's before hook too. Right
// before paste-buffer runs on the pinned pane, it also proves the pane's live
// foreground process group is the expected agent (and not a shell or proxy).
func (g *GatedPane) SendDraftChecked(content string, before func() error) error {
	t, err := g.transport()
	if err != nil {
		return err
	}
	g.begin(content)
	return t.SendDraftChecked(content, func() error {
		if before != nil {
			if err := before(); err != nil {
				return err
			}
		}
		if err := g.judge(t, stageType); err != nil {
			return err
		}
		fg, ok := t.(interface{ VerifyDraftForegroundAgent(string) error })
		if !ok {
			g.mu.Lock()
			g.typed = 0
			g.mu.Unlock()
			return &InputBoundaryError{Typed: false, Reason: "transport cannot verify pane foreground process"}
		}
		if err := fg.VerifyDraftForegroundAgent(g.tool); err != nil {
			g.mu.Lock()
			g.typed = 0
			g.mu.Unlock()
			return &InputBoundaryError{Typed: false, Reason: err.Error()}
		}
		return nil
	})
}

// SendCtrlC sends Ctrl+C, gated like a keystroke into the composer.
func (g *GatedPane) SendCtrlC() error {
	t, err := g.transport()
	if err != nil {
		return err
	}
	if err := g.oneEnter(""); err != nil {
		return err
	}
	g.begin("")
	return t.SendCtrlCChecked(func() error { return g.judge(t, stageType) })
}

// rawTransport adapts a target that cannot be pinned (a test fake, or a
// wrapper) to gatedTransport. Where the target has no hook of its own the
// gate runs right before the call, and the Enter's gate runs inside the
// post-paste check, after which the target presses Enter at once.
type rawTransport struct{ raw any }

func (r rawTransport) CapturePaneFresh() (string, error) {
	if c, ok := r.raw.(interface{ CapturePaneFresh() (string, error) }); ok {
		return c.CapturePaneFresh()
	}
	return "", errors.New("target cannot be captured")
}

func (r rawTransport) SendKeysAndEnterCheckedGuarded(keys string, capture func() (string, error), check tmux.PostPasteCheck, before func() error) error {
	if s, ok := r.raw.(interface {
		SendKeysAndEnterCheckedGuarded(string, func() (string, error), tmux.PostPasteCheck, func() error) error
	}); ok {
		return s.SendKeysAndEnterCheckedGuarded(keys, capture, check, before)
	}
	s, ok := r.raw.(interface {
		SendKeysAndEnterChecked(string, func() (string, error), tmux.PostPasteCheck) error
	})
	if !ok {
		return errors.New("target cannot type")
	}
	if err := before(); err != nil {
		return err
	}
	return s.SendKeysAndEnterChecked(keys, capture, func(pane string, captureErr error) (bool, error) {
		if ok, err := check(pane, captureErr); !ok {
			return false, err
		}
		if err := before(); err != nil {
			return false, err
		}
		return true, nil
	})
}

func (r rawTransport) SendEnterChecked(before func() error) error {
	if s, ok := r.raw.(interface{ SendEnterChecked(func() error) error }); ok {
		return s.SendEnterChecked(before)
	}
	s, ok := r.raw.(interface{ SendEnter() error })
	if !ok {
		return errors.New("target cannot press Enter")
	}
	if err := before(); err != nil {
		return err
	}
	return s.SendEnter()
}

func (r rawTransport) SendKeysChunkedChecked(content string, before func() error) error {
	if s, ok := r.raw.(interface {
		SendKeysChunkedChecked(string, func() error) error
	}); ok {
		return s.SendKeysChunkedChecked(content, before)
	}
	s, ok := r.raw.(interface{ SendKeysChunked(string) error })
	if !ok {
		return errors.New("target cannot type")
	}
	if err := before(); err != nil {
		return err
	}
	return s.SendKeysChunked(content)
}

func (r rawTransport) SendDraftChecked(content string, before func() error) error {
	if s, ok := r.raw.(interface {
		SendDraftChecked(string, func() error) error
	}); ok {
		return s.SendDraftChecked(content, before)
	}
	return r.SendKeysChunkedChecked(content, before)
}

func (r rawTransport) SendCtrlCChecked(before func() error) error {
	s, ok := r.raw.(interface{ SendCtrlC() error })
	if !ok {
		return errors.New("target cannot send Ctrl+C")
	}
	if err := before(); err != nil {
		return err
	}
	return s.SendCtrlC()
}
