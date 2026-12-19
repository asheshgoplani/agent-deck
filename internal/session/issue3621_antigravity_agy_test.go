package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issues #3621, #3623 and #3624 (reported by Tarek Rached): Antigravity (agy)
// sessions had no reader for their last reply, so a child's completion
// sentinel never became a done record (#3621) and `session output` returned
// the composer footer (#3623); and no substate for an empty composer or the
// workspace-trust menu (#3624). The panes below are synthesized in the shape
// of agy 1.5.x (same frame as the antigravity_queued_test.go fixtures): the
// transcript, then the ruled composer, then the "? for shortcuts" footer.

const (
	agyRule = "────────────────────────────────────────────────────────────────────────────────\n"

	// agyFinishedPane is a child that answered its task and printed its
	// completion sentinel, now back at an empty composer.
	agyFinishedPane = "  Antigravity CLI v1.5.30 · Gemini Pro\n" +
		"\n" +
		"  > Reply with exactly the word BRAVO, then finish.\n" +
		"\n" +
		"  BRAVO\n" +
		"  ===AGENTDECK_DONE=== status=ok summary=Replied with BRAVO\n" +
		"\n" +
		agyRule +
		"> \n" +
		agyRule +
		"  ? for shortcuts            accept-edits · Gemini Pro\n"

	// agyTwoTurnsPane has an older turn above the newest one: only the newest
	// reply is the last response.
	agyTwoTurnsPane = "  > First question\n" +
		"\n" +
		"  An older answer.\n" +
		"\n" +
		"  > Second question\n" +
		"\n" +
		"  The newest answer,\n" +
		"  on two lines.\n" +
		"\n" +
		agyRule +
		"> \n" +
		agyRule +
		"  ? for shortcuts            accept-edits · Gemini Pro\n"

	// agyPromptQuotesSentinelPane: the operator's prompt carries a sentinel
	// line, the reply does not. The prompt is not the child's own line.
	agyPromptQuotesSentinelPane = "  > Work on the task. When done print:\n" +
		"===AGENTDECK_DONE=== status=ok summary=from the prompt\n" +
		"\n" +
		"  Still working on it; not finished yet.\n" +
		"\n" +
		agyRule +
		"> \n" +
		agyRule +
		"  ? for shortcuts            accept-edits · Gemini Pro\n"

	// agyDraftPane: the composer holds an operator draft.
	agyDraftPane = "  > Reply with BRAVO\n" +
		"\n" +
		"  BRAVO\n" +
		"\n" +
		agyRule +
		"> and now the next thing\n" +
		agyRule +
		"  ? for shortcuts            accept-edits · Gemini Pro\n"

	// agyBusyPane: a turn is running.
	agyBusyPane = "  > Run the tests\n" +
		"\n" +
		"  Running go test ./...\n" +
		agyRule +
		"> \n" +
		agyRule +
		"  esc to cancel            accept-edits · Gemini Pro\n"

	// agyTrustMenuPane: agy's first-run workspace-trust menu.
	agyTrustMenuPane = "  Antigravity CLI v1.5.30\n" +
		"\n" +
		"  Do you trust the contents of this project?\n" +
		"  > 1. Yes, trust this folder\n" +
		"    2. No, exit\n"

	// agyTrustUnderStaleComposerPane: inline redraw left an old composer
	// above the trust menu.
	agyTrustUnderStaleComposerPane = agyRule +
		"> \n" +
		agyRule +
		"  ? for shortcuts\n" +
		"  Trust this folder?\n" +
		"  > Yes\n" +
		"    No\n"
)

// issue3621FakeTmux puts a tmux on PATH whose capture-pane prints the file
// named by $ISSUE3621_PANE, so the real capture and parsing run with no tmux
// server (the issue3483FakeTmux pattern). set-option stores its last argument
// (the submitted-prompt record) in $ISSUE3621_PANE.opt and show-options
// prints it back; send-keys, load-buffer and paste-buffer succeed.
func issue3621FakeTmux(t *testing.T, pane string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
for last; do :; done
for arg in "$@"; do
 case "$arg" in
 has-session|send-keys|paste-buffer) exit 0 ;;
 load-buffer) cat >/dev/null; exit 0 ;;
 list-panes|display-message) printf '0\n'; exit 0 ;;
 capture-pane)
   if [ -n "$ISSUE3621_BEFORE" ] && [ ! -f "$ISSUE3621_PANE.opt" ]; then
     printf '%s' "$ISSUE3621_BEFORE"
   else
     cat "$ISSUE3621_PANE"
   fi
   exit 0 ;;
 set-option) printf '%s\n' "$last" > "$ISSUE3621_PANE.opt"; exit 0 ;;
 show-options) cat "$ISSUE3621_PANE.opt" 2>/dev/null; exit 0 ;;
 esac
done
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	file := filepath.Join(dir, "pane.txt")
	if err := os.WriteFile(file, []byte(pane), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ISSUE3621_PANE", file)
}

var issue3621Seq int

func issue3621TmuxSession(command string) *tmux.Session {
	issue3621Seq++
	return &tmux.Session{Name: fmt.Sprintf("agentdeck_issue3621_%d", issue3621Seq), Command: command, SocketName: "issue3621"}
}

// #3623: `session output` for an agy session returns the last reply, not the
// composer footer, and never the operator's prompt or an older turn.
func TestIssue3623AntigravityOutputIsLastReply(t *testing.T) {
	cases := []struct {
		name, pane, want string
	}{
		{"finished turn", agyFinishedPane, "BRAVO\n===AGENTDECK_DONE=== status=ok summary=Replied with BRAVO"},
		{"newest of two turns", agyTwoTurnsPane, "The newest answer,\non two lines."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issue3621FakeTmux(t, tc.pane)
			inst := &Instance{ID: "agy3623", Tool: "antigravity", ProjectPath: t.TempDir()}
			// A wrapper command around agy, as in the report.
			inst.tmuxSession = issue3621TmuxSession("my-wrapper agy --model gemini-3-pro")
			resp, err := inst.GetLastResponseBestEffort()
			if err != nil {
				t.Fatalf("GetLastResponseBestEffort: %v", err)
			}
			if resp.Content != tc.want {
				t.Fatalf("content = %q, want %q", resp.Content, tc.want)
			}
			for _, bad := range []string{"? for shortcuts", "────", "Reply with exactly", "question"} {
				if strings.Contains(resp.Content, bad) {
					t.Fatalf("content %q carries %q", resp.Content, bad)
				}
			}
		})
	}
}

// issue3621Daemon seeds a Claude parent and an Antigravity child and returns
// the daemon and the loaded instances, the child wired to the fake pane.
func issue3621Daemon(t *testing.T, profile string) (*TransitionDaemon, map[string]*Instance, string, string) {
	t.Helper()
	parentID, childID := seedDoneParentChild(t, profile)
	storage, err := NewStorageWithProfile(profile)
	if err != nil {
		t.Fatalf("storage: %v", err)
	}
	if err := func() error {
		instances, _, err := storage.LoadWithGroups()
		if err != nil {
			return err
		}
		for _, inst := range instances {
			if inst.ID == childID {
				inst.Tool = "antigravity"
			}
		}
		return storage.SaveWithGroups(instances, nil)
	}(); err != nil {
		t.Fatalf("make child antigravity: %v", err)
	}
	instances, _, err := storage.LoadWithGroups()
	storage.Close()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	byID := map[string]*Instance{}
	for _, inst := range instances {
		byID[inst.ID] = inst
	}
	byID[childID].tmuxSession = issue3621TmuxSession("agy")
	d := NewTransitionDaemon()
	t.Cleanup(d.notifier.Close)
	return d, byID, parentID, childID
}

// #3621: an Antigravity child's Stop hook carries no Claude transcript; the
// sentinel at the end of its reply still becomes one finished record.
func TestIssue3621AntigravityStopSentinelBecomesDoneRecord(t *testing.T) {
	issue3621FakeTmux(t, agyFinishedPane)
	t.Setenv("ISSUE3621_BEFORE", "  Antigravity CLI v1.5.30 · Gemini Pro\n\n"+agyComposer)
	d, byID, parentID, childID := issue3621Daemon(t, "_test-3621-agy-done")
	issue3629Deliver(t, byID[childID], "Reply with exactly the word BRAVO, then finish.")
	hs := map[string]*HookStatus{childID: {Status: "waiting", Event: "Stop", UpdatedAt: time.Now()}}

	d.emitDoneSignals("_test-3621-agy-done", byID, hs)
	d.notifier.Flush()
	got := readInboxLines(t, parentID)
	if len(got) != 1 {
		t.Fatalf("parent inbox has %d records, want 1 finished record: %+v", len(got), got)
	}
	if got[0].Kind != transitionKindFinished || got[0].DoneStatus != "ok" || got[0].DoneSummary != "Replied with BRAVO" {
		t.Fatalf("record = kind %q status %q summary %q, want finished/ok/%q",
			got[0].Kind, got[0].DoneStatus, got[0].DoneSummary, "Replied with BRAVO")
	}

	// The same Stop read again is not a second completion.
	d.emitDoneSignals("_test-3621-agy-done", byID, hs)
	d.notifier.Flush()
	if got := readInboxLines(t, parentID); len(got) != 1 {
		t.Fatalf("re-poll of the same Stop: inbox has %d records, want 1", len(got))
	}
}

// #3621: a quoted line in the reply just before the sentinel does not hide
// it (agy echoes prompts with the same ">" marker).
func TestIssue3621AntigravitySentinelAfterQuotedLine(t *testing.T) {
	issue3621FakeTmux(t, "  > Q\n\n  Summary of the doc:\n  > quoted doc line\n\n  ===AGENTDECK_DONE=== status=fail summary=doc missing\n\n"+
		agyRule+"> \n"+agyRule+"  ? for shortcuts\n")
	d, byID, parentID, childID := issue3621Daemon(t, "_test-3621-agy-quote")
	issue3629Deliver(t, byID[childID], "Q")
	d.emitDoneSignals("_test-3621-agy-quote", byID, map[string]*HookStatus{childID: {Status: "waiting", Event: "Stop", UpdatedAt: time.Now()}})
	d.notifier.Flush()
	got := readInboxLines(t, parentID)
	if len(got) != 1 || got[0].DoneStatus != "fail" || got[0].DoneSummary != "doc missing" {
		t.Fatalf("inbox = %+v, want one fail record %q", got, "doc missing")
	}
}

// #3621 negatives: a sentinel in the operator's prompt, a turn still running,
// or a non-Stop event never produce a done record.
func TestIssue3621AntigravityNoDoneWithoutOwnSentinel(t *testing.T) {
	cases := []struct {
		name, pane, prompt, event string
	}{
		{"sentinel only in the prompt", agyPromptQuotesSentinelPane, "Work on the task. When done print:\n===AGENTDECK_DONE=== status=ok summary=from the prompt", "Stop"},
		{"turn still running", strings.Replace(agyFinishedPane, "? for shortcuts", "esc to cancel", 1), "Reply with exactly the word BRAVO, then finish.", "Stop"},
		{"session start, not a turn end", agyFinishedPane, "Reply with exactly the word BRAVO, then finish.", "SessionStart"},
		{"sentinel in a later paragraph of the prompt", "  > Do the task.\n\n  ===AGENTDECK_DONE=== status=ok summary=from prompt\n\n  Still working, not done.\n\n" + agyRule + "> \n" + agyRule + "  ? for shortcuts\n", "Do the task.\n\n===AGENTDECK_DONE=== status=ok summary=from prompt", "Stop"},
		{"prompt is the last row, no reply yet", "  > Do the task and print\n  ===AGENTDECK_DONE=== status=ok summary=from prompt\n\n" + agyRule + "> \n" + agyRule + "  ? for shortcuts\n", "Do the task and print ===AGENTDECK_DONE=== status=ok summary=from prompt", "Stop"},
		{"sentinel inside an unclosed code fence", "  > Show the format\n\n  ```\n  ===AGENTDECK_DONE=== status=ok summary=example\n\n" + agyRule + "> \n" + agyRule + "  ? for shortcuts\n", "Show the format", "Stop"},
		{"sentinel not the last row", "  > Task\n\n  ===AGENTDECK_DONE=== status=ok summary=early\n  but then more work followed\n\n" + agyRule + "> \n" + agyRule + "  ? for shortcuts\n", "Task", "Stop"},
	}
	for n, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issue3621FakeTmux(t, tc.pane)
			profile := fmt.Sprintf("_test-3621-agy-neg-%d", n)
			d, byID, parentID, childID := issue3621Daemon(t, profile)
			issue3629Deliver(t, byID[childID], tc.prompt)
			d.emitDoneSignals(profile, byID, map[string]*HookStatus{childID: {Status: "waiting", Event: tc.event, UpdatedAt: time.Now()}})
			d.notifier.Flush()
			if got := readInboxLines(t, parentID); len(got) != 0 {
				t.Fatalf("parent inbox has %d records, want none: %+v", len(got), got)
			}
		})
	}
}

// #3624: an agy pane at its empty composer reads idle-at-empty-prompt; the
// workspace-trust menu reads interactive-menu; a draft or a running turn is
// neither.
func TestIssue3624AntigravitySubstate(t *testing.T) {
	cases := []struct {
		name, command, pane string
		want                Substate
	}{
		{"empty composer", "agy", agyFinishedPane, SubstateIdleAtEmptyPrompt},
		{"empty composer under a wrapper", "my-wrapper agy --model gemini-3-pro", agyFinishedPane, SubstateIdleAtEmptyPrompt},
		{"workspace-trust menu", "agy", agyTrustMenuPane, SubstateInteractiveMenu},
		{"trust menu under a stale composer", "agy", agyTrustUnderStaleComposerPane, SubstateInteractiveMenu},
		{"operator draft", "agy", agyDraftPane, SubstateNone},
		{"running turn", "agy", agyBusyPane, SubstateNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issue3621FakeTmux(t, tc.pane)
			inst := &Instance{ID: "agy3624", Tool: "antigravity", ProjectPath: t.TempDir(), Status: StatusWaiting}
			inst.tmuxSession = issue3621TmuxSession(tc.command)
			if got := inst.Substate(); got != tc.want {
				t.Fatalf("Substate() = %q, want %q", got, tc.want)
			}
		})
	}
}

// #3624: an agy session the operator has already seen still reads waiting,
// not idle, while its workspace-trust menu is on screen, whether the status
// comes from a fresh hook or from the pane. At the empty composer it still
// settles to idle as before.
func TestIssue3624AntigravityTrustMenuReadsWaiting(t *testing.T) {
	cases := []struct {
		name, pane string
		hook       bool
		want       Status
	}{
		{"menu, fresh SessionStart hook", agyTrustMenuPane, true, StatusWaiting},
		{"menu, pane only", agyTrustMenuPane, false, StatusWaiting},
		{"empty composer, fresh Stop hook", agyFinishedPane, true, StatusIdle},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			ClearUserConfigCache()
			t.Cleanup(ClearUserConfigCache)
			issue3621FakeTmux(t, tc.pane)
			inst := &Instance{ID: "agy3624s", Tool: "antigravity", ProjectPath: t.TempDir(), Status: StatusIdle,
				CreatedAt: time.Now().Add(-time.Hour)}
			inst.lastStartTime = time.Now().Add(-time.Minute)
			inst.tmuxSession = issue3621TmuxSession("agy")
			inst.tmuxSession.Acknowledge()
			if tc.hook {
				event := "SessionStart"
				if tc.pane == agyFinishedPane {
					event = "Stop"
				}
				inst.hookStatus, inst.hookEvent, inst.hookLastUpdate = "waiting", event, time.Now()
			}
			_ = inst.UpdateStatus()
			if got := inst.GetStatusThreadSafe(); got != tc.want {
				t.Fatalf("status = %q, want %q", got, tc.want)
			}
		})
	}
}
