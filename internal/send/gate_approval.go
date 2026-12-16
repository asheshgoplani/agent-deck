package send

import (
	"regexp"
	"strings"
)

// Approval, permission and trust panels (PR #3619 round 2).
//
// A tool's status detector answers "is the tool waiting for a person", and
// an approval panel is waiting too: Devin's tool approval ("↵ confirm · esc
// cancel"), OMP's "Allow tool:", a "(y/N)" question. Read as an allow-list,
// that let the gate type into the panel and press Enter on its highlighted
// option. ApprovalPanelAtInput is a positive detector for those panels. The
// gate asks it before every family's ready check, so a frame that shows one
// never gets a key, whatever the family's composer reader says.
//
// It looks only at the input surface: the rows below the bottom-most framed
// composer (a rule- or box-bounded region whose first row is a prompt glyph)
// when the pane draws one, otherwise the last approvalRows non-blank rows.
// Rows inside a framed composer are what was typed there, and rows above it
// are transcript; neither is read.

const approvalRows = 8

// approvalChrome is the key-hint chrome of selection panels: never part of
// a composer's footer. Matched lower case.
var approvalChrome = []string{
	"blocked:kind=",
	"↵ confirm",
	"confirm · esc cancel",
	"enter to confirm",
	"enter to select",
	"enter select",
	"esc cancel",
	"↑↓ select",
	"up/down navigate",
	"(esc or n)",
}

// approvalQuestions are the questions of approval and trust panels. Matched
// lower case.
var approvalQuestions = []string{
	"do you trust",
	"trust this folder",
	"trust the files",
	"trust this workspace",
	"trust the contents",
	"run this command?",
	"approve tool call",
	"allow this command",
	"allow execution",
	"do you want to proceed",
	"do you want to allow",
	"do you want to make this edit",
}

// yesNoCue is a "(y/n)", "[Y/n]", "(yes/no)" answer hint.
var yesNoCue = regexp.MustCompile(`(?i)[(\[]\s*y(?:es)?\s*/\s*n(?:o)?\s*[)\]]`)

// allowToolRow is OMP's tool approval header ("Allow tool: bash").
var allowToolRow = regexp.MustCompile(`^\s*Allow tool:\s`)

// highlightedRow is a selection's highlighted row: a cursor glyph, then the
// option's label, with no number (numbered menus are menuRowsAtBottom's).
var highlightedRow = regexp.MustCompile(`^(\s*)[❯›▶▸►→>●◉❭]\s*(\S.*)$`)

// ApprovalPanelAtInput reports an approval, permission or trust panel, or a
// yes/no question, at the input surface of content (ANSI stripped). It only
// ever refuses: false is no permission to type.
func ApprovalPanelAtInput(content string) bool {
	return approvalPanelInRows(trimmedLines(content), framedComposerEnd(trimmedLines(content)))
}

// approvalPanelInRows judges lines below index from (exclusive); from < 0
// means the last approvalRows non-blank rows.
func approvalPanelInRows(lines []string, from int) bool {
	start := from + 1
	if from < 0 {
		start = len(lines)
		for seen := 0; start > 0 && seen < approvalRows; {
			start--
			if strings.TrimSpace(lines[start]) != "" {
				seen++
			}
		}
	}
	if start >= len(lines) {
		return false
	}
	rows := lines[start:]
	for _, r := range rows {
		l := strings.ToLower(r)
		if allowToolRow.MatchString(r) || yesNoCue.MatchString(r) {
			return true
		}
		for _, c := range approvalChrome {
			if strings.Contains(l, c) {
				return true
			}
		}
		for _, q := range approvalQuestions {
			if strings.Contains(l, q) {
				return true
			}
		}
	}
	// An unnumbered selection: a question row right above a highlighted row
	// (no blank row between, which a composer always has or frames), with an
	// indented sibling option below it.
	for i := start; i < len(lines); i++ {
		m := highlightedRow.FindStringSubmatch(lines[i])
		if m == nil || i == 0 || i+1 >= len(lines) {
			continue
		}
		above := strings.TrimSpace(lines[i-1])
		if !strings.HasSuffix(above, "?") && !strings.HasSuffix(above, "?:") {
			continue
		}
		if IsComposerBorderLine(lines[i-1]) {
			continue
		}
		sib := lines[i+1]
		if strings.TrimSpace(sib) != "" && leadingWidth(sib) > len(m[1]) {
			return true
		}
	}
	return false
}

// framedComposerEnd returns the index of the bottom border of the
// bottom-most framed composer, or -1. A framed composer is a run of rows
// between two border rules (Claude, pi, Devin, Antigravity) or a box
// (Gemini, kimi) whose first row starts with a prompt glyph.
func framedComposerEnd(lines []string) int {
	floor := len(lines) - 14
	if floor < 0 {
		floor = 0
	}
	for b := len(lines) - 1; b > floor; b-- {
		if !composerFrameLine(lines[b]) {
			continue
		}
		top := -1
		for i := b - 1; i >= floor; i-- {
			if composerFrameLine(lines[i]) {
				top = i
				break
			}
		}
		if top < 0 || top+1 >= b {
			continue
		}
		first := strings.TrimSpace(strings.Trim(strings.TrimSpace(lines[top+1]), "│┃|"))
		if first == "" {
			continue
		}
		switch []rune(first)[0] {
		case '❯', '>', '›', '❭', '!':
			return b
		}
	}
	return -1
}

func composerFrameLine(l string) bool {
	t := strings.TrimSpace(l)
	return strings.HasPrefix(t, "─────") || strings.HasPrefix(t, "╭") || strings.HasPrefix(t, "╰") || strings.HasPrefix(t, "━━━━━")
}

func leadingWidth(s string) int {
	n := 0
	for _, r := range s {
		if r != ' ' && r != '\t' && r != '\u00a0' {
			break
		}
		n++
	}
	return n
}
