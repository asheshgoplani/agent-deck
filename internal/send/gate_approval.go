package send

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Approval, permission and trust panels (PR #3619 rounds 2 and 3).
//
// A tool's status detector answers "is the tool waiting for a person", and
// an approval panel is waiting too. Read as an allow-list, that let the gate
// type into the panel and press Enter on its highlighted option. The gate
// asks approvalPanel before every family's ready check, so a frame that
// shows one never gets a key, whatever the family's composer reader says.
//
// Two rules keep it from refusing ready panes (round 3):
//
//   - It reads only the live input surface of the tool (inputRegion): the
//     bottom-most framed composer and what is below it, Codex's last "›"
//     cell, the row a tool's prompt pattern anchors, the shell's prompt row.
//     Transcript rows above that surface are never read. Only a tool whose
//     surface cannot be delimited (a custom tool without prompt_patterns)
//     falls back to the last approvalRows rows.
//   - It decides by the panel's structure, not its wording: a highlighted
//     option row with a sibling option under it, two or more numbered
//     option rows, bracketed answer keys ("[y] yes  [n] no"), a selection's
//     key-hint footer as the bottom row, a yes/no question as the bottom
//     row, and OMP's captured "Allow tool:" header. Rows that hold the text
//     this operation typed are not read either: they are our text, not the
//     tool's.

const approvalRows = 8

// approvalChrome is the key-hint footer of selection panels: never part of
// a composer's footer. Matched lower case, and only on the bottom rows of
// the input surface.
var approvalChrome = []string{
	"blocked:kind=",
	"↵ confirm",
	"confirm · esc cancel",
	"enter to confirm",
	"enter to select",
	"enter select",
	"esc cancel",
	"↑↓ select",
	"↑/↓ select",
	"↑↓ navigate",
	"up/down navigate",
	"up/down select",
	"enter confirm",
	"(esc or n)",
}

// yesNoCue is a "(y/n)", "[Y/n]", "(yes/no)" answer hint.
var yesNoCue = regexp.MustCompile(`(?i)[(\[]\s*y(?:es)?\s*/\s*n(?:o)?\s*[)\]]`)

// allowToolRow is OMP's tool approval header ("Allow tool: bash"), captured
// from omp 17.3.8 (patterns.go).
var allowToolRow = regexp.MustCompile(`^\s*Allow tool:\s`)

// highlightedRow is a selection's highlighted row: a cursor glyph, then the
// option's label.
var highlightedRow = regexp.MustCompile(`^(\s*)([❯›▶▸►→>●◉❭➜])\s*(\S.*)$`)

// bracketKey is one bracketed answer key: "[y] yes", "[a] allow once".
var bracketKey = regexp.MustCompile(`\[[[:alnum:]]\]\s*[[:alpha:]]`)

// ApprovalPanelAtInput reports an approval, permission or trust panel at the
// input surface of content (ANSI stripped), for a pane whose tool is not
// known: the surface is the bottom-most framed composer when there is one,
// else the last approvalRows rows. It only ever refuses.
func ApprovalPanelAtInput(content string) bool {
	_, found := approvalPanel("", trimmedLines(content), nil, "")
	return found
}

// approvalPanel judges the input surface of tool's pane (lines are
// trimmedLines of the ANSI-stripped capture). typed is the text this
// operation has already typed, "" before the first batch. It returns why
// the surface is a panel.
func approvalPanel(tool string, lines []string, patterns *tmux.ResolvedPatterns, typed string) (string, bool) {
	start, delimited := inputRegion(tool, lines, patterns)
	if start < 0 || start >= len(lines) {
		return "", false
	}
	return panelInRows(lines[start:], typed, delimited)
}

// inputRegion is where tool's live input surface starts in lines, and
// whether that start is the tool's own delimiter (false: the last
// approvalRows rows, for a tool whose surface is unknown).
func inputRegion(tool string, lines []string, patterns *tmux.ResolvedPatterns) (int, bool) {
	if len(nonBlank(lines)) == 0 {
		return -1, false
	}
	switch {
	case tool == GateShell:
		return len(lines) - 1, true
	case tool == GateCodex:
		if i := lastRowWithPrefix(lines, codexPromptGlyph, false, len(lines)); i >= 0 {
			return i, true
		}
	case tool == "cursor":
		if i := lastRowWithPrefix(lines, codexPromptGlyph, true, 12); i >= 0 {
			return i, true
		}
	case tool == "deepseek":
		return len(lines) - 1, true
	case tool == "omp":
		if i := ompEditorTop(lines); i >= 0 {
			return i, true
		}
	case tool == GateCustom || patternGateTool(tool):
		resolved := patterns
		if resolved == nil && tool != GateCustom {
			resolved = defaultPatterns(tool)
		}
		if idx, _, ok := patternRowAtBottom(resolved, strings.Join(lines, "\n")); ok {
			if top, bottom := bottomFrame(lines); top >= 0 && top < idx && bottom >= idx-3 {
				return top, true
			}
			return idx, true
		}
	}
	if top, bottom := bottomFrame(lines); top >= 0 && len(nonBlank(lines[bottom+1:])) <= 6 {
		return top, true
	}
	start := len(lines)
	for seen := 0; start > 0 && seen < approvalRows; {
		start--
		if strings.TrimSpace(lines[start]) != "" {
			seen++
		}
	}
	return start, false
}

// lastRowWithPrefix is the last row (of the last within rows) that starts
// with prefix, at column 0 or, with indented, after spaces.
func lastRowWithPrefix(lines []string, prefix string, indented bool, within int) int {
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-within; i-- {
		l := lines[i]
		if indented {
			l = strings.TrimLeft(l, " ")
		}
		if strings.HasPrefix(l, prefix) {
			return i
		}
	}
	return -1
}

// bottomFrame is the bottom-most frame (two border rules, or a box) among
// the last 16 rows: its top and bottom row indices, or -1, -1.
func bottomFrame(lines []string) (top, bottom int) {
	floor := len(lines) - 16
	if floor < 0 {
		floor = 0
	}
	for b := len(lines) - 1; b > floor; b-- {
		if !composerFrameLine(lines[b]) {
			continue
		}
		for i := b - 1; i >= floor; i-- {
			if composerFrameLine(lines[i]) {
				if i+1 < b {
					return i, b
				}
				break
			}
		}
	}
	return -1, -1
}

// panelInRows judges the rows of an input surface. delimited is false when
// the rows are only the last rows of a pane whose surface is unknown: then
// an option list counts only at the bottom of them.
func panelInRows(rows []string, typed string, delimited bool) (string, bool) {
	want := squash(tmux.MessageText(typed))
	ours := typedRows(rows, want)
	cand := make([]int, 0, len(rows)) // non-blank rows that are not our text
	for i, r := range rows {
		if strings.TrimSpace(r) == "" || ours[i] {
			continue
		}
		cand = append(cand, i)
	}
	if len(cand) == 0 {
		return "", false
	}
	last := cand[len(cand)-1]
	nearBottom := func(i int) bool {
		if delimited {
			return true
		}
		after := 0
		for _, c := range cand {
			if c > i {
				after++
			}
		}
		return after <= 2
	}
	keys := 0
	for _, i := range cand {
		r := rows[i]
		if allowToolRow.MatchString(r) {
			return "a tool approval header (Allow tool:)", true
		}
		keys += len(bracketKey.FindAllString(r, -1))
	}
	if keys >= 2 {
		return "bracketed answer keys", true
	}
	// Numbered options: two or more consecutive option rows, or one
	// highlighted among them (menuRowsAtBottom's shape).
	for k := 0; k < len(cand); {
		j, selected := k, false
		for j < len(cand) && optionRow.MatchString(rows[cand[j]]) && (j == k || cand[j] == cand[j-1]+1) {
			if selectedOptionRow.MatchString(rows[cand[j]]) {
				selected = true
			}
			j++
		}
		if j-k >= 2 && (selected || nearBottom(cand[j-1])) {
			return "a numbered option list", true
		}
		if j > k {
			k = j
		} else {
			k++
		}
	}
	// An unnumbered selection: a highlighted row with a sibling option right
	// under it, indented past the cursor glyph.
	for idx, i := range cand {
		r := stripBox(rows[i])
		m := highlightedRow.FindStringSubmatch(r)
		if m == nil || utf8.RuneCountInString(m[3]) > 80 || idx+1 >= len(cand) || cand[idx+1] != i+1 {
			continue
		}
		sib := stripBox(rows[i+1])
		if optionLabel(sib) && leadingWidth(sib) > utf8.RuneCountInString(m[1]) && nearBottom(i+1) {
			return "a highlighted option with a sibling option", true
		}
	}
	for _, i := range cand {
		if i != last && (len(cand) < 2 || i != cand[len(cand)-2]) {
			continue
		}
		l := strings.ToLower(rows[i])
		for _, c := range approvalChrome {
			if strings.Contains(l, c) {
				return "a selection's key hints", true
			}
		}
	}
	if last == len(rows)-1 && yesNoCue.MatchString(rows[last]) {
		return "a yes/no question on the input row", true
	}
	return "", false
}

// optionLabel: a row that can be a sibling option: short, one label, not a
// rule, not a footer of separated fields.
func optionLabel(row string) bool {
	t := strings.TrimSpace(row)
	if t == "" || utf8.RuneCountInString(t) > 48 || IsComposerBorderLine(row) || composerFrameLine(row) {
		return false
	}
	return !strings.Contains(t, "·") && !strings.Contains(t, "   ") && !strings.Contains(t, "│")
}

// typedRows marks the rows of lines that hold this operation's text (want
// is it squashed, "" for nothing typed yet). Typed text is drawn as one
// block of consecutive rows (wrapped, or one row per line); a block is ours
// only when its rows, joined, are a run of want at least as long as want or
// minTypedBlock runes. A row may start with the prompt the text follows
// ("› ", "copilot> "). Short option rows that happen to be words of the
// message ("Yes", "No") never make such a block on their own.
func typedRows(lines []string, want string) []bool {
	ours := make([]bool, len(lines))
	if want == "" {
		return ours
	}
	need := utf8.RuneCountInString(want)
	if need > minTypedBlock {
		need = minTypedBlock
	}
	for i := 0; i < len(lines); {
		var joined strings.Builder
		j := i
		for ; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) == "" {
				continue
			}
			piece, ok := typedPiece(lines[j], want, j == i)
			if !ok {
				break
			}
			joined.WriteString(piece)
		}
		if j > i && strings.Contains(want, joined.String()) && utf8.RuneCountInString(joined.String()) >= need {
			for k := i; k < j; k++ {
				ours[k] = strings.TrimSpace(lines[k]) != ""
			}
		}
		if j == i {
			j++
		}
		i = j
	}
	return ours
}

// minTypedBlock is how much of a long message a block of rows must show to
// be ours.
const minTypedBlock = 24

// typedPiece is the part of row that can be this operation's text: the row
// without its frame, without a leading prompt glyph, or (on the first row of
// a block) after a prompt.
func typedPiece(row, want string, first bool) (string, bool) {
	s := squash(stripBox(row))
	if s == "" {
		return "", false
	}
	if strings.Contains(want, s) {
		return s, true
	}
	if t := strings.TrimLeft(s, "❯›▶▸►→>●◉❭➜$#%λ»:╰─"); t != "" && t != s && strings.Contains(want, t) {
		return t, true
	}
	if first {
		for k := range s {
			if k > 0 && utf8.RuneCountInString(s[k:]) >= minTypedLine && strings.HasPrefix(want, s[k:]) {
				return s[k:], true
			}
		}
	}
	return "", false
}

// minTypedLine is the shortest start of the typed text that marks a row as
// ours when the row also holds a prompt before it.
const minTypedLine = 6

// stripBox drops a box's side borders from a row.
func stripBox(row string) string {
	t := strings.TrimRight(row, " \t ")
	lead := len(t) - len(strings.TrimLeft(t, " "))
	body := strings.TrimLeft(t, " ")
	if strings.HasPrefix(body, "│") || strings.HasPrefix(body, "┃") {
		body = strings.TrimPrefix(strings.TrimPrefix(body, "│"), "┃")
		// The right border, and a scrollbar drawn just inside it.
		body = strings.TrimRight(body, " │┃█▐▌")
		return strings.Repeat(" ", lead) + body
	}
	return t
}

func composerFrameLine(l string) bool {
	t := strings.TrimSpace(l)
	return strings.HasPrefix(t, "─────") || strings.HasPrefix(t, "╭") || strings.HasPrefix(t, "╰") || strings.HasPrefix(t, "┌") || strings.HasPrefix(t, "└") || strings.HasPrefix(t, "━━━━━")
}

func leadingWidth(s string) int {
	n := 0
	for _, r := range s {
		if r != ' ' && r != '\t' && r != ' ' {
			break
		}
		n++
	}
	return n
}

// defaultPatterns is tool's built-in prompt patterns, compiled once.
func defaultPatterns(tool string) *tmux.ResolvedPatterns {
	gatePatternsMu.Lock()
	defer gatePatternsMu.Unlock()
	resolved, ok := gatePatterns[tool]
	if !ok {
		resolved, _ = tmux.CompilePatterns(tmux.DefaultRawPatterns(tool))
		gatePatterns[tool] = resolved
	}
	return resolved
}
