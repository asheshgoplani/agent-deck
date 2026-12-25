package send

import (
	"regexp"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// hermesExample is Hermes' example task in an empty input box, in italics
// right after the prompt.
var hermesExample = regexp.MustCompile(`❯(?:\x1b\[[0-9;]*m| )*\x1b\[(?:0;)?3(?:;[0-9;]*)?m`)

// hermesPaste is what Hermes shows for a long paste, without its spaces.
var hermesPaste = regexp.MustCompile(`^\[Pastedtext#\d+:\d+lines?→[^\]]*\]$`)

// hermesBoxTakes is the verdict for the Enter: Hermes' box holds our message
// and nothing else. A long message shows only the rows around the cursor.
// pending reports that the text is still coming in; blank rows are no text.
func hermesBoxTakes(raw, content string, own *ownText) (ok, pending bool) {
	rows, under := tmux.HermesInputRows(content)
	if len(rows) == 0 {
		return false, false
	}
	_, first, prompt := strings.Cut(rows[0], "❯")
	if prompt && hermesShowsExample(raw) {
		return false, true
	}
	if !prompt {
		held := squash(strings.Join(rows, ""))
		return held != "" && len(held) < len(own.want) && strings.Contains(own.want, held), held == ""
	}
	held := squash(first + strings.Join(rows[1:], ""))
	if held == own.want || hermesPaste.MatchString(held) {
		return true, false
	}
	if !under && strings.HasPrefix(own.text, "/") && squash(first) == own.want {
		return true, false // the menu of commands stands right under it
	}
	return false, strings.HasPrefix(own.want, held)
}

func hermesShowsExample(raw string) bool {
	at := strings.LastIndex(raw, "❯")
	return at >= 0 && hermesExample.MatchString(raw[at:])
}

// hermesTextWaiting reports a text in the box before we type.
func hermesTextWaiting(raw, content string) bool {
	rows, under := tmux.HermesInputRows(content)
	if len(rows) == 0 || hermesShowsExample(raw) {
		return false
	}
	_, first, prompt := strings.Cut(rows[0], "❯")
	return !prompt || squash(first) != "" || under && squash(strings.Join(rows[1:], "")) != ""
}
