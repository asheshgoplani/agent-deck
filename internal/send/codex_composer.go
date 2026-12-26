package send

import (
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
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
func CodexComposerDraft(raw string, strip func(string) string) (draft string, composerVisible bool) {
	return codexComposer(raw, strip, false)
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
	raw = tmux.CodexPlainComposer(raw)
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
	if first != "" {
		if first == codexDefaultPlaceholder {
			return "", true
		}
		if start < len(rawRows) && len(rawRows) == len(rows) {
			if body, ok := composerMarkerBody(rawRows[start]); ok && bodyIsPlaceholder(body) {
				return "", true
			}
		}
	}

	// Continuation rows: indented rows, and blank rows inside a multi-line
	// draft, the same extent codexCells gives the composer cell.
	var cont []string
	stoppedAtBlank := false
	for j := start + 1; j < len(rows); j++ {
		if startsIndented(rows[j]) && strings.TrimSpace(rows[j]) != "" {
			cont = append(cont, rows[j])
			continue
		}
		if strings.TrimSpace(rows[j]) == "" {
			next := j + 1
			for next < len(rows) && strings.TrimSpace(rows[next]) == "" {
				next++
			}
			if next < len(rows) && startsIndented(rows[next]) {
				if inputOnly && codexFooterRows(rows[next:]) {
					// Codex 0.167: the footer follows a blank row and
					// ends the pane, so the input ends here.
					stoppedAtBlank = true
					break
				}
				j = next - 1
				continue
			}
		}
		break
	}
	// The last indented row of the cell is Codex's footer.
	if len(cont) > 0 && !stoppedAtBlank {
		cont = cont[:len(cont)-1]
	}

	parts := append([]string{first}, cont...)
	return NormalizePromptText(strings.Join(parts, " ")), true
}

// codexFooterRows reports rows that can be the footer Codex draws under its
// composer: up to three non-blank rows, all indented, ending the pane.
func codexFooterRows(rows []string) bool {
	n := 0
	for _, r := range rows {
		if strings.TrimSpace(r) == "" {
			continue
		}
		if !startsIndented(r) {
			return false
		}
		n++
	}
	return n > 0 && n <= 3
}
