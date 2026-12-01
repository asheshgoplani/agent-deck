package send

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

// codexApprovalHeaders are the first lines Codex draws for an approval
// request (Codex 0.167, testdata/codex-approval-0.167.ansi). A request with
// any other header is not shown, and is answered in the terminal.
var codexApprovalHeaders = map[string]bool{
	"Would you like to run the following command?": true,
	"Would you like to make the following edits?":  true,
}

// codexApprovalRequest returns the request text Codex draws above its menu,
// from the header line down to the menu (lines[menuStart] is the first menu
// row), and whether that is provably the whole request.
//
// The header must be Codex's own, not a command line that copies it. Codex
// draws every row of the overlay above the menu indented, while its history
// rows ("• Running ...", "› your message") start in column 0. So the request
// is shown only when:
//   - exactly one header-shaped line sits above the menu (a second one means
//     a command line copies the header),
//   - a Codex history row in column 0 sits above that header, which proves
//     the overlay, and so its real header, starts below the top of the
//     capture (a request taller than the pane fails here, header-shaped
//     command line or not),
//   - every non-blank line from the header to the menu is indented.
func codexApprovalRequest(lines []string, menuStart int) (string, bool) {
	header := -1
	for i := 0; i < menuStart; i++ {
		if codexApprovalHeaders[strings.TrimSpace(lines[i])] {
			if header >= 0 {
				return "", false
			}
			header = i
		}
	}
	if header < 0 {
		return "", false
	}
	anchored := false
	for _, line := range lines[:header] {
		anchored = anchored || strings.HasPrefix(line, "•") || strings.HasPrefix(line, codexPromptGlyph)
	}
	if !anchored {
		return "", false
	}
	for _, line := range lines[header:menuStart] {
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, " ") {
			return "", false
		}
	}
	return dedent(lines[header:menuStart]), true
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
