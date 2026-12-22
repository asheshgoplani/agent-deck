package send

import (
	"regexp"
	"strings"
)

// Codex composer introspection for the composer-draft guard (issues #1409,
// #2536).
//
// Codex 0.15x and later draws its composer as the last column-0 "›" cell of
// the frame (see codexCells). Wrapped and multi-line input continues on rows
// indented two columns, and the model/context footer under the composer is
// indented the same way, so the cell's final row is the footer, never input.
//
// An empty composer shows a placeholder in the input row, rendered with the
// SGR dim attribute ("Ask Codex to do anything", or one of the rotating
// suggestions on a fresh session). As with Claude's autosuggestion, the dim
// attribute is the discriminator, so this reader needs the raw capture with
// ANSI intact (tmux capture-pane -e). Because Codex only draws the
// placeholder while the input is empty, a dim input row means "no draft".

// codexDefaultPlaceholder is the placeholder Codex shows in an empty composer
// once a session is under way. It is also recognized without the dim
// attribute so an ANSI-less capture of an idle pane never reads as a draft.
const codexDefaultPlaceholder = "Ask Codex to do anything"

// CodexComposerDraft returns the operator draft in a Codex composer and
// whether a Codex composer is visible at all. Same raw/strip contract as
// ComposerDraft: raw keeps ANSI attributes, strip (pass tmux.StripANSI)
// removes them for text extraction.
//
// The composer reads empty only when the mainline reader agrees (see
// composer_mainline.go): a Codex pane has no frame to bound its rows.
func CodexComposerDraft(raw string, strip func(string) string) (draft string, composerVisible bool) {
	d, v := codexComposer(raw, strip, false)
	md, mv := mainlineCodexComposerDraft(raw, strip)
	return combineDrafts(d, v, md, mv)
}

// CodexComposerInput is CodexComposerDraft without the footer: only the
// input rows. Codex 0.167 draws its model and warnings rows after a blank
// row under the input; older Codex draws one footer row right under it. A
// caller that matches the box against text it typed itself (conductor
// delivery's swallowed-Enter recovery) reads this, since the footer is
// never part of what was typed. The guard keeps CodexComposerDraft, which
// counts every row of the cell as operator text.
func CodexComposerInput(raw string, strip func(string) string) (input string, composerVisible bool) {
	return codexComposer(raw, strip, true)
}

func codexComposer(raw string, strip func(string) string, inputOnly bool) (string, bool) {
	strip = orIdentity(strip)
	rawRows := strings.Split(raw, "\n")
	rows := strings.Split(strip(raw), "\n")

	start := -1
	for i := len(rows) - 1; i >= 0; i-- {
		if strings.HasPrefix(rows[i], codexPromptGlyph) {
			start = i
			break
		}
	}
	if start < 0 {
		return "", false
	}
	if !inputOnly {
		// A layout Codex does not draw (see codexLayoutAmbiguous) is a
		// draft: its text is every visible row from the topmost prompt
		// row the input may start on, footer included.
		if top, amb := codexLayoutAmbiguous(rows, start); amb {
			return NormalizePromptText(strings.Join(rows[top:], " ")), true
		}
	}

	first := NormalizePromptText(strings.TrimPrefix(rows[start], codexPromptGlyph))
	var rawAligned []string
	if len(rawRows) == len(rows) {
		rawAligned = rawRows
	}
	cell, footer := codexCellRows(rows, rawAligned, start)
	if first != "" {
		if first == codexDefaultPlaceholder && footer == 0 && !rowHasCursor(rawAligned, start) {
			return "", true
		}
		// The placeholder decision covers every input row of the cell, not
		// only the glyph row, blank and cursor-only rows included: a grey
		// paste chip followed by typed rows is a draft (issue #3649 review).
		if rawAligned != nil {
			if body, ok := composerMarkerBody(rawRows[start]); ok {
				end := codexInputEnd(cell, footer, start)
				region := append([]string{body}, rawRows[start+1:end]...)
				if placeholderEitherWay(sgrCarry(rawRows, start), strings.Join(region, "\n")) {
					return "", true
				}
			}
		}
	}

	var cont []string
	if inputOnly {
		// Only the input rows, the boundary the placeholder decision uses.
		// With no recognizable footer the reader keeps its long-standing
		// convention that the cell's last row is the footer.
		in := cell[:footer]
		if footer == len(cell) && footer > 0 {
			in = cell[:footer-1]
		}
		for _, j := range in {
			cont = append(cont, rows[j])
		}
	} else {
		// Every row before the footer, the boundary the placeholder
		// decision uses: the guard counts all of it as operator text.
		for _, j := range cell[:footer] {
			cont = append(cont, rows[j])
		}
	}

	parts := append([]string{first}, cont...)
	return NormalizePromptText(strings.Join(parts, " ")), true
}

// codexCellRows returns the indices of the rows that continue the Codex
// composer cell whose glyph row is rows[start] (indented non-blank rows,
// bridging blank rows, the extent codexCells gives the cell; with raw, the
// ANSI-bearing rows aligned with rows, a row holding only the inverse
// cursor counts as non-blank), and footer: how many of them are input
// rather than Codex's model/hint footer, for the placeholder decision. Rows
// are excluded as footer only on positive evidence: the cell's last row
// when it is a model or hint row and holds no cursor, or, Codex 0.167's layout,
// the whole group after the cell's last blank row when it is at most
// maxCodexFooterRows rows: a model/context line (codexModelLine) followed
// only by hint rows (codexHintRow). Anything else counts as input, so an
// unrecognized row can only make a placeholder read as a draft. rows must
// be ANSI-free.
func codexCellRows(rows, raw []string, start int) (cell []int, footer int) {
	blank := func(j int) bool {
		return strings.TrimSpace(rows[j]) == "" && !rowHasCursor(raw, j)
	}
	lastGap := -1
	for j := start + 1; j < len(rows); j++ {
		if startsIndented(rows[j]) && !blank(j) {
			cell = append(cell, j)
			continue
		}
		// A row the terminal wrapped onto starts at column 0, right
		// under the row it continues (issue #3649 review). A new prompt
		// glyph or a rule is not one.
		if !blank(j) && !blank(j-1) && !atColumnZero(rows[j]) && !IsComposerBorderLine(rows[j]) {
			cell = append(cell, j)
			continue
		}
		if blank(j) {
			next := j + 1
			for next < len(rows) && blank(next) {
				next++
			}
			if next < len(rows) && startsIndented(rows[next]) {
				lastGap = len(cell)
				j = next - 1
				continue
			}
		}
		break
	}
	// A row holding the cursor is input, whatever its text says.
	model := func(j int) bool { return !rowHasCursor(raw, j) && codexModelLine(rows[j]) }
	hint := func(j int) bool { return !rowHasCursor(raw, j) && codexHintRow(rows[j]) }
	n := len(cell)
	if n == 0 || !(model(cell[n-1]) || hint(cell[n-1])) {
		return cell, n
	}
	if lastGap >= 0 && n-lastGap <= maxCodexFooterRows && model(cell[lastGap]) {
		group := true
		for _, j := range cell[lastGap+1:] {
			group = group && hint(j)
		}
		if group {
			return cell, lastGap
		}
	}
	return cell, n - 1
}

// codexLayoutAmbiguous reports a Codex composer whose rows cannot be told
// apart reliably, so the guard reads it as a draft (issue #3649 review).
// Codex indents every row it draws under the prompt (continuation rows,
// footer), so a non-blank row at column 0 under the prompt row is a
// terminal wrap of typed text or something else Codex did not draw. And a
// prompt row directly under another column-0 run that starts with the
// glyph may itself be a wrap of input typed above it. top is the row the
// input may start on.
func codexLayoutAmbiguous(rows []string, start int) (top int, ambiguous bool) {
	top = start
	for k := start - 1; k >= 0; k-- {
		row := rows[k]
		if strings.TrimSpace(row) == "" || strings.HasPrefix(row, " ") {
			break
		}
		if strings.HasPrefix(row, codexPromptGlyph) {
			top, ambiguous = k, true
		}
	}
	for _, row := range rows[start+1:] {
		if strings.TrimSpace(row) != "" && !strings.HasPrefix(row, " ") {
			ambiguous = true
		}
	}
	return top, ambiguous
}

// codexInputEnd is the row index (exclusive) where the input rows of a
// Codex cell end: the first footer row, or just past the cell's last row.
func codexInputEnd(cell []int, footer, start int) int {
	switch {
	case footer < len(cell):
		return cell[footer]
	case len(cell) > 0:
		return cell[len(cell)-1] + 1
	}
	return start + 1
}

// rowHasCursor reports whether raw row j paints an inverse cell (the
// cursor), which a stripped row shows as blank. False without raw rows.
func rowHasCursor(raw []string, j int) bool {
	if j < 0 || j >= len(raw) {
		return false
	}
	cells, ok := composerCells(raw[j])
	if !ok {
		return true
	}
	for _, c := range cells {
		if c.st.inverse {
			return true
		}
	}
	return false
}

// maxCodexFooterRows is the most rows Codex draws in its footer (model,
// hints, warnings).
const maxCodexFooterRows = 3

// codexModelLine reports Codex's model/context footer line, e.g.
// "gpt-6-sol · ~/proj · Context 70% left" or "GPT-6.1 Terra low Fast ·
// ~/work/proj": it starts with a model id (a word holding a hyphen or a
// digit), up to four more words, then "·", and carries a field only the
// footer has: a known model family, a working directory or a context
// figure. Ordinary sentences such as "review · ~/work/changes" or
// "Follow-up · compare the attached files" are not one.
func codexModelLine(row string) bool {
	if holdsAttachmentMarker(strings.Join(strings.Fields(row), "")) {
		return false
	}
	return codexModelRe.MatchString(row) &&
		(codexModelFamilyRe.MatchString(row) || codexFooterFieldRe.MatchString(row))
}

var (
	codexModelRe       = regexp.MustCompile(`^\s*[A-Za-z][\w.]*[-\d][\w.\-]*(\s+[\w.\-%]+){0,4}\s+·`)
	codexModelFamilyRe = regexp.MustCompile(`(?i)^\s*(gpt|o\d|codex|claude|gemini)[-\d.]`)
	codexFooterFieldRe = regexp.MustCompile(`(?i)·\s*[~/]\S*\s*(·|$)|\bcontext \d+% left\b`)
)

// codexHintRow reports Codex 0.167's hint footer row, made only of its key
// hints and warnings counter ("← for agents · ? for shortcuts", "⚠ 3
// warnings · f2 to view", cut short at narrow widths). A sentence that
// merely contains "for agents" or "3 warnings" is not one.
func codexHintRow(row string) bool {
	return codexHintAnchorRe.MatchString(row) &&
		strings.TrimSpace(codexHintTokenRe.ReplaceAllString(row, "")) == ""
}

var (
	codexHintAnchorRe = regexp.MustCompile(`←\s*for\s+agents|\?\s*for\s+shortcuts|⚠\s*\d`)
	codexHintTokenRe  = regexp.MustCompile(`←\s*for\s+agents|\?\s*for\s+shortcuts|⚠\s*\d+(\s*w[a-z]*)?|f2(\s+to(\s+v[a-z]*)?)?|·`)
)
