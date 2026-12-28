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
	rows, scrolled, divided, found := tmux.PiInputFrame(content)
	if !found || scrolled || own != nil && own.piDivided != divided {
		return false, false
	}
	if divided {
		// A folded paste label cannot prove whose text is hidden. Compare
		// visible lines with the original input, removing only cell padding.
		for i := range rows {
			rows[i] = strings.TrimRight(rows[i], " ")
		}
		visible := strings.Join(rows, "\n")
		if own == nil {
			return visible == "", false
		}
		if piPasteMarker.MatchString(squash(visible)) {
			return false, false
		}
		return visible == own.text, visible != own.text && strings.HasPrefix(own.text, visible)
	}
	held := squash(strings.Join(rows, ""))
	for _, mark := range []string{">", "❯"} {
		if rest, marked := strings.CutPrefix(held, mark); marked && (own == nil || !strings.HasPrefix(own.want, mark)) {
			held = rest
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
	return false, strings.HasPrefix(own.want, held) || strings.Contains(own.want, "────")
}

// piStillHolds reports Pi's input box with want, or a piece of it, after the Enter. A
// message with a line like the box's border cannot be told from it.
func piStillHolds(content, want string) bool {
	rows, found := tmux.PiPostEnterRows(content)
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
