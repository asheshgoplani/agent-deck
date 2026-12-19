package session

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func TestIssue3629TurnBoundaries(t *testing.T) {
	const task = "Do task one."
	const echo = "  > Do task one.\n\n"
	const done = "  ===AGENTDECK_DONE=== status=ok summary=finished\n"
	const old = echo + "  Older answer.\n" + agyComposer
	const draft = agyRule + "> unsubmitted\n\n" + done + agyRule + "  ? for shortcuts\n"
	const quote = "  The doc says:\n\n  > Keep it simple.\n\n  So keep it simple.\n"
	for _, tc := range []struct {
		name, body, want string
	}{
		{"typed after redraw", old + "  > Next task\n\n  Latest answer.\n", "Latest answer."},
		{"typed with quote", old + "  > Next task\n\n" + quote, "The doc says:\n\n> Keep it simple.\n\nSo keep it simple."},
		{"footer text in reply", echo + "  Try ? for shortcuts here.\n  >\n  ─────\n", "Try ? for shortcuts here.\n>\n─────"},
		{"prose after redraw", old + "  Try Press up to edit queued messages here.\n", "Older answer.\n\nTry Press up to edit queued messages here."},
		{"stale draft", echo + "  Latest answer.\n" + draft, "Latest answer."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := tmux.NewSubmittedPrompt(task)
			got, ok := parseAntigravityReply(tc.body+agyComposer, &rec)
			if !ok || got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIssue3629TurnCompletion(t *testing.T) {
	const echo = "  > Do task one.\n\n"
	const done = "  ===AGENTDECK_DONE=== status=ok summary=finished\n"
	const old = echo + "  Older answer.\n" + agyComposer
	const draft = agyRule + "> unsubmitted\n\n" + done + agyRule + "  ? for shortcuts\n"
	for _, tc := range []struct {
		name, body, composer, summary string
	}{
		{"typed after redraw", old + "  > Next task\n\n" + done, agyComposer, ""},
		{"repeated after redraw", old + echo + done, agyComposer, ""},
		{"typed quotes queue hint after redraw", old + "  > Explain Press up to edit queued messages\n\n" + done, agyComposer, ""},
		{"typed mentions footer", echo + "  Waiting.\n\n  > Explain ? for shortcuts\n\n" + done, agyComposer, ""},
		{"prose follows sentinel", echo + done + "  Try ? for shortcuts here.\n", agyComposer, ""},
		{"stale draft quotes sentinel", echo + "  Older answer.\n" + draft, agyComposer, ""},
		{"live draft", echo + done, draft, ""},
		{"later question still drawing", echo + done, agyComposer + "  > Try again\n", ""},
		{"fenced tool output", echo + "  ```console\n" + done, agyComposer, ""},
		{"stale draft after final line", echo + done + draft, agyComposer, "finished"},
		{"long inline diff", echo + "  diff:\n" + strings.Repeat("  > added line\n", 70) + done, agyComposer, "finished"},
		{"wide wrap", echo + "  ===AGENTDECK_DONE=== status=ok summary=" + strings.Repeat("界", 18) + "\n  finished\n", agyComposer, strings.Repeat("界", 18) + " finished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := issue3629Emit(t, tc.body+tc.composer, "Do task one.")
			if tc.summary == "" && len(got) == 0 {
				return
			}
			if tc.summary == "" || len(got) != 1 || got[0].DoneSummary != tc.summary {
				t.Errorf("got %d records, want summary %q (empty means no record)", len(got), tc.summary)
			}
		})
	}
}

// Both footer layouts are supported by internal/tmux/antigravity_queued_test.go.
func TestIssue3629RedrawAfterQueue(t *testing.T) {
	const old = "  > Task one\n\n  Waiting for input.\n"
	const next = "  > Task two\n\n  Latest answer.\n"
	const end = "  ===AGENTDECK_DONE=== status=ok summary=printed example\n"
	const hint = "Press up to edit queued messages"
	for _, tc := range []struct{ name, extra string }{
		{"no hint", ""},
		{"inline hint", " · " + hint},
		{"second row", "\n  " + hint},
		{"padded hint", "\n\n  " + hint + "    Gemini Pro · 18% ctx"},
		{"styled hint", "\n  \x1b[2mpress up to edit queued messages\x1b[0m"},
		{"busy and queued", "\n  esc to interrupt\n  " + hint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := agyRule + "> \n" + agyRule + "  ? for shortcuts" + tc.extra + "\n"
			rec := tmux.NewSubmittedPrompt("Task one")
			got, ok := parseAntigravityReply(old+frame+next+agyComposer, &rec)
			if !ok || got != "Latest answer." {
				t.Errorf("latest reply = %q want Latest answer.", got)
			}
			pane := old + frame + "  > Task two. Print this example:\n\n" + end + agyComposer
			if records := issue3629Emit(t, pane, "Task one"); len(records) > 0 {
				t.Errorf("no answer after typed follow-up, received %d %s/%s/%s", len(records), records[0].Kind, records[0].DoneStatus, records[0].DoneSummary)
			}
		})
	}
}
