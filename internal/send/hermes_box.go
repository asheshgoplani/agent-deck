package send

import (
	"regexp"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// hermesExample is Hermes' example task in an empty input box, in italics
// right after the prompt.
var hermesExample = regexp.MustCompile(`^[❯⚔Ψ◉✦](?:\x1b\[[0-9;]*m| )*\x1b\[(?:0;)?3(?:;[0-9;]*)?m`)

// hermesPaste is what Hermes shows for a long paste, without its spaces.
var hermesPaste = regexp.MustCompile(`^\[Pastedtext#\d+:\d+lines?→[^\]]*\]`)

// hermesBoxTakes is the verdict for the Enter: Hermes' box begins with our whole
// message. What stands behind it, such as the grey rest of an earlier message or
// a menu, does not matter. A long message shows only its last rows. pending
// reports that the text is still coming in; blank rows are no text.
func hermesBoxTakes(raw, content string, own *ownText) (ok, pending bool) {
	rows, _ := tmux.HermesInputRows(content)
	if len(rows) == 0 {
		return false, false
	}
	// Hermes draws a tab as "^I".
	text := strings.ReplaceAll(strings.TrimSpace(own.text), "\t", "^I")
	want := squash(text)
	first, prompt := tmux.HermesPromptText(rows[0])
	if !prompt {
		held := squash(strings.Join(rows, ""))
		return hermesShowsEnd(rows, held, text), strings.Contains(want, held)
	}
	if hermesShowsExample(raw) {
		return false, true
	}
	held := squash(first + strings.Join(rows[1:], ""))
	if want != "" && strings.HasPrefix(held, want) || hermesPaste.MatchString(held) {
		return true, false
	}
	return false, strings.HasPrefix(want, held)
}

// hermesMayHide reports a question that can be open over our long text: its hint
// is there, and the first row of the box is one of our text, which hides its icon.
func hermesMayHide(content string, own *ownText) bool {
	rows, _ := tmux.HermesInputRows(content)
	if len(rows) == 0 || !tmux.HermesHint(content) {
		return false
	}
	return hermesShowsEnd(rows, squash(strings.Join(rows, "")), strings.ReplaceAll(strings.TrimSpace(own.text), "\t", "^I"))
}

// hermesShowsEnd reports a box that has scrolled: its rows begin with a later
// part of text that runs to text's end. A few letters are such a part only if
// they are a whole line of text or the whole first row.
func hermesShowsEnd(rows []string, held, text string) bool {
	row := 0
	for i := 0; i < len(rows) && row == 0; i++ {
		row = len(squash(rows[i]))
	}
	if row == 0 {
		return false
	}
	want, lines := squash(text), map[int]bool{}
	at := 0
	for line := range strings.SplitSeq(text, "\n") {
		lines[at] = true
		at += len(squash(line))
	}
	for at := 1; at < len(want); at++ {
		if strings.HasPrefix(held, want[at:]) && (lines[at] || len(want)-at >= min(row, 8)) {
			return true
		}
	}
	return false
}

func hermesShowsExample(raw string) bool {
	at := strings.LastIndexAny(raw, "❯⚔Ψ◉✦")
	return at >= 0 && hermesExample.MatchString(raw[at:])
}

// hermesTextWaiting reports a text in the box before we type.
func hermesTextWaiting(raw, content string) bool {
	rows, under := tmux.HermesInputRows(content)
	if len(rows) == 0 || hermesShowsExample(raw) {
		return false
	}
	first, prompt := tmux.HermesPromptText(rows[0])
	return !prompt || squash(first) != "" || under && squash(strings.Join(rows[1:], "")) != ""
}
