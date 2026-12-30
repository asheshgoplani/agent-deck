package session

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// The first message of a session gets its Enter; a program can leave it in the input box
// all the same. The start says so, like `session send`. It returns at once when the box
// is empty, and a question in the place of the box is no message left in it.
func TestFirstMessageLeftInTheBox(t *testing.T) {
	defer func(d time.Duration) { firstMessageBoxWait = d }(firstMessageBoxWait)
	firstMessageBoxWait = 600 * time.Millisecond
	read := func(name string) string {
		b, err := os.ReadFile("../send/testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return tmux.StripANSI(string(b))
	}
	const message = "say hello to the list"
	pi := read("questions/pi-80x24-rest.ansi")
	border := strings.LastIndex(pi, "\n"+strings.Repeat("─", 80))
	row := strings.LastIndex(pi[:border], "\n") + 1
	var rows testutil.Rows
	for tool, screens := range map[string]struct{ kept, sent, question string }{
		"gemini":      {read("input_boxes/gemini-80-rest-text.txt"), read("input_boxes/gemini-80-rest.txt"), read("input_boxes/gemini-80-question.txt")},
		"copilot":     {read("input_boxes/copilot-80-rest-text.txt"), read("input_boxes/copilot-80-rest.txt"), read("input_boxes/copilot-80-question.txt")},
		"opencode":    {read("input_boxes/opencode-80-rest-text.txt"), read("input_boxes/opencode-80-rest.txt"), read("input_boxes/opencode-80-question.txt")},
		"antigravity": {strings.Replace(read("antigravity-1.6.3/own-text.txt"), "say direct1-end", message, 1), read("antigravity-1.6.3/rest.txt"), read("antigravity-1.6.3/question.txt")},
		"crush":       {strings.Replace(read("input_boxes/crush-80-rest-at.txt"), "look at @no", message, 1), read("input_boxes/crush-80-rest.txt"), read("input_boxes/crush-ask80-dialog.txt")},
		"pi":          {pi[:row] + message + pi[border:], pi, read("questions/pi-80x24-3lines-question.ansi")},
	} {
		for name, tc := range map[string]struct {
			after string
			looks int // the message stands in the box for so many looks
			kept  bool
		}{
			"stays":           {screens.kept, 0, true},
			"gone":            {screens.sent, 0, false},
			"gone a bit late": {screens.sent, 2, false},
			"question":        {screens.question, 0, false},
		} {
			rows.Add(tool+"/"+name, func(t *testing.T) {
				looks, start := 0, time.Now()
				warning := firstMessageLeftInBox(func() (string, error) {
					if looks++; looks <= tc.looks {
						return screens.kept, nil
					}
					return tc.after, nil
				}, tool, message)
				if kept := strings.Contains(warning, "Enter was pressed, but the message is not confirmed"); kept != tc.kept {
					t.Errorf("warning %q, want one: %v", warning, tc.kept)
				}
				if !tc.kept && looks != tc.looks+1 {
					t.Errorf("%d looks in %v, want it to end with the first one without the message", looks, time.Since(start))
				}
			})
		}
	}
	rows.Run(t, 8)
	for _, tool := range []string{"shell", "my-tool"} {
		if warning := firstMessageLeftInBox(func() (string, error) { return "$ " + message, nil }, tool, message); warning != "" {
			t.Errorf("%s: %q", tool, warning)
		}
	}
}
