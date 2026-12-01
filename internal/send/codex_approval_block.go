package send

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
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

// codexApprovalToolRows gives, per listed header, the tool row Codex draws
// right above that box: the history row of the pending tool call ("• Running
// touch /etc/menuprobe" in the real 0.167 capture). Only "• Running " is in
// this repo's captures and fixtures for a pending call ("• Ran ..." is a
// finished one). The edits box has no known tool row, so it is never
// answerable on the web until a capture shows one.
var codexApprovalToolRows = map[string]string{
	"Would you like to run the following command?": "• Running ",
}

// codexApprovalHeaderStarts are the openings of a Codex box header. A
// paragraph that starts with one, any case, is header-like even when its "?"
// is on a later row or cut off with "…".
var codexApprovalHeaderStarts = []string{"would you like to", "do you want to"}

// codexApprovalOtherBoxes are the other approval boxes Codex draws with the
// same numbered menu, as the maintainer found them in the Codex binary (#3386
// review 6124510933). Their exact header wording is not in this repo, so a
// row is matched by these phrases, case ignored, header-shaped or not.
var codexApprovalOtherBoxes = []string{
	"send input to the existing terminal",
	"send input to terminal",
	"grant these permissions",
	"approve network access",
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
//   - between the tool row and the menu, read as paragraphs (each run of
//     non-blank rows joined with single spaces, so a header Codex wraps over
//     two rows reads as one), exactly one paragraph is header-like (starts
//     with codexApprovalHeaderStarts, any case, "?" anywhere or cut off with
//     "…"), and the joined text names no other box (codexApprovalOtherBoxes).
//     A header of another box, wrapped, cut with "…" or in a wording not
//     known here, is a second header-like paragraph.
func codexApprovalRequest(lines []string, menuStart int) (request, display string, ok bool) {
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
	paragraphs := codexApprovalParagraphs(lines[anchor+1 : menuStart])
	headerLike := 0
	for _, paragraph := range paragraphs {
		for _, start := range codexApprovalHeaderStarts {
			if strings.HasPrefix(paragraph, start) {
				headerLike++
				break
			}
		}
	}
	if headerLike != 1 {
		return "", "", false
	}
	joined := strings.Join(paragraphs, " ")
	for _, phrase := range codexApprovalOtherBoxes {
		if strings.Contains(joined, phrase) {
			return "", "", false
		}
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
	rows := strings.Split(content, "\n")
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
