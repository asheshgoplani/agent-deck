package send

import "strings"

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
func CodexComposerDraft(raw string, strip func(string) string) (draft string, composerVisible bool) {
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

	first := NormalizePromptText(strings.TrimPrefix(rows[start], codexPromptGlyph))
	cell, footer := codexCellRows(rows, start)
	// Draft text keeps the reader's long-standing extent: every row but the
	// cell's last indented one.
	var cont []string
	if len(cell) > 0 {
		for _, j := range cell[:len(cell)-1] {
			cont = append(cont, rows[j])
		}
	}
	if first != "" {
		if first == codexDefaultPlaceholder && footer == 0 {
			return "", true
		}
		// The placeholder decision covers every input row of the cell, not
		// only the glyph row: a grey paste chip followed by typed rows is a
		// draft (issue #3649 review).
		if len(rawRows) == len(rows) {
			if body, ok := composerMarkerBody(rawRows[start]); ok {
				region := []string{body}
				for _, j := range cell[:footer] {
					region = append(region, rawRows[j])
				}
				if bodyIsPlaceholder(strings.Join(region, "\n")) {
					return "", true
				}
			}
		}
	}

	parts := append([]string{first}, cont...)
	return NormalizePromptText(strings.Join(parts, " ")), true
}

// codexCellRows returns the indices of the non-blank rows that continue the
// Codex composer cell whose glyph row is rows[start] (indented rows,
// bridging blank rows, the extent codexCells gives the cell), and footer:
// how many of them are input rather than Codex's model/hint footer. Codex
// 0.167 draws a one- or two-row footer after a blank row, so the rows after
// the cell's last blank gap are the footer, at most two of them; any more
// count as input. With no blank gap, the cell's last row is the footer, the
// reader's long-standing convention. rows must be ANSI-free.
func codexCellRows(rows []string, start int) (cell []int, footer int) {
	gap := -1
	for j := start + 1; j < len(rows); j++ {
		if startsIndented(rows[j]) && strings.TrimSpace(rows[j]) != "" {
			cell = append(cell, j)
			continue
		}
		if strings.TrimSpace(rows[j]) == "" {
			next := j + 1
			for next < len(rows) && strings.TrimSpace(rows[next]) == "" {
				next++
			}
			if next < len(rows) && startsIndented(rows[next]) {
				gap = len(cell)
				j = next - 1
				continue
			}
		}
		break
	}
	const maxFooterRows = 2
	switch {
	case len(cell) == 0:
		return cell, 0
	case gap < 0:
		return cell, len(cell) - 1
	default:
		return cell, max(gap, len(cell)-maxFooterRows)
	}
}
