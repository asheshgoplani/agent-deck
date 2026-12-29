package send

import (
	"regexp"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// piPasteMarker is what pi 1.11.0 shows for a long paste, squashed.
var piPasteMarker = regexp.MustCompile(`\[paste#\d+(\+\d+lines|\d+chars)?\]`)

// piBoxTakes judges pi's input box. pi draws its questions and lists between
// the same two borders, so the borders alone say nothing: before the first key
// the box must be empty, and later it must hold only our text (own). pending:
// our text is not there yet. No box, no key.
func piBoxTakes(content string, own *ownText) (ok, pending bool) {
	rows, scrolled, found := tmux.PiInputRows(content)
	if !found {
		return piColumnTakes(content, own)
	}
	if piMixedFrame(content) || own != nil && own.piDivided {
		return false, false
	}
	held := squash(strings.Join(rows, ""))
	for _, mark := range []string{">", "❯"} {
		if rest, marked := strings.CutPrefix(held, mark); marked && (own == nil || !strings.HasPrefix(own.want, mark)) {
			held = rest // an extension's input marker
		}
	}
	if own == nil {
		return held == "", false
	}
	if strings.Contains(own.want, "────") && tmux.PiInputHolds(content, func(rows []string) bool {
		return squash(strings.Join(rows, "")) == own.want
	}) {
		return true, false
	}
	if held == own.want || held != "" && piPasteMarker.ReplaceAllString(held, "") == "" {
		return true, false
	}
	if scrolled && len(rows) >= 3 && strings.HasSuffix(own.want, held) {
		return true, false // the end of a long message
	}
	return false, strings.HasPrefix(own.want, held) || strings.Contains(own.want, "────") || scrolled && strings.Contains(own.want, held)
}

// piStillHolds reports Pi's input box with want, or a piece of it, after the Enter. A
// message with a line like the box's border cannot be told from it.
func piStillHolds(content, want string) bool {
	rows, _, found := tmux.PiInputRows(content)
	if !found {
		rows, found = piColumn(content, true)
	} else if piMixedFrame(content) {
		return false
	}
	held := squash(strings.Join(rows, ""))
	if !found || held == "" || strings.Contains(want, "────") {
		return false
	}
	return showsText(held, want) || piPasteMarker.ReplaceAllString(held, "") == ""
}

// piRefusal says why pi takes no first key.
func piRefusal(content string) string {
	rows, _, found := tmux.PiInputRows(content)
	switch {
	case !found && strings.Contains(content, "─│"):
		return "not sent: cannot verify an empty divided Pi input box; nothing was typed"
	case !found:
		return "not sent: Pi shows no input box, a question may be open in the session; nothing was typed"
	case hintsAtEnd(rows) > 0 || panelFound(rows):
		return "a question is open in the session, nothing was typed"
	}
	return "text or a question is in the place of the input box, nothing was typed; look at the session first"
}

func panelFound(rows []string) bool {
	_, found := panelInRows(rows, make([]bool, len(rows)), modeDelimited)
	return found
}
