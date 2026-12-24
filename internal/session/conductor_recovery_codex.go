package session

import (
	"regexp"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

const codexComposerGlyph = "›"

// conductorRecoveryReader reads the composer of the conductor's tool.
func conductorRecoveryReader(tool string) send.ComposerDraftReader {
	if IsCodexCompatible(tool) {
		return send.CodexComposerInput
	}
	return send.ComposerDraft
}

// codexComposerIsBody reports whether Codex's composer holds exactly message
// and nothing else, ignoring whitespace since the pane wraps it. raw is the
// capture with its colours. A frame that leaves a doubt counts as no.
//
// Codex marks the input rows in one of three ways: a line above and below
// them, a background colour, or only blank rows around them. The first two say
// where the input ends, so no footer row is ever counted. In the third, what
// follows the input has to look like the footer.
func codexComposerIsBody(raw, message string) bool {
	rawRows := strings.Split(strings.TrimRight(raw, " \t\r\n"), "\n")
	rows := make([]string, len(rawRows))
	prompt := -1
	for i, r := range rawRows {
		rows[i] = tmux.StripANSI(r)
		if strings.HasPrefix(rows[i], codexComposerGlyph) {
			prompt = i
		}
	}
	if prompt < 0 {
		return false
	}
	compact := func(s string) string { return strings.Join(strings.Fields(s), "") }
	want := compact(message)
	holds := func(input []string) bool {
		for _, r := range input[1:] {
			// Codex indents every row it wraps; a shell with a "›" prompt
			// does not.
			if strings.TrimSpace(r) != "" && !strings.HasPrefix(r, "  ") {
				return false
			}
		}
		return compact(strings.TrimPrefix(strings.Join(input, "\n"), codexComposerGlyph)) == want
	}
	// CodexPlainComposer blanks the two lines and nothing else.
	plain := strings.Split(tmux.CodexPlainComposer(strings.Join(rawRows, "\n")), "\n")
	for i := prompt + 1; i < len(rows); i++ {
		if plain[i] != rawRows[i] {
			return holds(rows[prompt:i])
		}
	}
	if end := codexShadedEnd(rawRows, prompt); end > prompt {
		// A sent message in the transcript is shaded too, but it has more
		// than a footer under it.
		return codexOneBlock(rows[end:]) && holds(rows[prompt:end])
	}
	end := prompt
	for end < len(rows) && strings.TrimSpace(rows[end]) != "" {
		end++
	}
	if end < len(rows) {
		return codexIsFooter(rawRows[end:], rows[end:]) && holds(rows[prompt:end])
	}
	// Older Codex draws its one footer row right under the input.
	return holds(rows[prompt:]) || end-1 > prompt && codexIsFooter(rawRows[end-1:], rows[end-1:]) && holds(rows[prompt:end-1])
}

// codexColoredStart matches a row whose text starts in a foreground colour.
var codexColoredStart = regexp.MustCompile(`^(?:\s|\x1b\[[0-9;:]*m)*\x1b\[(?:3[0-8]|9[0-7])(?:[;:][0-9;:]*)?m\s*[^\s\x1b]`)

var codexContextLeft = regexp.MustCompile(`^[0-9]+% context left$`)

// codexIsFooter reports whether rows (rawRows with their colours) are Codex's
// footer and hold nothing after it, however far it wraps. Its first row lists
// "model · folder", or starts in a colour of its own, which typed text never
// does. With an empty status line the footer is only "100% context left".
func codexIsFooter(rawRows, rows []string) bool {
	for i, r := range rows {
		if strings.TrimSpace(r) != "" {
			return codexOneBlock(rows[i:]) &&
				(strings.Contains(r, " · ") || codexColoredStart.MatchString(rawRows[i]) ||
					i == len(rows)-1 && codexContextLeft.MatchString(strings.TrimSpace(r)))
		}
	}
	return false
}

// codexOneBlock reports whether rows are blank or one run of indented rows at
// the end.
func codexOneBlock(rows []string) bool {
	started := false
	for _, r := range rows {
		blank := strings.TrimSpace(r) == ""
		if blank && started || !blank && !strings.HasPrefix(r, "  ") {
			return false
		}
		started = started || !blank
	}
	return true
}

var sgrSequence = regexp.MustCompile(`\x1b\[([0-9;:]*)m`)

// codexShadedEnd returns the first row after prompt whose first cell has
// another background than the prompt row's, or prompt if that row has none.
// tmux carries colours over from row to row.
func codexShadedEnd(rawRows []string, prompt int) int {
	background, box := "", ""
	for i, row := range rawRows {
		first := background
		pos, leading := 0, true
		for _, m := range sgrSequence.FindAllStringSubmatchIndex(row, -1) {
			leading = leading && m[0] == pos
			pos = m[1]
			background = sgrBackground(row[m[2]:m[3]], background)
			if leading {
				first = background
			}
		}
		if i == prompt {
			box = first
		}
		if i >= prompt && (box == "" || first != box) {
			return i
		}
	}
	return len(rawRows)
}

// sgrBackground applies one SGR parameter list to the background colour ("" is
// the default one).
func sgrBackground(params, background string) string {
	parts := strings.Split(params, ";")
	for i := 0; i < len(parts); i++ {
		p := parts[i]
		switch {
		case strings.Trim(p, "0") == "" || p == "49":
			background = ""
		case p == "38" || p == "48" || p == "58":
			n := 5 // 2;r;g;b
			if i+1 < len(parts) && parts[i+1] == "5" {
				n = 3
			}
			n = min(n, len(parts)-i)
			if p == "48" {
				background = strings.Join(parts[i:i+n], ";")
			}
			i += n - 1
		case strings.HasPrefix(p, "48:"),
			len(p) == 2 && p[0] == '4' && p[1] <= '7',
			len(p) == 3 && strings.HasPrefix(p, "10") && p[2] <= '7':
			background = p
		}
	}
	return background
}
