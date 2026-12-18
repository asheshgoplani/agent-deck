package send

import (
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// PiComposerDraft is ComposerDraft for pi: it reads pi's editor box (two
// plain rules around the input rows, tmux.PiEditorBody), not Claude's framed
// composer. The powerline footer's " >" input marker is dropped. Same
// raw/strip contract as ComposerDraft.
func PiComposerDraft(raw string, strip func(string) string) (draft string, composerVisible bool) {
	strip = orIdentity(strip)
	body, ok := tmux.PiEditorBody(strip(raw))
	if !ok {
		return "", false
	}
	parts := make([]string, 0, len(body))
	for _, row := range body {
		t := strings.TrimSpace(strings.ReplaceAll(row, "\u00a0", " "))
		if rest, ok := strings.CutPrefix(t, ">"); ok {
			t = rest
		}
		if t = strings.TrimSpace(t); t != "" {
			parts = append(parts, t)
		}
	}
	return NormalizePromptText(strings.Join(parts, " ")), true
}

// DraftIsOurMessage reports whether draft, a composer body read by a tool's
// draft reader (PiComposerDraft, CodexComposerDraft), is message as typed by
// agent-deck: the whole message, or a long enough piece of its start or end
// when the box wraps or scrolls. Whitespace is ignored, so soft wraps match.
func DraftIsOurMessage(draft, message string) bool {
	d := strings.Join(strings.Fields(draft), "")
	m := strings.Join(strings.Fields(message), "")
	if d == "" || m == "" {
		return false
	}
	if d == m {
		return true
	}
	const minPiece = 16
	if len(d) < minPiece {
		return false
	}
	return strings.HasPrefix(m, d) || strings.HasSuffix(m, d)
}
