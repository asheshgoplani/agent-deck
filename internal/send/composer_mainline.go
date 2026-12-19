package send

import (
	"strings"
	"unicode/utf8"
)

// The mainline composer reader: the decisions the guard made before issue
// #3643's light-theme fix, kept verbatim so the new reader can be bounded
// by them (issue #3649 review).
//
// The new reader (composerInputRegion and its callers) reads the light-theme
// grey suggestion, carried colours, trimmed cursors, wrapped rows and more.
// Inside a validated Claude frame every row between the borders is input,
// so the composer is fully known and the new reader decides alone. Outside
// one (an unframed Claude capture, any Codex pane) rows can be prompt,
// wrapped input, status line or footer, and no reading is certain. There
// the guard reads the composer as empty only when both readers do, and as
// showing a suggestion for a bare key when either does. So outside a frame
// the new reader can only hold more sends than before, never type into a
// draft the guard used to protect.

// composerFramed reports a capture whose Claude composer frame is
// validated (see framedRawLines).
func composerFramed(raw string) bool {
	_, _, st := framedRawLines(raw)
	return st == frameFound
}

// composerMaySuggest reports whether either reader sees a prompt suggestion
// in raw: the question a bare Enter, Tab or Right asks (BareEnterBlocked,
// ClearSuggestionBeforeBareKey), where a suggestion is the reason to hold
// the key, so a suggestion either reader sees is honoured.
func composerMaySuggest(raw string) bool {
	return newComposerBodyIsSuggestion(raw) || mainlineBodyIsSuggestion(raw)
}

// combineDrafts merges two readers' (draft, composerVisible) results: any
// draft wins, so the composer reads empty only when both read it empty.
func combineDrafts(d1 string, v1 bool, d2 string, v2 bool) (string, bool) {
	switch {
	case d1 == ComposerFrameUnreadable || d2 == ComposerFrameUnreadable:
		return ComposerFrameUnreadable, true
	case d1 != "":
		return d1, true
	case d2 != "":
		return d2, true
	}
	return "", v1 || v2
}

type mainlineSGRState struct {
	dim     bool
	grey    bool
	inverse bool
}

func (st mainlineSGRState) suggestionStyled() bool { return st.dim || st.grey }

func mainlineApplySGR(params string, st *mainlineSGRState) {
	if params == "" {
		*st = mainlineSGRState{}
		return
	}
	parts := strings.Split(params, ";")
	for i := 0; i < len(parts); i++ {
		p := strings.TrimSpace(parts[i])
		switch p {
		case "38", "48", "58":
			if i+1 < len(parts) {
				switch strings.TrimSpace(parts[i+1]) {
				case "5":
					if p == "38" {
						st.grey = i+2 < len(parts) && strings.TrimSpace(parts[i+2]) == "8"
					}
					i += 2
				case "2":
					if p == "38" {
						st.grey = false
					}
					i += 4
				default:
					i++
				}
			}
		case "2":
			st.dim = true
		case "0", "00":
			*st = mainlineSGRState{}
		case "22":
			st.dim = false
		case "7":
			st.inverse = true
		case "27":
			st.inverse = false
		case "90":
			st.grey = true
		default:
			if isForegroundColourParam(p) {
				st.grey = false
			}
		}
	}
}

type mainlineCell struct {
	r  rune
	st mainlineSGRState
}

func mainlineCells(s string) (cells []mainlineCell, ok bool) {
	var st mainlineSGRState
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
				mainlineApplySGR(s[i+2:j], &st)
			}
			i = j + 1
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if !isComposerSpace(r) {
			cells = append(cells, mainlineCell{r: r, st: st})
		}
		i += size
	}
	return cells, true
}

func mainlineBodyIsPlaceholder(s string) bool {
	cells, ok := mainlineCells(s)
	if !ok || len(cells) == 0 {
		return false
	}
	if cells[0].st.suggestionStyled() {
		return true
	}
	tail := cells[1:]
	for _, c := range tail {
		if !c.st.suggestionStyled() {
			return false
		}
	}
	if cells[0].st.inverse {
		return len(tail) > 0
	}
	return len(tail) >= minNativeCursorTail && !inlineCompletionSigil(cells[0].r)
}

func mainlineMarkerBody(line string) (string, bool) {
	for _, marker := range composerMarkers {
		if idx := strings.Index(line, marker); idx >= 0 {
			return line[idx+len(marker):], true
		}
	}
	return "", false
}

func mainlineBodyIsSuggestion(raw string) bool {
	lines := strings.Split(raw, "\n")
	switch body, _, st := framedRawLines(raw); st {
	case frameFound:
		lines = body
	case frameRejected:
		return false
	}
	for i := len(lines) - 1; i >= 0; i-- {
		body, ok := mainlineMarkerBody(lines[i])
		if !ok {
			continue
		}
		return mainlineBodyIsPlaceholder(body)
	}
	return false
}

func mainlineIsComposerPlaceholder(text string) bool {
	t := strings.TrimSpace(text)
	if strings.EqualFold(t, ClaudeQueuedHint) {
		return true
	}
	return strings.HasPrefix(t, `Try "`) && strings.HasSuffix(t, `"`)
}

func mainlineComposerDraft(raw string, strip func(string) string) (string, bool) {
	strip = orIdentity(strip)
	if ComposerFrameRejected(strip(raw)) {
		return ComposerFrameUnreadable, true
	}
	if mainlineBodyIsSuggestion(raw) {
		return "", true
	}
	body, ok := CurrentComposerPrompt(strip(raw))
	if !ok {
		return "", false
	}
	body = NormalizePromptText(body)
	if mainlineIsComposerPlaceholder(body) {
		return "", true
	}
	return body, true
}

func mainlineCodexComposerDraft(raw string, strip func(string) string) (string, bool) {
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
	if first != "" {
		if first == codexDefaultPlaceholder {
			return "", true
		}
		if start < len(rawRows) && len(rawRows) == len(rows) {
			if body, ok := mainlineMarkerBody(rawRows[start]); ok && mainlineBodyIsPlaceholder(body) {
				return "", true
			}
		}
	}

	var cont []string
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
				j = next - 1
				continue
			}
		}
		break
	}
	if len(cont) > 0 {
		cont = cont[:len(cont)-1]
	}

	parts := append([]string{first}, cont...)
	return NormalizePromptText(strings.Join(parts, " ")), true
}
