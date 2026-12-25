package send

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func ompScreen(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata/omp_box", name+".ansi"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func sendOmp(pane *boxPane, message string) error {
	return Gated(pane, "omp").SetEchoWait(time.Millisecond).SendKeysAndEnter(message)
}

func rowsText(n int) string {
	var rows []string
	for i := range n {
		rows = append(rows, fmt.Sprintf("row %d of the text", i))
	}
	return strings.Join(rows, "\n")
}

// Screens of Oh My Pi 19.8.14 with a text typed into its box, at four sizes: at
// rest the text goes in and gets its Enter, whatever grey guess stands in the
// box or behind the text.
func TestOhMyPiTakesAMessageAtRest(t *testing.T) {
	words := strings.Repeat("word ", 40) + "end200"
	for _, size := range []string{"80x24", "140x45", "60x20", "42x24"} {
		for state, message := range map[string]string{
			"y":     "y",
			"note":  "please note w0q14z",
			"two":   "w0q19z first line\nsecond line of it",
			"three": "one line\nline two\nthird line here",
			"mid":   words,
			"long":  strings.Repeat("word ", 600) + "end3000",
			"rows":  rowsText(30),
		} {
			for _, rest := range []string{"start", "rest"} {
				pane := &boxPane{before: ompScreen(t, size+"-"+rest), after: ompScreen(t, size+"-"+state)}
				gated := Gated(pane, "omp").SetEchoWait(time.Millisecond)
				if err := gated.SendKeysAndEnter(message); err != nil || len(pane.sent) != 2 {
					t.Errorf("%s, %s after %s: sent %d batch(es), error %v", size, state, rest, len(pane.sent), err)
				}
				// The text was in the box, so a send that never sees it in the
				// conversation is no failure; one still in the box is.
				if !gated.BoxHeldMessage() {
					t.Errorf("%s, %s: the box held the message, not noted", size, state)
				}
				if !BoxStillHolds("omp", tmux.StripANSI(pane.after), message) || BoxStillHolds("omp", tmux.StripANSI(pane.before), message) {
					t.Errorf("%s, %s after %s: held by the box %v, by the empty one %v; want true, false", size, state, rest,
						BoxStillHolds("omp", tmux.StripANSI(pane.after), message), BoxStillHolds("omp", tmux.StripANSI(pane.before), message))
				}
			}
		}
	}
	for _, size := range []string{"80x24", "split42"} {
		pane := &boxPane{before: ompScreen(t, "longname-"+size), after: ompScreen(t, "longname-"+size)}
		if _ = sendOmp(pane, "hello"); len(pane.sent) != 1 {
			t.Errorf("a long session name at %s: %d batch(es), want the text", size, len(pane.sent))
		}
	}
}

func TestOhMyPisBoxHoldsOnlyOurText(t *testing.T) {
	rest := ompScreen(t, "80x24-rest")
	refused := func(name, before, after, message, why string, batches int) {
		t.Helper()
		pane := &boxPane{before: before, after: after}
		if err := sendOmp(pane, message); err == nil || len(pane.sent) != batches || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: sent %q, error %v; want %q", name, pane.sent, err, why)
		}
	}
	refused("a person's draft", ompScreen(t, "80x24-half"), rest, "hello", "text is waiting in the input box", 0)
	refused("a person types too", rest, ompScreen(t, "80x24-note"), "please note", "holds other text as well", 1)
	long := strings.Repeat("word ", 600) + "end3000"
	refused("a person types behind a long text", rest, strings.Replace(ompScreen(t, "80x24-long"), "end3000", "end3000 and more", 1), long, "holds other text as well", 1)
	refused("a long text is still coming", rest, ompScreen(t, "80x24-long"), long+" and more", "typed, not confirmed", 1)
	refused("only the guess", rest, rest, "LAB-OK", "typed, not confirmed", 1)
	refused("no text yet", rest, ompScreen(t, "80x24-start"), "hello", "typed, not confirmed", 1)
	plain := strings.NewReplacer("\x1b[38;5;246mLAB-OK", "\x1b[39mLAB-OK").Replace(rest)
	refused("no colours", plain, plain, "hello", "colours", 0)
	refused("a list with another command first", rest, ompScreen(t, "slash-80x24"), "/help", "would run /plan-review instead", 1)
	own := strings.Replace(ompScreen(t, "slash-80x24"), "plan-review", "help", 1)
	pane := &boxPane{before: rest, after: own}
	if err := sendOmp(pane, "/help"); err != nil || len(pane.sent) != 2 {
		t.Errorf("our own command first: sent %q, error %v", pane.sent, err)
	}
	// In a turn a question can come up, so the row over the box has to stay in
	// the window.
	refused("a long text in a turn", ompScreen(t, "80x24-turn"), ompScreen(t, "80x24-long"), strings.Repeat("word ", 600)+"end3000", "too long for this window", 0)
	pane = &boxPane{before: ompScreen(t, "80x24-turn"), after: ompScreen(t, "80x24-note")}
	if err := sendOmp(pane, "please note w0q14z"); err != nil || len(pane.sent) != 2 {
		t.Errorf("a short text in a turn: sent %q, error %v", pane.sent, err)
	}
	for _, size := range []string{"80x24", "split42"} {
		question := ompScreen(t, "question-"+size)
		refused("question at "+size, question, question, "hello", "a question is open in the session", 0)
		refused("question at the Enter, "+size, rest, question, "hello", "a question is open in the session", 1)
	}
}
