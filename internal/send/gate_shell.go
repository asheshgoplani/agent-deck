package send

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// The shell rule (PR #3619 round 2): the input surface of a plain shell, a
// raw pane, and a custom tool whose pane shows a shell-style prompt.
//
// Before the first batch the last non-empty row must be an empty prompt
// line: a prompt glyph at its end, or before a right prompt (zsh RPROMPT,
// p10k, fish_right_prompt) set off by a run of spaces. It must not read as
// a menu row, a progress figure ("100%") or a yes/no question. The gate
// records that row, the right prompt, the rows above it and the pane
// height.
//
// Before every later batch the prompt row must be where it was: the rows
// above it unchanged (shifted up only by the scroll the typed text itself
// explains), and the rows from it to the bottom must read as the prompt
// followed by exactly this operation's text (a prefix of it while typing).
// Before that comparison the recorded right prompt and trailing
// autosuggestion text (dim or bright-black cells, read from the ANSI
// capture) are dropped. A menu whose highlighted row starts with the same
// glyph as the prompt is not the prompt row: the rows above it differ.

// shellPromptEnd is a prompt line's end with nothing typed after it: a
// prompt glyph, IPython's "In [n]:", or a powerline separator (agnoster and
// other powerline themes end the prompt in U+E0B0..U+E0B4 or U+E0BC).
var shellPromptEnd = regexp.MustCompile(`(?:[$#%❯➜>λ»\x{e0b0}\x{e0b1}\x{e0b2}\x{e0b4}\x{e0bc}]|In \[\d+\]:|\.\.\.:)$`)

// glyphLedPrompt is oh-my-zsh's default robbyrussell theme (and themes
// built on it): "➜" then the directory, an optional "git:(branch)" and an
// optional dirty mark: "➜  work git:(main) ✗". It ends in no prompt glyph.
var glyphLedPrompt = regexp.MustCompile(`^\s*➜\s+\S+(?:\s+(?:git|hg|svn):\([^)]*\))?(?:\s+[✗✔])?$`)

// progressEnd is "100%" and the like: a figure, not zsh's "%" prompt.
var progressEnd = regexp.MustCompile(`\d%$`)

// rightPromptSplit is "<prompt>   <right prompt>".
var rightPromptSplit = regexp.MustCompile(`^(.*?\S)[ \t\x{00a0}]{3,}(\S.*)$`)

// shellPrompt is the prompt row the shell rule recorded.
type shellPrompt struct {
	row     string   // the prompt, right-trimmed, without the right prompt
	rprompt string   // the right prompt, "" for none
	idx     int      // its index in trimmedLines
	above   []string // the rows above it
	height  int      // the pane's rows when it was recorded
}

func promptRowOK(row string) bool {
	return (shellPromptEnd.MatchString(row) || glyphLedPrompt.MatchString(row)) && !progressEnd.MatchString(row) &&
		!optionRow.MatchString(row) && !yesNoCue.MatchString(row)
}

// highlightedLastOption: the row is a glyph-led row and the row above it is
// a sibling option indented past the glyph (a selection whose cursor is on
// its last option), not a prompt.
func highlightedLastOption(lines []string, idx int) bool {
	m := highlightedRow.FindStringSubmatch(lines[idx])
	if m == nil || idx == 0 {
		return false
	}
	above := lines[idx-1]
	return strings.TrimSpace(above) != "" && optionLabel(above) && leadingWidth(above) > len([]rune(m[1])) &&
		highlightedRow.FindStringSubmatch(above) == nil
}

// shellPromptRow returns the last non-empty row (right-trimmed) when it is
// an empty prompt line, the input surface of a shell. raw may carry ANSI.
func shellPromptRow(raw string) (string, bool) {
	p, ok := readShellPrompt(raw)
	return p.row, ok
}

// readShellPrompt reads the shell rule's prompt row from a capture (ANSI
// intact or stripped). Dim and bright-black cells, an autosuggestion's, are
// not part of the row (visibleText).
func readShellPrompt(raw string) (shellPrompt, bool) {
	content := visibleText(raw)
	lines := trimmedLines(content)
	if len(lines) == 0 {
		return shellPrompt{}, false
	}
	idx := len(lines) - 1
	row := strings.TrimRight(lines[idx], " \t\u00a0")
	if strings.TrimSpace(row) == "" {
		return shellPrompt{}, false
	}
	p := shellPrompt{row: row, idx: idx, above: append([]string(nil), lines[:idx]...), height: paneHeight(content)}
	if highlightedLastOption(lines, idx) {
		return shellPrompt{}, false
	}
	if promptRowOK(row) {
		return p, true
	}
	if m := rightPromptSplit.FindStringSubmatch(row); m != nil && promptRowOK(m[1]) && utf8.RuneCountInString(m[2]) <= 60 && !yesNoCue.MatchString(m[2]) {
		p.row, p.rprompt = m[1], m[2]
		return p, true
	}
	return shellPrompt{}, false
}

// paneHeight is the number of rows in a capture (tmux prints every row of
// the pane, blank ones included, each ending in a newline).
func paneHeight(content string) int {
	return len(strings.Split(strings.TrimSuffix(strings.ReplaceAll(content, "\r", ""), "\n"), "\n"))
}

// shellSurfaceAllows judges a later batch against the recorded prompt. raw
// is the capture (ANSI intact); content is it stripped, for the menu and
// approval checks. pending reports, before the Enter, a prompt row that is
// still in place and shows a strict prefix of what was typed: the echo has
// not finished, and the gate reads the pane again (EchoWait).
func shellSurfaceAllows(p shellPrompt, raw, content, message string, enter bool) (ok, pending bool) {
	visible := visibleText(raw)
	lines := trimmedLines(visible)
	want := squash(p.row + tmux.MessageText(message))
	height := p.height
	if h := paneHeight(visible); h > height {
		height = h
	}
	for i := p.idx; i >= 0; i-- {
		if i > len(lines)-1 {
			continue
		}
		// The prompt row moves up only when the typed rows overflow the
		// pane, and then by exactly that overflow.
		scroll := p.idx + (len(lines) - i) - height
		if scroll < 0 {
			scroll = 0
		}
		if i != p.idx-scroll {
			continue
		}
		if !sameRows(lines[:i], p.above[len(p.above)-i:]) {
			continue
		}
		surface := surfaceText(lines[i:], p.rprompt)
		if i == 0 && scroll >= p.idx && !strings.HasPrefix(lines[0], p.row) {
			// The prompt row itself scrolled off: the pane shows only typed
			// text, which must be part of this operation's text, and no menu.
			if surface == "" || menuRowsAtBottom(content) || ApprovalPanelAtInput(content) {
				return false, false
			}
			if enter {
				return strings.HasSuffix(want, surface), false
			}
			return strings.Contains(want, surface), false
		}
		if !strings.HasPrefix(lines[i], p.row) {
			return false, false
		}
		if scroll > 0 && (menuRowsAtBottom(content) || ApprovalPanelAtInput(content)) {
			return false, false
		}
		prefix := strings.HasPrefix(want, surface) && strings.HasPrefix(surface, squash(p.row))
		if enter {
			return surface == want, prefix && surface != want
		}
		return prefix, false
	}
	return false, false
}

func sameRows(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if strings.TrimRight(a[i], " \t\u00a0") != strings.TrimRight(b[i], " \t\u00a0") {
			return false
		}
	}
	return true
}

// surfaceText is rows joined and squashed, without the right prompt on the
// prompt row.
func surfaceText(rows []string, rprompt string) string {
	out := append([]string(nil), rows...)
	if rprompt != "" && len(out) > 0 {
		r := strings.TrimRight(out[0], " \t\u00a0")
		if strings.HasSuffix(r, rprompt) {
			out[0] = strings.TrimSuffix(r, rprompt)
		}
	}
	return squash(strings.Join(out, ""))
}

// visibleText is raw with ANSI removed and without the cells drawn dim or
// bright-black: the autosuggestion fish and zsh-autosuggestions draw after
// the cursor (typed input is never drawn that way). Plain text passes
// through unchanged.
func visibleText(raw string) string {
	if !strings.Contains(raw, "\x1b") {
		return raw
	}
	var b strings.Builder
	var st sgrState
	s := raw
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			if i+1 < len(s) && s[i+1] == '[' {
				j := i + 2
				for j < len(s) && !isCSIFinal(s[j]) {
					j++
				}
				if j >= len(s) {
					break
				}
				if s[j] == 'm' {
					applySGR(s[i+2:j], &st)
				}
				i = j + 1
				continue
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if r == '\n' || !st.suggestionStyled() {
			b.WriteRune(r)
		}
	}
	return tmux.StripANSI(b.String())
}
