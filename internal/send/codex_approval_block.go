package send

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// codexApprovalHeaders is the allowlist of request headers the web card
// shows: the first row Codex draws in an approval box, right under the
// box's history row. "Would you like to run the following command?" is the
// command approval box, seen in the real Codex 0.167 capture
// (testdata/codex-approval-0.167.ansi). "Would you like to make the
// following edits?" is the patch (edit) approval box; no capture of it is in
// this repo, the text is from Codex's approval overlay. Every other box that
// shares the numbered menu (send input to a running terminal, grant
// permissions, network access, ...) has another header and is answered in
// the terminal.
var codexApprovalHeaders = map[string]bool{
	"Would you like to run the following command?": true,
	"Would you like to make the following edits?":  true,
}

// codexApprovalToolRows gives, per listed header, the history row Codex
// draws right above that box for the pending tool call ("• Running touch
// /etc/menuprobe" in the real 0.167 capture; "• Ran ..." is a finished one).
// An agent reply that starts with "Running " draws the same way, so this is a
// cheap extra check, not the main guard: the command box's own rows and menu
// (codexCommandBoxRows, codexCommandMenu) are. The edits box has no known
// tool row and is never answerable on the web.
var codexApprovalToolRows = map[string]string{
	"Would you like to run the following command?": "• Running ",
}

// codexApprovalHeaderStarts are the openings of a Codex box header. Any row
// that starts with one, any case, is header-like even when its "?" is on a
// later row or cut off with "…".
var codexApprovalHeaderStarts = []string{"would you like to", "do you want to"}

// codexApprovalOtherBoxTitles are the titles of every other approval box in
// Codex's approval overlay, from openai/codex tag rust-v0.167.2,
// codex-rs/tui/src/bottom_pane/approval_overlay.rs (ApprovalOverlay
// build_options), plus the MCP fallback title Codex main uses instead. The
// full overlay list, with menus and how to regenerate it, is
// testdata/codex-overlays-0.167.2.txt. "{}" stands for a templated value.
// Matched, case ignored, against the joined text from the tool row to the
// menu, so a title Codex wraps over rows is still found.
//
// This list is tied to Codex 0.167.2. A newer Codex can add a box that draws
// the command menu under a new title, which only this list catches. To
// update it, regenerate the testdata file as its header describes, run
// TestCodexOverlayTitlesAreRefused, and add any title it reports here.
var codexApprovalOtherBoxTitles = []string{
	"Would you like to send input to the existing terminal?",
	"Would you like to send input to terminal {}?",
	"Do you want to approve network access to \"{}\"?",
	"Would you like to grant these permissions?",
	"Would you like to make the following edits?",
	"{} needs your approval.",
	"Codex cannot display this form from {}.",
}

var codexApprovalOtherBoxPatterns = func() []*regexp.Regexp {
	patterns := make([]*regexp.Regexp, 0, len(codexApprovalOtherBoxTitles))
	for _, title := range codexApprovalOtherBoxTitles {
		pieces := strings.Split(strings.ToLower(title), "{}")
		for i := range pieces {
			pieces[i] = regexp.QuoteMeta(pieces[i])
		}
		patterns = append(patterns, regexp.MustCompile(strings.Join(pieces, ".+?")))
	}
	return patterns
}()

// codexApprovalOtherBox reports whether text (lowercased, joined) holds the
// title of another Codex approval box.
func codexApprovalOtherBox(text string) bool {
	for _, pattern := range codexApprovalOtherBoxPatterns {
		if pattern.MatchString(text) {
			return true
		}
	}
	return false
}

// codexApprovalForeignRow matches a row that is never part of a whole command
// box between its title and its menu (openai/codex rust-v0.167.2,
// codex-rs/tui/src/bottom_pane):
//   - "[… {header_height} lines]", optionally followed by a hint and " view
//     all": the row list_selection_view.rs draws when it clips a box taller
//     than its space, so the rest of the request is not on screen,
//   - "Question {idx}/{total}" (request_user_input) and "Field {idx}/{total}"
//     (mcp_server_elicitation.rs): the progress rows of the agent's question
//     overlay and the MCP form, whose option labels the agent or server
//     chooses.
var codexApprovalForeignRow = regexp.MustCompile(`^(\[… [0-9]+ lines\]|(Question|Field) [0-9]+/[0-9]+)`)

// codexCommandBoxLabels are the rows the command box draws between its title
// and the command, each followed by a blank row (approval_overlay.rs
// build_header, rust-v0.167.2). The command starts at the "$ " row.
var codexCommandBoxLabels = []string{"thread: ", "environment: ", "reason: ", "permission rule: "}

// codexCommandMenuLabels are the options the command box can draw
// (approval_overlay.rs exec_options, rust-v0.167.2, without the network
// ones), each optionally followed by its shortcut hint, such as " (y)".
// The first is "Yes, proceed" and the last "No, and tell Codex ...".
var codexCommandMenuLabels = func() []*regexp.Regexp {
	hint := `( \([^()]*\))?$`
	var out []*regexp.Regexp
	for _, label := range []string{
		regexp.QuoteMeta("Yes, proceed"),
		regexp.QuoteMeta("Yes, and don't ask again for commands that start with `") + ".*`",
		regexp.QuoteMeta("Yes, and don't ask again for this command in this session"),
		regexp.QuoteMeta("Yes, and allow these permissions for this session"),
		regexp.QuoteMeta("No, continue without running it"),
		regexp.QuoteMeta("No, and tell Codex what to do differently"),
	} {
		out = append(out, regexp.MustCompile("^"+label+hint))
	}
	return out
}()

// codexCommandMenu reports whether options are the command box's own menu:
// every label is one the command box draws, the first is "Yes, proceed" and
// the last is "No, and tell Codex what to do differently". A box with another
// menu (MCP, network, permissions, edits, a future box) is refused whatever
// its header says.
func codexCommandMenu(options []codexApprovalOption) bool {
	if len(options) < 2 {
		return false
	}
	for _, option := range options {
		known := false
		for _, label := range codexCommandMenuLabels {
			known = known || label.MatchString(option.label)
		}
		if !known {
			return false
		}
	}
	return codexCommandMenuLabels[0].MatchString(options[0].label) &&
		codexCommandMenuLabels[len(codexCommandMenuLabels)-1].MatchString(options[len(options)-1].label)
}

// codexCommandBoxRows reports whether the paragraphs between the title and
// the menu are the command box's own: any of codexCommandBoxLabels, then a
// paragraph that starts with "$ ", after which everything down to the menu
// is the command. Any other paragraph before the command, or no command,
// means another box is mixed in.
func codexCommandBoxRows(paragraphs []string) bool {
	for _, paragraph := range paragraphs {
		if strings.HasPrefix(paragraph, "$ ") {
			return true
		}
		labelled := false
		for _, label := range codexCommandBoxLabels {
			labelled = labelled || strings.HasPrefix(paragraph, label)
		}
		if !labelled {
			return false
		}
	}
	return false
}

// codexApprovalRequest returns the request Codex draws above its menu
// (lines[menuStart] is the first menu row) and whether that is provably the
// whole request of one listed box. request runs from the header to the menu
// with the shared indent removed (the key the verify loop and the answered
// marker use), display runs from the history row above the header down to
// the menu, verbatim, for the card.
//
// The header must be Codex's own, the first row of its box, not a body line
// that copies it. Codex draws every row of the box above the menu indented,
// while its history rows ("• Running ...") start in column 0. So the request
// is shown only when:
//   - exactly one header-shaped line sits above the menu (a second one means
//     a command line copies the header),
//   - the first non-blank row above that header is the header's tool row
//     (codexApprovalToolRows, "• Running ..."), with only blank rows between
//     them: the header is the first row of the box under its own tool call.
//     A body line of another box has that box's header and body rows above
//     it, a request taller than the pane has only body rows above it, and an
//     agent reply ("• Sure.") is not a tool row, so all of these fail here,
//   - every non-blank line from the header to the menu is indented,
//   - the menu is the command box's own (codexCommandMenu) and the rows
//     between the title and the menu are the command box's own
//     (codexCommandBoxRows). These two tie the card to the box being
//     answered, whatever header another box has,
//   - no row between the title and the menu is Codex's clipped-box row or a
//     question or form progress row (codexApprovalForeignRow),
//   - as defence in depth: exactly one row from the tool row to the menu is
//     header-like (starts with codexApprovalHeaderStarts, any case), and the
//     text from the tool row to the menu, read as paragraphs (each run of
//     non-blank rows joined with single spaces), holds no other box's title
//     (codexApprovalOtherBoxTitles), wrapped or not.
func codexApprovalRequest(lines []string, menuStart int, options []codexApprovalOption) (request, display string, ok bool) {
	header := -1
	for i := 0; i < menuStart; i++ {
		if codexApprovalHeaders[strings.TrimSpace(lines[i])] {
			if header >= 0 {
				return "", "", false
			}
			header = i
		}
	}
	if header < 0 {
		return "", "", false
	}
	anchor := header - 1
	for anchor >= 0 && strings.TrimSpace(lines[anchor]) == "" {
		anchor--
	}
	toolRow, listed := codexApprovalToolRows[strings.TrimSpace(lines[header])]
	if anchor < 0 || !listed || !strings.HasPrefix(lines[anchor], toolRow) {
		return "", "", false
	}
	for _, line := range lines[header:menuStart] {
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, " ") {
			return "", "", false
		}
	}
	if !codexCommandMenu(options) || !codexCommandBoxRows(codexApprovalParagraphs(lines[header+1:menuStart])) {
		return "", "", false
	}
	for _, line := range lines[header+1 : menuStart] {
		if codexApprovalForeignRow.MatchString(strings.TrimSpace(line)) {
			return "", "", false
		}
	}
	headerLike := 0
	for _, line := range lines[anchor+1 : menuStart] {
		row := strings.ToLower(strings.TrimSpace(line))
		for _, start := range codexApprovalHeaderStarts {
			if strings.HasPrefix(row, start) {
				headerLike++
				break
			}
		}
	}
	if headerLike != 1 {
		return "", "", false
	}
	if codexApprovalOtherBox(strings.Join(codexApprovalParagraphs(lines[anchor+1:menuStart]), " ")) {
		return "", "", false
	}
	return dedent(lines[header:menuStart]), verbatim(lines[anchor:menuStart]), true
}

// codexApprovalParagraphs splits rows into paragraphs (runs of non-blank
// rows), each joined with single spaces and lowercased.
func codexApprovalParagraphs(rows []string) []string {
	var paragraphs, current []string
	flush := func() {
		if len(current) > 0 {
			paragraphs = append(paragraphs, strings.ToLower(strings.Join(strings.Fields(strings.Join(current, " ")), " ")))
			current = nil
		}
	}
	for _, row := range rows {
		if strings.TrimSpace(row) == "" {
			flush()
			continue
		}
		current = append(current, row)
	}
	flush()
	return paragraphs
}

// verbatim joins rows as drawn, dropping only trailing padding and the blank
// rows at both ends.
func verbatim(lines []string) string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, strings.TrimRight(line, " \t"))
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	for len(out) > 0 && out[0] == "" {
		out = out[1:]
	}
	return strings.Join(out, "\n")
}

// codexApprovalWaiting reports whether Codex shows an approval overlay the
// menu parser refused: its header line or a "› N." cursor row is on screen.
// Unlike codexApprovalOverlayVisible it ignores lone Yes or No rows, which a
// reply's numbered list can contain.
func codexApprovalWaiting(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		if codexApprovalHeaders[strings.TrimSpace(line)] {
			return true
		}
		if match := codexApprovalOptionPattern.FindStringSubmatch(line); match != nil && strings.TrimSpace(match[1]) != "" {
			return true
		}
	}
	return false
}

// codexApprovalChoiceLabel matches an option label as Codex draws it: the
// whole word Yes or No, then the end, a comma or a " (" shortcut hint ("Yes,
// proceed (y)", "No, and tell Codex ...", "No (esc)"). A list item such as
// "Notify the team" or "Yesterday's build" does not match.
var codexApprovalChoiceLabel = regexp.MustCompile(`^(?i)(yes|no)($|,| \()`)

// codexApprovalOverlayVisible reports whether any part of an approval overlay
// is on screen: a header line, a selected "› N." row, or a numbered Yes or No
// option row (codexApprovalChoiceLabel). An ordinary numbered list in the
// chat is not a menu row.
func codexApprovalOverlayVisible(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		if codexApprovalHeaders[strings.TrimSpace(line)] {
			return true
		}
		match := codexApprovalOptionPattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		if strings.TrimSpace(match[1]) != "" || codexApprovalChoiceLabel.MatchString(match[3]) {
			return true
		}
	}
	return false
}

func fingerprintHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// dedent drops trailing spaces, the blank lines at both ends and the indent
// every line shares, keeping a command's own indentation.
func dedent(lines []string) string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, strings.TrimRight(line, " \t"))
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	for len(out) > 0 && out[0] == "" {
		out = out[1:]
	}
	indent := -1
	for _, line := range out {
		if line == "" {
			continue
		}
		if n := len(line) - len(strings.TrimLeft(line, " ")); indent < 0 || n < indent {
			indent = n
		}
	}
	for i, line := range out {
		if len(line) >= indent && indent > 0 {
			out[i] = line[indent:]
		}
	}
	return strings.Join(out, "\n")
}

// codexLiveComposer reports whether Codex's live composer is on screen: the
// last column-0 "›" cell of the frame (as codexCells reads it) with nothing
// but indented rows after it, and at least one of them, its model/context
// footer. An old "› message" history row is followed by transcript rows
// ("• ...") or has no footer under it, so it does not count.
func codexLiveComposer(content string) bool {
	rows := strings.Split(tmux.CodexPlainComposer(content), "\n")
	last := -1
	for i := len(rows) - 1; i >= 0; i-- {
		if strings.HasPrefix(rows[i], codexPromptGlyph) {
			last = i
			break
		}
	}
	if last < 0 {
		return false
	}
	footer := false
	for _, row := range rows[last+1:] {
		if strings.TrimSpace(row) == "" {
			continue
		}
		if !startsIndented(row) {
			return false
		}
		footer = true
	}
	return footer
}
