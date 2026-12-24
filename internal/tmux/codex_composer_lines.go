package tmux

import "strings"

// CodexPlainComposer blanks the two lines Codex draws above and below its
// composer when the terminal did not tell it the background colour (0.177.1),
// which is always so in a session nobody is attached to:
//
//	────────────────────────────
//	› Ask Codex to do anything
//	────────────────────────────
//	  model · ~/work
//
// With a known colour Codex shades the same rows and leaves both blank, so
// what reads the composer sees one layout. Rows keep their places and other
// rows their ANSI attributes. Only a pair counts: full lines of the same width
// from column 0, right above the last "›" row and right below its input rows.
func CodexPlainComposer(content string) string {
	rows := strings.Split(content, "\n")
	prompt, width := -1, 0
	for i := len(rows) - 1; i > 0; i-- {
		if strings.HasPrefix(StripANSI(rows[i]), codexPromptGlyph) {
			prompt, width = i, codexComposerLine(rows[i-1])
			break
		}
	}
	if width == 0 {
		return content
	}
	for i := prompt + 1; i < len(rows); i++ {
		if codexComposerLine(rows[i]) == width {
			rows[prompt-1], rows[i] = "", ""
			return strings.Join(rows, "\n")
		}
		// Input rows are indented by two columns; a blank one is part of the text.
		if row := StripANSI(rows[i]); strings.TrimSpace(row) != "" && !strings.HasPrefix(row, "  ") {
			break
		}
	}
	return content
}

// codexComposerLine is the width of a row that is nothing but a line, else 0.
func codexComposerLine(row string) int {
	row = strings.TrimRight(StripANSI(row), " \r")
	n := strings.Count(row, "─")
	if n < 4 || strings.Trim(row, "─") != "" {
		return 0
	}
	return n
}
