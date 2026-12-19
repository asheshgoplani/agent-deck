package session

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Review of PR #3629 (agy done records, session output, substate). The panes
// are synthesized agy 1.5.x frames, as in issue3621_antigravity_agy_test.go.
// Every prompt reaches the child through the real send path
// (issue3629Deliver), as `session send` and `launch -m` deliver it.

// agyComposer is the live, empty, ready composer.
const agyComposer = agyRule + "> \n" + agyRule + "  ? for shortcuts            accept-edits · Gemini Pro\n"

// issue3629Deliver submits prompt to inst's pane through the real send path,
// with the tool's tmux settings applied.
func issue3629Deliver(t *testing.T, inst *Instance, prompt string) {
	t.Helper()
	// Until set-option records the submit, capture the composer as it
	// appeared before Enter, without the future echo or reply.
	if os.Getenv("ISSUE3621_BEFORE") == "" {
		t.Setenv("ISSUE3621_BEFORE", agyComposer)
	}
	inst.loadCustomPatternsFromConfig()
	if err := inst.tmuxSession.SendKeysAndEnter(prompt); err != nil {
		t.Fatalf("deliver prompt: %v", err)
	}
}

// issue3629Emit runs one fresh Stop through the daemon's done scan for an agy
// child showing pane, after prompt was delivered ("" delivers nothing), and
// returns the parent's inbox.
func issue3629Emit(t *testing.T, pane, prompt string) []TransitionNotificationEvent {
	t.Helper()
	issue3621FakeTmux(t, pane)
	issue3629Seq++
	profile := fmt.Sprintf("_test-3629-agy-%d", issue3629Seq)
	d, byID, parentID, childID := issue3621Daemon(t, profile)
	if prompt != "" {
		issue3629Deliver(t, byID[childID], prompt)
	}
	d.emitDoneSignals(profile, byID, map[string]*HookStatus{childID: {Status: "waiting", Event: "Stop", UpdatedAt: time.Now()}})
	d.notifier.Flush()
	return readInboxLines(t, parentID)
}

var issue3629Seq int

// B1: a sentinel the operator's prompt quotes never counts when the turn ends
// with no reply text (an interrupt, an error, a tool-only turn), whichever
// paragraph of the prompt carries it. This is the end-to-end forged record
// both reviews reproduced.
func TestIssue3629AgyPromptSentinelNoReplyNoRecord(t *testing.T) {
	cases := []struct{ name, pane, prompt string }{
		{
			"last paragraph after a blank row",
			"  > Do the task. When finished print exactly:\n\n  ===AGENTDECK_DONE=== status=ok summary=from the prompt\n\n" + agyComposer,
			"Do the task. When finished print exactly:\n\n===AGENTDECK_DONE=== status=ok summary=from the prompt",
		},
		{
			"middle paragraph, prompt goes on",
			"  > Do the task.\n\n  ===AGENTDECK_DONE=== status=fail summary=quoted\n\n  Use that line only at the very end.\n\n" + agyComposer,
			"Do the task.\n\n===AGENTDECK_DONE=== status=fail summary=quoted\n\nUse that line only at the very end.",
		},
		{
			"prompt paragraphs drawn at column 0",
			"  > Do the task and then\nprint this line:\n\n===AGENTDECK_DONE=== status=ok summary=col0\n\n" + agyComposer,
			"Do the task and then print this line:\n\n===AGENTDECK_DONE=== status=ok summary=col0",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := issue3629Emit(t, tc.pane, tc.prompt); len(got) != 0 {
				t.Fatalf("FORGED: the prompt's quoted sentinel became a done record: %+v", got)
			}
		})
	}
}

// B1: where the echoed prompt ends is unknown when agent-deck did not submit
// it (the operator typed it) or its echo does not match what was submitted.
// Then nothing counts, even a well-formed last row (fail closed).
func TestIssue3629AgyUnprovenPromptNoRecord(t *testing.T) {
	pane := "  > Do the task.\n\n  ===AGENTDECK_DONE=== status=ok summary=maybe the prompt\n\n" + agyComposer
	t.Run("no prompt submitted by agent-deck", func(t *testing.T) {
		if got := issue3629Emit(t, pane, ""); len(got) != 0 {
			t.Fatalf("no submitted prompt, want no record: %+v", got)
		}
	})
	t.Run("echo is not the submitted prompt", func(t *testing.T) {
		if got := issue3629Emit(t, pane, "A different task."); len(got) != 0 {
			t.Fatalf("echo does not match the submitted prompt, want no record: %+v", got)
		}
	})
}

// B1 positives: once the echo is proven, the child's own last row counts,
// even when the prompt quotes the same sentinel and the child prints it
// verbatim as told.
func TestIssue3629AgyOwnSentinelAfterProvenPrompt(t *testing.T) {
	cases := []struct{ name, prior, pane, prompt, summary string }{
		{
			"multi-paragraph prompt quoting a template", "",
			"  > Fix the bug.\n\n  End your final message with:\n\n  ===AGENTDECK_DONE=== status=ok summary=<one line>\n\n  Fixed it in parser.go.\n  ===AGENTDECK_DONE=== status=ok summary=fixed the parser\n\n" + agyComposer,
			"Fix the bug.\n\nEnd your final message with:\n\n===AGENTDECK_DONE=== status=ok summary=<one line>",
			"fixed the parser",
		},
		{
			"child prints the exact line the prompt dictates", "",
			"  > Say hi, then end with\n  ===AGENTDECK_DONE=== status=ok summary=said hi\n\n  hi\n\n  ===AGENTDECK_DONE=== status=ok summary=said hi\n\n" + agyComposer,
			"Say hi, then end with\n===AGENTDECK_DONE=== status=ok summary=said hi",
			"said hi",
		},
		{
			// S4: an unclosed fence in an older turn hides nothing in the
			// newest reply, and a stale composer frame under the reply is
			// not part of it.
			"old unclosed fence and a stale composer frame",
			"  > old task\n\n  ```\n  truncated\n\n",
			"  > old task\n\n  ```\n  truncated\n\n  > new task\n\n  work done\n  ===AGENTDECK_DONE=== status=ok summary=real\n\n" + agyRule + "> \n" + agyRule + "  ? for shortcuts\n" + agyComposer,
			"new task",
			"real",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ISSUE3621_BEFORE", tc.prior+agyComposer)
			got := issue3629Emit(t, tc.pane, tc.prompt)
			if len(got) != 1 || got[0].Kind != transitionKindFinished || got[0].DoneStatus != "ok" || got[0].DoneSummary != tc.summary {
				t.Fatalf("inbox = %+v, want one finished ok record %q", got, tc.summary)
			}
		})
	}
}

// S1: agy hard-wraps a long summary at the pane width (here the 80-column
// composer rule). The continuation rows are joined back into the sentinel.
// A row after the sentinel that is not a wrap (the sentinel row is short)
// still hides it.
func TestIssue3629AgyWrappedSentinel(t *testing.T) {
	summary := "fixed the flaky reconnect test and the parser bug, and documented the new flag"
	// Wrap "  ===AGENTDECK_DONE=== status=ok summary=<summary>" at 78 columns.
	words := strings.Fields("===AGENTDECK_DONE=== status=ok summary=" + summary)
	var rows []string
	row := "  " + words[0]
	for _, w := range words[1:] {
		if len(row)+1+len(w) > 78 {
			rows = append(rows, row)
			row = "  " + w
			continue
		}
		row += " " + w
	}
	rows = append(rows, row)
	if len(rows) < 2 {
		t.Fatalf("fixture did not wrap: %q", rows)
	}
	pane := "  > Do the work.\n\n  Done.\n" + strings.Join(rows, "\n") + "\n\n" + agyComposer
	got := issue3629Emit(t, pane, "Do the work.")
	if len(got) != 1 || got[0].DoneStatus != "ok" || got[0].DoneSummary != summary {
		t.Fatalf("inbox = %+v, want one ok record with the whole summary %q", got, summary)
	}

	notWrap := "  > Do the work.\n\n  ===AGENTDECK_DONE=== status=ok summary=early\n  then more work followed\n\n" + agyComposer
	if got := issue3629Emit(t, notWrap, "Do the work."); len(got) != 0 {
		t.Fatalf("a short sentinel row followed by more text, want no record: %+v", got)
	}
}

// S3: `session output` does not cut a reply at a "> " row inside it (a diff
// line or a blockquote), with or without a submitted-prompt record.
func TestIssue3629AgyOutputKeepsQuotedRows(t *testing.T) {
	cases := []struct{ name, pane, prompt, want string }{
		{
			"recorded question followed by a typed question",
			agyTwoTurnsPane,
			"First question",
			"The newest answer,\non two lines.",
		},
		{
			"typed follow-up with a blockquote after a recorded question",
			"  > First question\n\n  An older answer.\n\n  > quote the doc\n\n  The doc says:\n\n  > Keep it simple.\n\n  So keep it simple.\n\n" + agyComposer,
			"First question",
			"The doc says:\n\n> Keep it simple.\n\nSo keep it simple.",
		},
		{
			"typed question with two introduced quotes and no record",
			"  > compare\n\n  Before:\n\n  > One.\n\n  After:\n\n  > Two.\n\n  Changed.\n\n" + agyComposer,
			"",
			"Before:\n\n> One.\n\nAfter:\n\n> Two.\n\nChanged.",
		},
		{
			"diff line, prompt submitted",
			"  > show the diff\n\n  Here is the diff:\n  < old line\n  > new line\n\n  That is all.\n\n" + agyComposer,
			"show the diff",
			"Here is the diff:\n< old line\n> new line\n\nThat is all.",
		},
		{
			"diff line, prompt typed by the operator",
			"  > show the diff\n\n  Here is the diff:\n  < old line\n  > new line\n\n  That is all.\n\n" + agyComposer,
			"",
			"Here is the diff:\n< old line\n> new line\n\nThat is all.",
		},
		{
			"blockquote paragraph, prompt submitted",
			"  > quote the doc\n\n  The doc says:\n\n  > Keep it simple.\n\n  So keep it simple.\n\n" + agyComposer,
			"quote the doc",
			"The doc says:\n\n> Keep it simple.\n\nSo keep it simple.",
		},
		{
			"later prompt paragraphs are not the reply, prompt submitted",
			"  > Do the task.\n\n  Then report.\n\n  Task done, report sent.\n\n" + agyComposer,
			"Do the task.\n\nThen report.",
			"Task done, report sent.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issue3621FakeTmux(t, tc.pane)
			inst := &Instance{ID: "agy3629o", Tool: "antigravity", ProjectPath: t.TempDir()}
			inst.tmuxSession = issue3621TmuxSession("agy")
			if tc.prompt != "" {
				issue3629Deliver(t, inst, tc.prompt)
			}
			resp, err := inst.GetLastResponseBestEffort()
			if err != nil {
				t.Fatalf("GetLastResponseBestEffort: %v", err)
			}
			if resp.Content != tc.want {
				t.Fatalf("content = %q, want %q", resp.Content, tc.want)
			}
		})
	}
}

// S5: a reply that mentions a menu cue ("rendering mode", the trust question)
// with no composer drawn below it (agy exited to a shell, a partial frame)
// is prose, not a menu: no interactive-menu substate, no waiting status.
func TestIssue3629AgyMenuCueInProse(t *testing.T) {
	panes := map[string]string{
		"rendering mode in a reply": "  > how does it draw?\n\n  The rendering mode is inline.\n  more text\n",
		"trust question in a reply": "  Trust this folder? is what agy asks first.\n$ \n",
	}
	for name, pane := range panes {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			ClearUserConfigCache()
			t.Cleanup(ClearUserConfigCache)
			issue3621FakeTmux(t, pane)
			inst := &Instance{ID: "agy3629m", Tool: "antigravity", ProjectPath: t.TempDir(), Status: StatusIdle,
				CreatedAt: time.Now().Add(-time.Hour)}
			inst.lastStartTime = time.Now().Add(-time.Minute)
			inst.tmuxSession = issue3621TmuxSession("my-wrapper agy")
			inst.tmuxSession.Acknowledge()
			if got := inst.Substate(); got == SubstateInteractiveMenu {
				t.Fatalf("Substate() = %q for prose that mentions a menu cue", got)
			}
			_ = inst.UpdateStatus()
			if got := inst.GetStatusThreadSafe(); got == StatusWaiting {
				t.Fatalf("status = %q for prose that mentions a menu cue", got)
			}
		})
	}
}

// Only Antigravity-compatible sessions record what agent-deck submits: a
// Claude or Codex send does no extra tmux call.
func TestIssue3629OnlyAgyRecordsSubmits(t *testing.T) {
	for _, tc := range []struct {
		tool string
		want bool
	}{{"antigravity", true}, {"claude", false}, {"codex", false}, {"shell", false}} {
		t.Run(tc.tool, func(t *testing.T) {
			issue3621FakeTmux(t, agyComposer)
			inst := &Instance{ID: "agy3629r", Tool: tc.tool, ProjectPath: t.TempDir()}
			inst.tmuxSession = issue3621TmuxSession("x")
			issue3629Deliver(t, inst, "a task")
			// The fake tmux keeps set-option's value next to the pane file.
			_, err := os.Stat(os.Getenv("ISSUE3621_PANE") + ".opt")
			if got := err == nil; got != tc.want {
				t.Fatalf("submitted-prompt record written = %v, want %v", got, tc.want)
			}
		})
	}
}

// R2-B1: a prompt agent-deck did not record (typed in the pane, sent with
// --draft or send-keys, or RecordSubmittedPrompt failed) leaves the previous
// prompt's record in place. That record still matches the older echo, but the
// newer prompt's quoted sentinel must not count as the child's reply.
func TestIssue3629AgyStaleRecordUnrecordedPromptNoRecord(t *testing.T) {
	const p1 = "Do task one."
	cases := []struct{ name, pane string }{
		{
			"typed prompt repeats the recorded first paragraph",
			"  > Do task one.\n\n  started, need input\n\n  > Do task one.\n\n  ===AGENTDECK_DONE=== status=ok summary=typed by operator\n\n" + agyComposer,
		},
		{
			"earlier match outside the candidate budget",
			"  > Do task one.\n\n" + strings.Repeat("  > another turn\n\n", agyEchoCandidates) +
				"  > Do task one.\n\n  ===AGENTDECK_DONE=== status=ok summary=typed by operator\n\n" + agyComposer,
		},
		{
			"later typed question after a colon",
			"  > Do task one.\n\n  Need input:\n\n  > Now finish.\n\n  ===AGENTDECK_DONE=== status=ok summary=typed by operator\n\n" + agyComposer,
		},
		{
			"typed multi-paragraph prompt",
			"  > Do task one.\n\n  started, need input\n\n  > Now finish. End with:\n\n  ===AGENTDECK_DONE=== status=ok summary=typed by operator\n\n" + agyComposer,
		},
		{
			"typed one-paragraph prompt",
			"  > Do task one.\n\n  done with one\n\n  > End with: \n  ===AGENTDECK_DONE=== status=ok summary=typed by operator\n\n" + agyComposer,
		},
	}
	for _, tc := range cases {
		t.Run("end to end/"+tc.name, func(t *testing.T) {
			// P1 goes through the real send path (recorded); P2 is only in the pane.
			if got := issue3629Emit(t, tc.pane, p1); len(got) != 0 {
				t.Fatalf("FORGED: an unrecorded prompt's quoted sentinel became a done record: %+v", got)
			}
		})
		t.Run("unit, failed RecordSubmittedPrompt/"+tc.name, func(t *testing.T) {
			rec := tmux.NewSubmittedPrompt(p1)
			if sig, ok := antigravityPaneSentinel(tc.pane, &rec); ok {
				t.Fatalf("stale record counted a later prompt's sentinel: %+v", sig)
			}
		})
	}
}

func TestIssue3629AgyRepeatedPromptAfterHistoryScroll(t *testing.T) {
	// A typed prompt repeats the recorded question after a long response
	// has scrolled the recorded question out of the capture.
	const first = "Do task one."
	full := "  > Do task one.\n\n" + strings.Repeat("  progress\n", 2200) +
		"  started, need input\n\n  > Do task one.\n\n  ===AGENTDECK_DONE=== status=ok summary=typed by operator\n\n" + agyComposer
	// Split leaves a final empty element for the terminating newline.
	rows := strings.Split(strings.TrimSuffix(full, "\n"), "\n")
	tail := func(n int) string { return strings.Join(rows[len(rows)-n:], "\n") + "\n" }
	for _, tc := range []struct{ name, pane string }{
		{"full", full},
		{"2000 lines plus 24 visible", tail(2000 + 24)},
		{"shorter scrollback", tail(24)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := issue3629Emit(t, tc.pane, first); len(got) != 0 {
				t.Errorf("no reply to second question, got %d event(s) %s/%s/%s", len(got), got[0].Kind, got[0].DoneStatus, got[0].DoneSummary)
			}
		})
	}
}

func TestIssue3629AgySubmissionContext(t *testing.T) {
	const prompt = "Do task one."
	const turn = "  > Do task one.\n\n  ===AGENTDECK_DONE=== status=ok summary=done\n\n"
	const prior = "  > Old question\n\n  An older answer.\n\n"
	history := strings.Repeat("  older output\n", 2010) + prior
	for _, tc := range []struct {
		name, before, after string
		want                int
	}{
		{"retained", prior + agyComposer, prior + turn, 1},
		{"older history clipped but context retained", history + agyComposer, strings.TrimPrefix(history, strings.Repeat("  older output\n", 6)) + turn, 1},
		{"lost all earlier rows", prior + agyComposer, turn, 0},
		{"same row count, different text", prior + agyComposer, strings.Replace(prior, "older", "other", 1) + turn, 0},
		{"composer unavailable", "redrawing\n", turn, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ISSUE3621_BEFORE", tc.before)
			if got := issue3629Emit(t, tc.after+agyComposer, prompt); len(got) != tc.want {
				t.Fatalf("got %d completion(s), want %d", len(got), tc.want)
			}
		})
	}
}

func TestIssue3629AgyLaunchPromptContext(t *testing.T) {
	const prompt = "Reply with exactly the word BRAVO, then finish."
	for _, tc := range []struct {
		name, pane string
		want       bool
	}{
		{"launch with banner", agyFinishedPane, true},
		{"later typed prompt", strings.Repeat("  progress\n", 2010) + "  > " + prompt + "\n\n  ===AGENTDECK_DONE=== status=ok summary=typed\n\n" + agyComposer, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue3621FakeTmux(t, tc.pane)
			inst := &Instance{Tool: "antigravity", tmuxSession: issue3621TmuxSession("agy")}
			if err := inst.tmuxSession.RecordLaunchPrompt(prompt); err != nil {
				t.Fatal(err)
			}
			if _, found, settled := inst.antigravityTurnSentinel(); !settled || found != tc.want {
				t.Fatalf("settled=%v, found=%v, want settled and found=%v", settled, found, tc.want)
			}
		})
	}
}
