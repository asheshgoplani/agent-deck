package main

import (
	"bytes"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Round-2 regression tests for issue #1855 on the launch recovery path.
//
// verifyPromptConsumedAfterLaunch is the v1.7.64 safety net for the
// welcome-screen race where claude eats the initial Enter of
// `agent-deck launch -m "…" --no-wait`. It exists because the first-layer
// budget on the launch path is only 8×150ms — far too short to observe that
// race on a cold start with MCPs.
//
// The #1855 transport change frames every multi-line body as a bracketed
// paste, so claude collapses the launch prompt behind a "[Pasted text …]"
// marker as its NORMAL delivered form. The recovery pass built its #1777
// attribution gate with no provenance:
//
//	attrib := send.EnterAttribution{Message: message}   // OwnPasteMarker false
//
// so the gate read agent-deck's own collapse as a foreign draft and withheld
// the one retry this function exists to make — permanently, for the common
// multi-line prompt shape. The caller had the provenance all along
// (launchPromptSendOptions, launch_cmd.go) and simply did not pass it.
//
// Second half of the fix: when the composer holds our own marker the body has
// already arrived and only the Enter was lost, so the recovery must be a BARE
// Enter. Retyping the message would append a second copy of the prompt behind
// the marker and submit both.

// paneMarkerComposer renders a composer whose input line holds claude's
// collapsed-paste marker — the delivered-but-unsubmitted shape of a framed
// multi-line launch prompt.
func paneMarkerComposer() string {
	div := strings.Repeat("─", 25)
	return "welcome to claude\n" + div + "\n❯ [Pasted text #1 +3 lines]\n" + div + "\n"
}

// multiLineLaunchPrompt is the shape of every real `launch -m` prompt once the
// completion-sentinel instruction is appended.
const multiLineLaunchPrompt = "/superpowers:writing-skills\n" +
	"Write a skill for seeded data.\n\n## Final step\nPrint the sentinel when done."

// TestLaunchPromptCheckPressesNoKey: the launch prompt got its one Enter with the
// send; the check after it only looks, whatever the input box shows, and warns.
func TestLaunchPromptCheckPressesNoKey(t *testing.T) {
	const prompt = "explain the transport fork in detail"
	for name, tc := range map[string]struct{ message, pane string }{
		"paste label": {multiLineLaunchPrompt, paneMarkerComposer()},
		"plain text":  {prompt, paneUnsent(prompt)},
		"other text":  {prompt, paneUnsent("a person's own words")},
		"no box":      {prompt, "Starting Claude Code…\n"},
	} {
		t.Run(name, func(t *testing.T) {
			mock := &mockSendRetryTarget{panes: []string{tc.pane}}
			var warn bytes.Buffer
			verifyPromptConsumedAfterLaunch(mock, tc.message, 5*time.Millisecond, time.Millisecond, &warn)
			if enters, typed := atomic.LoadInt32(&mock.sendEnterCalls), atomic.LoadInt32(&mock.sendKeysCalls); enters != 0 || typed != 0 {
				t.Errorf("%d Enters and %d messages typed, want none", enters, typed)
			}
			if !strings.Contains(warn.String(), "Look at the session before you send it again") {
				t.Errorf("warning = %q", warn.String())
			}
		})
	}
}
