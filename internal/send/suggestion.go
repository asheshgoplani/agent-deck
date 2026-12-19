package send

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/mattn/go-runewidth"
)

// Claude Code renders a prompt suggestion (a predicted next user message,
// shown in an EMPTY composer) or its older shell-style autosuggestion as
// placeholder text in the SGR dim/faint attribute:
//
//	❯ <ESC>[2mrun the tests again<ESC>[0m
//
// A real operator draft carries no dim attribute:
//
//	❯ run the tests again
//
// That attribute is the ONLY thing distinguishing the two — the glyphs are
// identical once ANSI is stripped. The composer-draft guard (issue #1409)
// used to introspect stripped content only, so it classified an
// autosuggestion as an operator draft, saved it, cleared the composer, and
// then TYPED THE SUGGESTION BACK as real committable text. The next Enter
// from any source (a later send, a control-plane keystroke, the operator)
// then submitted a prompt nobody authored.
//
// Claude Code 2.1.295 paints the placeholder with the cursor ON its first
// character (its placeholder renderer: inverse(text[0]) + dim(text[1:])), so
// the first visible cell is inverse, not dim:
//
//	❯ <ESC>[7mR<ESC>[0;2mun the tests again<ESC>[0m     focused terminal
//	❯ R<ESC>[2mun the tests again<ESC>[0m               native cursor mode
//	❯ <ESC>[2mRun the tests again<ESC>[0m               unfocused terminal
//
// (bytes as tmux capture-pane -e re-encodes them). A first-cell-only check
// read the first two as typed text: the guard refused every automated send
// to an idle session showing a suggestion, and the attribution gate lost the
// one signal telling it the composer is really empty.
//
// Suggestions have accept-key semantics: Tab or Right arrow on the empty
// composer copies the suggestion into the input and the next Enter submits
// it; typing replaces it. They must never be treated as content to preserve,
// and automation must never press a bare Enter (or an accept key) while one
// is shown (see EnterAttribution.NudgeEnter). The helpers below read the
// attributes off the RAW pane capture (tmux capture-pane -e, which
// CapturePaneFresh already requests) before it is stripped.

// composerMarkers are the prompt glyphs Claude renders at the composer.
var composerMarkers = []string{"❯", "›"}

// composerMarkerBody returns the remainder of line following the composer
// marker, and whether a marker was present. The EARLIEST glyph on the line
// is the prompt; a later "❯" or "›" is text on the prompt row.
func composerMarkerBody(line string) (string, bool) {
	best, size := -1, 0
	for _, marker := range composerMarkers {
		if idx := strings.Index(line, marker); idx >= 0 && (best < 0 || idx < best) {
			best, size = idx, len(marker)
		}
	}
	if best < 0 {
		return "", false
	}
	// Keep the rendering state set before the glyph: a colour that starts
	// before the prompt still paints the first input cell (issue #3649
	// review). Replaying the prefix's SGR sequences reproduces it.
	return sgrSequences(line[:best]) + line[best+size:], true
}

// sgrCarry is the SGR state the terminal is in at the start of lines[i]:
// every SGR sequence of the rows above it, in order. tmux capture-pane -e
// does not repeat the state at a row start, so a colour set on an earlier
// row (a full-width rule) still paints the row (issue #3649 review).
func sgrCarry(lines []string, i int) string {
	return sgrSequences(strings.Join(lines[:i], "\n"))
}

// glyphOnBackground reports whether the prompt glyph of row (rendered with
// the carried state carry) is painted on a background colour, the way
// Claude draws a submitted message in its transcript. A highlighted span
// elsewhere on the row does not count.
func glyphOnBackground(carry, row string) bool {
	cells, ok := composerCells(carry + row)
	if !ok {
		return false
	}
	for _, c := range cells {
		if c.pad {
			continue
		}
		return (c.r == '❯' || c.r == '›') && c.st.bg
	}
	return false
}

// sgrSequences returns the SGR escape sequences in s, in order.
func sgrSequences(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != 0x1b || i+1 >= len(s) || s[i+1] != '[' {
			continue
		}
		j := i + 2
		for j < len(s) && !isCSIFinal(s[j]) {
			j++
		}
		if j >= len(s) {
			break
		}
		if s[j] == 'm' {
			b.WriteString(s[i : j+1])
		}
		i = j
	}
	return b.String()
}

// atColumnZero reports whether a stripped row starts with a prompt glyph at
// column 0, where Claude and Codex draw their composer prompt. An indented
// glyph is a continuation row, a menu option or quoted text.
func atColumnZero(stripped string) bool {
	for _, marker := range composerMarkers {
		if strings.HasPrefix(stripped, marker) {
			return true
		}
	}
	return false
}

// sgrState is the running rendering state a suggestion can hide behind.
// Claude (or a terminal profile) renders the ghost either with the SGR
// dim/faint attribute or in bright-black/256-colour grey — issue #1777
// documented fleets where the same suggestion arrived as `\e[90m` /
// `\e[38;5;8m` instead of `\e[2m`, defeating a dim-only check.
type sgrState struct {
	dim     bool // SGR 2 (faint)
	grey    bool // grey foreground: SGR 90, 38;5;8, mid ramp, low-saturation truecolour
	inverse bool // SGR 7: the cell Claude paints its cursor on
	fg      bool // an explicit foreground colour (not the default) is set
	bg      bool // an explicit background colour (not the default) is set
}

// suggestionStyled reports whether a cell in this state is placeholder
// (suggestion) styled: dim or bright-black grey.
func (st sgrState) suggestionStyled() bool { return st.dim || st.grey }

// applySGR folds one SGR parameter list into the running suggestion-rendering
// state.
//
// Extended-colour introducers (38/48/58) consume their own parameters —
// `38;5;2` is colour index 2, NOT the dim attribute — so they are skipped
// explicitly. Without that, the bright-white `38;5;231` Claude uses for
// submitted messages would be misread. A 38-introduced foreground REPLACES
// the previous foreground, so it sets or clears grey; any direct foreground
// parameter (30-37, 39, 91-97) likewise clears it.
func applySGR(params string, st *sgrState) {
	if params == "" {
		// A bare CSI m is an implicit reset.
		*st = sgrState{}
		return
	}
	parts := strings.Split(params, ";")
	for i := 0; i < len(parts); i++ {
		p := strings.TrimSpace(parts[i])
		switch p {
		case "38", "48", "58":
			if p == "48" {
				st.bg = true
			}
			if i+1 < len(parts) {
				switch strings.TrimSpace(parts[i+1]) {
				case "5":
					if p == "38" {
						st.grey = i+2 < len(parts) && isSuggestionGrey256(strings.TrimSpace(parts[i+2]))
						st.fg = true
					}
					i += 2 // 5;n
				case "2":
					if p == "38" {
						st.grey = i+4 < len(parts) && isSuggestionGreyRGB(parts[i+2], parts[i+3], parts[i+4])
						st.fg = true
					}
					i += 4 // 2;r;g;b
				default:
					i++
				}
			}
		case "2":
			st.dim = true
		case "0", "00":
			*st = sgrState{}
		case "22":
			st.dim = false
		case "7":
			st.inverse = true
		case "27":
			st.inverse = false
		case "90":
			st.grey, st.fg = true, true
		case "40", "41", "42", "43", "44", "45", "46", "47",
			"100", "101", "102", "103", "104", "105", "106", "107":
			st.bg = true
		case "49":
			st.bg = false
		default:
			if isForegroundColourParam(p) {
				st.grey = false
				st.fg = p != "39"
			}
		}
	}
}

// Suggestion-grey bands (issue #3643). Claude Code's light theme paints the
// prompt suggestion 38;5;240; the dark theme uses dim or 38;5;8. The band is
// deliberately tight: a mid grey only. Near-black (232-237) and light greys
// (247-255, the whites used for real text) stay "draft", so a
// person's typing is never misread as a suggestion and overwritten.
const (
	suggestionGreyRampLo = 238 // 256-colour greyscale ramp, inclusive
	suggestionGreyRampHi = 246
	suggestionGreyRGBLo  = 64 // truecolour channel brightness, inclusive
	suggestionGreyRGBHi  = 160
	suggestionGreyRGBTol = 8 // max spread between channels (low saturation)
)

// isSuggestionGrey256 reports whether a 38;5;n index is suggestion grey:
// bright-black 8 or the mid greyscale ramp band.
func isSuggestionGrey256(n string) bool {
	v, err := strconv.Atoi(n)
	if err != nil {
		return false
	}
	return v == 8 || (v >= suggestionGreyRampLo && v <= suggestionGreyRampHi)
}

// isSuggestionGreyRGB reports whether 38;2;r;g;b is a low-saturation mid grey.
func isSuggestionGreyRGB(rs, gs, bs string) bool {
	var c [3]int
	for i, s := range []string{rs, gs, bs} {
		v, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || v < suggestionGreyRGBLo || v > suggestionGreyRGBHi {
			return false
		}
		c[i] = v
	}
	lo, hi := c[0], c[0]
	for _, v := range c[1:] {
		lo, hi = min(lo, v), max(hi, v)
	}
	return hi-lo <= suggestionGreyRGBTol
}

// isForegroundColourParam reports whether p sets the foreground colour
// directly (classic 30-37, default 39, bright non-black 91-97).
func isForegroundColourParam(p string) bool {
	switch p {
	case "30", "31", "32", "33", "34", "35", "36", "37", "39",
		"91", "92", "93", "94", "95", "96", "97":
		return true
	}
	return false
}

// composerCell is one cell of a composer region and the rendering state it
// was painted in. Padding cells (spaces, NBSP, row breaks) are kept only
// when they carry the cursor (inverse), so the cursor's position is known.
type composerCell struct {
	r  rune
	st sgrState
	// pad marks a padding cell (a space painted inverse: the cursor).
	pad bool
	// plainGap reports unstyled padding (or a row break) between this cell
	// and the previous visible one.
	plainGap bool
	// row counts the row breaks before this cell: 0 is the prompt row.
	row int
	// blankRowBefore reports a blank row between this cell and the previous
	// one (two or more row breaks with only padding between).
	blankRowBefore bool
}

// composerCells decodes an ANSI-bearing composer region into its visible
// cells plus any inverse padding cell (the cursor on a blank). The SGR state
// carries across row breaks, as tmux capture-pane -e emits it. ok is false
// when the region ends inside an unterminated escape sequence.
func composerCells(s string) (cells []composerCell, ok bool) {
	var st sgrState
	gap := false
	row, breaks := 0, 0
	// painted: a cell was added since inverse last turned on. tmux trims
	// trailing spaces, the cursor's included, yet keeps the SGR that
	// paints it: inverse turned on and still on at a row end, with no cell
	// after it, is the cursor on a trimmed blank (issue #3649 review).
	painted := true
	add := func(c composerCell) {
		c.plainGap, c.row, c.blankRowBefore = gap, row, breaks >= 2
		cells = append(cells, c)
		gap, breaks = false, 0
		painted = true
	}
	trimmedCursor := func() {
		if st.inverse && !painted {
			add(composerCell{r: ' ', st: st, pad: true})
		}
	}
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && !isCSIFinal(s[j]) {
				j++
			}
			if j >= len(s) {
				return cells, false
			}
			if s[j] == 'm' {
				was := st.inverse
				applySGR(s[i+2:j], &st)
				if st.inverse && !was {
					painted = false
				}
			}
			i = j + 1
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == '\n':
			trimmedCursor()
			gap = true
			row++
			breaks++
		case isComposerSpace(r):
			if st.inverse {
				add(composerCell{r: r, st: st, pad: true})
				continue
			}
			if !st.suggestionStyled() {
				gap = true
			}
		default:
			add(composerCell{r: r, st: st})
		}
	}
	trimmedCursor()
	return cells, true
}

// minNativeCursorTail is how many placeholder-styled cells must follow the
// cursor cell (inverse, or plain under a native terminal cursor) before the
// body reads as a suggestion. A single typed character followed by an
// inline completion is excluded separately (inlineCompletionSigil); the
// length floor keeps a stray dim glyph from qualifying.
const minNativeCursorTail = 2

// inlineCompletionSigil reports whether r is a first character after which
// Claude's composer shows an INLINE completion (dim text after real typed
// input): a slash command, @-mention, shell mode, memory, emoji shortcode.
// A one-character buffer starting with one of these, followed by dim text,
// is operator input plus a completion, not a suggestion.
func inlineCompletionSigil(r rune) bool {
	return strings.ContainsRune("/@!#&:?", r)
}

// holdsAttachmentMarker reports whether the visible cells of a composer
// region (padding and row breaks removed, so a chip wrapped across rows
// still matches) contain a collapsed paste or image chip: "[Pasted text #1
// +3 lines]", "[Pasted Content …]", "[...Truncated text #1 +200 lines...]",
// "[Image #2]", "[image 640x480 PNG]". Claude draws those chips
// in grey inside a real draft (issue #3649 review), and a suggestion never
// contains one, so their presence settles the question before any colour
// is read.
func holdsAttachmentMarker(cells string) bool {
	return attachmentMarkerRe.MatchString(strings.ToLower(cells))
}

// Matched without spaces, so "[image 640x480 PNG]" reads "[image640…]";
// Markdown such as "[images]" or "[pasted](url)" in a suggestion is not a
// chip.
var attachmentMarkerRe = regexp.MustCompile(`\[pasted(text|content)|\[\.*truncated|\[image[#\d]`)

// bodyIsPlaceholder reports whether an ANSI-bearing composer region (the
// body after the prompt glyph plus every continuation row, joined by "\n")
// is a placeholder or prompt suggestion rather than operator input. The
// rule fails closed: anything short of a whole recognized suggestion shape
// is a draft. A blocked send is recoverable; typing into a draft is not.
//
// It accepts only the three renderings Claude uses for an empty composer's
// placeholder:
//
//   - every visible cell is dim or grey and no cursor is drawn (unfocused
//     terminal, and the older autosuggestion; issue #1777 added the grey
//     variants, issue #3643 the light-theme grey);
//   - the first cell is inverse (Claude's own cursor) and at least
//     minNativeCursorTail following cells, adjacent to it, are dim or grey
//     (focused terminal, 2.1.295);
//   - the first cell is plain and at least minNativeCursorTail following
//     cells, adjacent to it, are dim or grey (native terminal cursor mode).
//
// It returns false when:
//
//   - any cell after the first is plain, on any row: a grey paste chip
//     followed by typed text, on the same row or a continuation row, is a
//     draft;
//   - the text holds a paste or image chip (holdsAttachmentMarker);
//   - the cursor (an inverse cell, padding included) sits anywhere but on
//     the first visible cell: Claude puts it on text[0] of a suggestion, so
//     a cursor inside or after the text marks typed input;
//   - the first visible cell is not on the prompt row, or a blank row
//     separates two runs (a second paragraph);
//   - a cursor-form first cell is an inline-completion sigil, carries an
//     explicit non-grey colour, or is separated from the styled tail by
//     unstyled padding;
//   - the region has no visible cell (an empty composer).
//
// An all-grey or all-dim draft drawn with no visible cursor still reads as
// a suggestion: the bytes are identical to one, and colour alone cannot
// separate them.
func bodyIsPlaceholder(s string) bool {
	cells, ok := composerCells(s)
	if !ok {
		return false
	}
	var text strings.Builder
	visible := 0
	for _, c := range cells {
		text.WriteRune(c.r)
		if !c.pad {
			visible++
		}
	}
	if visible == 0 || holdsAttachmentMarker(text.String()) {
		return false
	}
	first := cells[0]
	if first.pad || first.row != 0 {
		// The cursor sits on a blank before the text, or the prompt row is
		// empty and the text starts on a later row: typed input. Claude
		// starts a suggestion on the prompt row.
		return false
	}
	tail := cells[1:]
	for _, c := range tail {
		if c.pad || c.st.inverse || !c.st.suggestionStyled() || c.blankRowBefore {
			// A plain cell, a cursor past the first cell, or a blank row
			// (a second paragraph): a suggestion is one styled run.
			return false
		}
	}
	if first.st.suggestionStyled() && !first.st.inverse {
		return true
	}
	// Cursor forms: the cursor (inverse or native) on text[0], the rest of
	// the suggestion styled right after it. The cursor cell carries no
	// colour of its own: an explicitly coloured first glyph (red 界 before
	// a grey run) is typed text.
	if first.st.fg && !first.st.grey {
		return false
	}
	return len(tail) >= minNativeCursorTail && !tail[0].plainGap && !inlineCompletionSigil(first.r)
}

func isCSIFinal(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// isComposerSpace covers the padding Claude puts between the marker and the
// body, including the NBSP it uses for cursor placement.
func isComposerSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\r' || r == '\u00a0'
}

// composerRegion returns the raw composer region that starts at the marker
// row lines[i]: the body after the prompt glyph and every row below it that
// still belongs to the input box, joined by "\n". When framed, lines is the
// inside of a validated Claude frame and every row below the prompt counts.
// Otherwise the box ends at a column-0 border (an indented rule is typed
// text); with no border below, a Codex cell (glyph at column 0) ends before
// its footer (codexCellRows), blank and cursor-only rows included, and
// anything else runs to the end of the capture. ok is false when visible
// text precedes the glyph on the marker row: that row is not a composer
// prompt this reader understands.
func composerRegion(lines []string, i int, framed bool) (region string, ok bool) {
	body, found := composerMarkerBody(lines[i])
	if !found {
		return "", false
	}
	strippedMarker := tmux.StripANSI(lines[i])
	if prefix, _, cut := cutAtFirstMarker(strippedMarker); !cut || strings.TrimSpace(prefix) != "" {
		return "", false
	}
	rows := []string{body}
	if framed {
		// lines is the inside of a validated Claude frame: every row
		// below the prompt is input.
		return strings.Join(append(rows, lines[i+1:]...), "\n"), true
	}
	if strings.HasPrefix(strippedMarker, codexPromptGlyph) {
		stripped := make([]string, len(lines))
		for j, l := range lines {
			stripped[j] = tmux.StripANSI(l)
		}
		if top, amb := codexLayoutAmbiguous(stripped, i); amb {
			// Every row from the topmost possible prompt row, read as
			// starting below its prompt row: never a placeholder.
			return "\n" + strings.Join(lines[top:], "\n"), true
		}
	}
	below := make([]string, 0, len(lines)-i)
	below = append(below, strippedMarker)
	for j := i + 1; j < len(lines); j++ {
		row := tmux.StripANSI(lines[j])
		if IsComposerBorderLine(row) && !strings.HasPrefix(row, " ") {
			return strings.Join(append(rows, lines[i+1:j]...), "\n"), true
		}
		below = append(below, row)
	}
	if strings.HasPrefix(strippedMarker, codexPromptGlyph) {
		cell, footer := codexCellRows(below, lines[i:], 0)
		end := codexInputEnd(cell, footer, 0)
		return strings.Join(append(rows, lines[i+1:i+end]...), "\n"), true
	}
	return strings.Join(append(rows, lines[i+1:]...), "\n"), true
}

// cutAtFirstMarker splits a stripped row at its earliest prompt glyph.
func cutAtFirstMarker(row string) (before, after string, found bool) {
	best, size := -1, 0
	for _, marker := range composerMarkers {
		if idx := strings.Index(row, marker); idx >= 0 && (best < 0 || idx < best) {
			best, size = idx, len(marker)
		}
	}
	if best < 0 {
		return row, "", false
	}
	return row[:best], row[best+size:], true
}

// composerInputRegion returns the raw input region of the composer in raw
// (see composerRegion) and whether one was found. Inside a validated Claude
// frame it is anchored at the frame's prompt row, the first non-blank row,
// and runs to the bottom border: a prompt glyph on a later row is typed
// text, never a second composer. Without a frame the composer is the LAST
// row with a prompt glyph at column 0; earlier ones are submitted history,
// and an indented glyph is a continuation of the input. A rejected frame
// has no composer. carry is the SGR state the rows above leave the region
// in (sgrCarry), for the reader to apply or not.
func composerInputRegion(raw string) (region, carry string, ok bool) {
	switch body, before, st := framedRawLines(raw); st {
	case frameFound:
		for i, l := range body {
			if strings.TrimSpace(tmux.StripANSI(l)) != "" {
				region, ok := composerRegion(body, i, true)
				return region, before + sgrCarry(body, i), ok
			}
		}
		return "", "", false
	case frameRejected:
		return "", "", false
	}
	lines := strings.Split(raw, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if !atColumnZero(tmux.StripANSI(lines[i])) {
			continue
		}
		// An earlier prompt row reached from this one through only
		// continuation rows (indented), blank rows or a rule: a typed
		// prompt with a prompt-shaped status line under it, or a
		// submitted message over the prompt, which Claude paints on a
		// background. Without that background which one is the input is
		// unclear, so the region starts at the earlier row and reads as
		// typed text, never as an empty box or a suggestion.
		if r := ruleAbove(lines, i); r >= 0 {
			// A prompt row under a column-0 rule is a status line under
			// the composer's bottom border (the top one is out of view).
			// The input is above the rule, wrapped rows and all: anchor
			// at its prompt row. With no prompt row in view the input
			// cannot be read; the region then starts below its prompt
			// row, which no placeholder does.
			k := promptAboveRule(lines, r)
			if k < 0 {
				top := r - 1
				for top >= 0 && !(IsComposerBorderLine(tmux.StripANSI(lines[top])) && !strings.HasPrefix(tmux.StripANSI(lines[top]), " ")) {
					top--
				}
				return "\n" + strings.Join(lines[top+1:r], "\n"), sgrCarry(lines, top+1), true
			}
			i = k
		} else if k := stackedPromptAbove(lines, i); k >= 0 && !glyphOnBackground(sgrCarry(lines, k), lines[k]) {
			i = k
		}
		region, ok := composerRegion(lines, i, false)
		if ok && !strings.HasPrefix(tmux.StripANSI(lines[i]), codexPromptGlyph) && wrapMayReach(lines, i) {
			// Typed input the terminal wrapped may end right above the
			// prompt row (a status line under a wrapped draft): the
			// prompt row's text is read as starting below its prompt,
			// never a placeholder or a hint.
			region = "\n" + region
		}
		return region, sgrCarry(lines, i), ok
	}
	return "", "", false
}

// wrapMayReach reports whether the rows right above lines[i] (no blank row
// between) may be typed text the terminal wrapped down to it: a wrap needs
// a row filled to the pane width, the widest row of the capture. A
// submitted message (glyph on a background) right above is not one.
func wrapMayReach(lines []string, i int) bool {
	if i == 0 || strings.TrimSpace(tmux.StripANSI(lines[i-1])) == "" {
		return false
	}
	if above := tmux.StripANSI(lines[i-1]); atColumnZero(above) && glyphOnBackground(sgrCarry(lines, i-1), lines[i-1]) {
		return false
	}
	width := 0
	for _, l := range lines {
		width = max(width, runewidth.StringWidth(strings.TrimRight(tmux.StripANSI(l), " ")))
	}
	for k := i - 1; k >= 0; k-- {
		row := strings.TrimRight(tmux.StripANSI(lines[k]), " ")
		if row == "" {
			break
		}
		if runewidth.StringWidth(row) >= width {
			return true
		}
	}
	return false
}

// ruleAbove returns the row of the column-0 rule directly above lines[i]
// (blank rows between allowed), or -1.
func ruleAbove(lines []string, i int) int {
	for k := i - 1; k >= 0; k-- {
		row := tmux.StripANSI(lines[k])
		if strings.TrimSpace(row) == "" {
			continue
		}
		if IsComposerBorderLine(row) && !strings.HasPrefix(row, " ") {
			return k
		}
		return -1
	}
	return -1
}

// promptAboveRule returns the nearest column-0 prompt row above the rule
// at lines[r], through any rows (a terminal wraps typed text to column
// 0), stopping at another column-0 rule; -1 when there is none.
func promptAboveRule(lines []string, r int) int {
	for k := r - 1; k >= 0; k-- {
		row := tmux.StripANSI(lines[k])
		if atColumnZero(row) {
			return k
		}
		if IsComposerBorderLine(row) && !strings.HasPrefix(row, " ") {
			return -1
		}
	}
	return -1
}

// stackedPromptAbove returns the row of the nearest column-0 prompt row
// above lines[i] that only continuation rows (indented), blank rows and
// column-0 rules separate from it, or -1.
func stackedPromptAbove(lines []string, i int) int {
	for k := i - 1; k >= 0; k-- {
		row := tmux.StripANSI(lines[k])
		switch {
		case atColumnZero(row):
			return k
		case strings.TrimSpace(row) == "", strings.HasPrefix(row, " "), IsComposerBorderLine(row):
			continue
		}
		return -1
	}
	return -1
}

// composerRegionVetoesHint reports draft evidence in the composer's raw
// input region that text matching (the idle hint `Try "..."`, the queued
// hint) must never override: a paste or image chip, a cursor anywhere but
// on the first visible cell, or text that starts below the prompt row.
// Claude draws its hints on the prompt row with the cursor on their first
// character; anything else marks typed input.
func composerRegionVetoesHint(raw string) bool {
	region, carry, ok := composerInputRegion(raw)
	if !ok {
		return false
	}
	// Read with and without the carried colour state; either one finding
	// draft evidence vetoes (see placeholderEitherWay).
	return cellsVetoHint(region) || cellsVetoHint(carry+region)
}

func cellsVetoHint(region string) bool {
	cells, ok := composerCells(region)
	if !ok {
		return true
	}
	var text strings.Builder
	seen := false
	for i, c := range cells {
		text.WriteRune(c.r)
		if (i > 0 && c.st.inverse) || (i == 0 && c.pad && len(cells) > 1) {
			return true
		}
		if !c.pad && !seen {
			seen = true
			if c.row != 0 {
				// The first visible cell sits below the prompt row:
				// Claude draws its hints on the prompt row.
				return true
			}
		}
	}
	return holdsAttachmentMarker(text.String())
}

// composerRegionText is the visible text of a composer input region, all
// rows joined and whitespace-normalized ("" when there is none).
func composerRegionText(raw string, strip func(string) string) string {
	region, _, ok := composerInputRegion(raw)
	if !ok {
		return ""
	}
	return NormalizePromptText(orIdentity(strip)(region))
}

// ComposerBodyIsSuggestion reports whether the composer in raw (ANSI-bearing)
// pane content currently shows a Claude placeholder or prompt suggestion
// (see bodyIsPlaceholder for the renderings) rather than operator input.
// Every row of the input box is decided on, not only the prompt row: a
// wrapped or multi-line draft continues below it (composerInputRegion).
//
// Outside a validated Claude frame it is a suggestion only when the
// mainline reader agrees (see composer_mainline.go): reading a suggestion
// is reading the composer as empty.
func ComposerBodyIsSuggestion(raw string) bool {
	return newComposerBodyIsSuggestion(raw) && (composerFramed(raw) || mainlineBodyIsSuggestion(raw))
}

func newComposerBodyIsSuggestion(raw string) bool {
	region, carry, ok := composerInputRegion(raw)
	return ok && placeholderEitherWay(carry, region)
}

// placeholderEitherWay reports a placeholder body (bodyIsPlaceholder) read
// both with the SGR state carried into it from the rows above (sgrCarry)
// and from defaults. tmux does not repeat a colour at a row start, so the
// carried read is what the terminal paints; the default read covers a
// capture whose producer resets at every row. Each read alone can miss
// typed text (a red first glyph whose colour starts a row earlier; plain
// text after a grey rule), so the body is a placeholder only when both
// agree (issue #3649 review).
func placeholderEitherWay(carry, region string) bool {
	return bodyIsPlaceholder(region) && bodyIsPlaceholder(carry+region)
}

// ComposerHoldsUnsentMessage is HasUnsentComposerPrompt for a raw
// (ANSI-bearing) capture: it reports whether the composer still holds
// message, unsent. A composer showing a suggestion holds nothing, even when
// the suggestion's text happens to contain (or loosely match) message: a
// predicted next prompt can easily echo the last one, and reading it as our
// stuck message would aim a bare Enter at the suggestion. strip removes ANSI
// (pass tmux.StripANSI; nil means identity).
func ComposerHoldsUnsentMessage(raw, message string, strip func(string) string) bool {
	if composerMaySuggest(raw) {
		return false
	}
	return HasUnsentComposerPrompt(orIdentity(strip)(raw), message)
}
