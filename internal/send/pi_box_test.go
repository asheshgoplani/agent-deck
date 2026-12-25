package send

import (
	"strings"
	"testing"
)

// A message may have a line that looks like one of pi's borders.
func TestPiTakesAMessageWithARule(t *testing.T) {
	rule := strings.Repeat("─", 40)
	frame := func(text string) string {
		return "reply\n\n" + rule + "\n" + text + "\n" + rule + "\n~/src/project\n0.0%/128k (auto)\n"
	}
	for _, message := range []string{"above\n" + rule, "above\n" + rule + "\nbelow", rule + "\nbelow"} {
		pane := &boxPane{before: frame(""), after: frame(message)}
		if err := sendTo(pane, "pi", message); err != nil || len(pane.sent) != 2 {
			t.Errorf("%q: sent %d batch(es), error %v", message, len(pane.sent), err)
		}
		pane = &boxPane{before: frame(""), after: frame("other\n" + message)}
		if err := sendTo(pane, "pi", message); err == nil {
			t.Errorf("%q with another text above it was sent", message)
		}
	}
}
