package send

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Kimi gets a message only while no turn runs: no text into a running one, and no
// Enter for a text that stands in the box when one has started.
func TestKimiTakesAMessageOnlyBetweenTurns(t *testing.T) {
	read := func(dir, name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	drafts, corpus := filepath.Join("testdata", "kimi_drafts"), filepath.Join("..", "tmux", "testdata", "status_corpus")
	for name, want := range map[string]string{
		"taken-at-rest": "", "taken-turn-runs": HoldTurn, "60x20-rest": "", "60x20-780": "", "80x24-600": "",
	} {
		if got := kimiHold(read(drafts, name+".txt")); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	for name, want := range map[string]string{
		"busy-generation": HoldTurn, "busy-generation-cycle-12": HoldTurn, "busy-generation-cycle-13": HoldTurn,
		"busy-generation-cycle-14": HoldTurn, "busy-retry": HoldTurn, "busy-retry-cycle-13": HoldTurn,
		"idle": "", "interrupted": "", "provider-failure": "",
	} {
		if got := InputBoxHold("kimi", read(corpus, "kimi-local-2.4.1-"+name+".txt")); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}

	const message = "please say hello"
	// screen is Kimi's pane: talk, what stands above the box, and the text in it.
	screen := func(cols int, talk, above, held string) string {
		return " ❯ run it\n\n" + talk + "\n" + above + "\n ╭" + strings.Repeat("─", cols-4) + "╮\n │ > " + held +
			strings.Repeat(" ", cols-8-len(held)) + " │\n ╰" + strings.Repeat("─", cols-4) + "╯\n lab thinking  ~/proj\n" +
			strings.Repeat(" ", cols-24) + "context: 0% (0/256k)\n"
	}
	const rest = "  Worked for 1s · done 3:08 AM"
	for name, tc := range map[string]struct {
		talk, before, after string // above the box, before the typing and from then on
		typed, enters       int
	}{
		"at rest":                    {" ● done", rest, rest, 1, 1},
		"nothing above the box":      {" ● done", "", "", 1, 1},
		"interrupted":                {"   Interrupted by user", "", "", 1, 1},
		"a spinner in an old answer": {" ● like this:\n   🌔 it turns", rest, rest, 1, 1},
		"a server connects":          {" ● done", "  ⠹ MCP server \"docs\" connecting…", rest, 1, 1},
		"waits for the model":        {"", "  🌔 · Tip: @: mention files", "  🌔 · Tip: @: mention files", 0, 0},
		"no room for the tip":        {"", "  🌔", "  🌔", 0, 0},
		"a tip of two rows":          {"", "  🌑 · Tip: /sessions to browse and resume earlier\n  sessions", "", 0, 0},
		"thinks":                     {"", "  ⠹ Working for 3s · Tip: @: mention files", "", 0, 0},
		"makes room":                 {"", "  ⠹ Compacting…", "", 0, 0},
		"messages wait below it":     {"", "  🌔 · Tip: x\n ❯ another\n   ↑ to edit · ctrl-s to steer immediately", "", 0, 0},
		"a hook ran for the message": {" ● UserPromptSubmit hook\n\n   (empty)", "", "", 0, 0},
		"a turn starts":              {" ● done", rest, "  🌔 · Tip: @: mention files", 1, 0},
		"a turn starts, thinks":      {" ● done", rest, "  ⠹ Working…", 1, 0},
	} {
		for _, cols := range []int{60, 80} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var since time.Time
				p := &flipPane{frame: func(typed string) string {
					if typed == "" {
						return screen(cols, tc.talk, tc.before, "")
					}
					if since.IsZero() {
						since = time.Now()
					}
					if time.Since(since) < 300*time.Millisecond { // the turn starts a little later
						return screen(cols, tc.talk, tc.before, message)
					}
					return screen(cols, tc.talk, tc.after, message)
				}}
				err := Gated(p, "kimi").SetEchoWait(2 * time.Second).SendKeysAndEnter(message)
				if p.enters != tc.enters || len(p.typed) != tc.typed || (err == nil) != (tc.enters == 1) {
					t.Fatalf("typed %d times, %d Enters, %v; want %d and %d", len(p.typed), p.enters, err, tc.typed, tc.enters)
				}
				if tc.typed == 0 && err.Error() != HeldError("kimi", HoldTurn).Error() {
					t.Errorf("the refusal reads %q", err)
				}
			})
		}
	}
}
