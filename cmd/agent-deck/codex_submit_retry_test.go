package main

import (
	"errors"
	"testing"
)

// Codex gets no key after the message's Enter, whatever its box shows, also with
// AGENTDECK_CODEX_SUBMIT_RETRY, which once asked for one more.
func TestCodexArrivalCheckPressesNoKey(t *testing.T) {
	const message = "Refresh the current project status and save the evidence."
	for _, setting := range []string{"", "1"} {
		t.Setenv("AGENTDECK_CODEX_SUBMIT_RETRY", setting)
		for name, tc := range map[string]struct {
			tool, pane   string
			captureError error
			delivery     string
		}{
			"our text":             {"codex", issue2536CodexDraft(message), nil, deliveryUnverified},
			"foreign draft":        {"codex", issue2536CodexDraft("My unfinished user draft"), nil, ""},
			"foreign continuation": {"codex", issue2536CodexDraft(message + " plus my new instruction"), nil, ""},
			"empty composer":       {"codex", issue2536CodexEmpty(), nil, ""},
			"approval":             {"codex", "Would you like to run this command?\n› 1. Yes, proceed (y)\n  2. No\nPress enter to confirm or esc to cancel", nil, ""},
			"unreadable":           {"codex", "", errors.New("capture failed"), ""},
			"other harness":        {"gemini", issue2536CodexDraft(message), nil, ""},
		} {
			target := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{tc.pane}, paneErrs: []error{tc.captureError}}
			delivery, err := verifyContentArrival(target, message, sendRetryOptions{tool: tc.tool, maxRetries: 3}, sendArrivalBaseline{paneOK: true, statusOK: true}, false)
			if target.sendEnterCalls != 0 || target.sendKeysCalls != 0 || target.sendCtrlCCalls != 0 {
				t.Errorf("%s, setting %q: got a key", name, setting)
			}
			if tc.delivery != "" && (delivery != tc.delivery || !errors.Is(err, errEnterNotConfirmed)) {
				t.Errorf("%s: %s, %v; want %s, %v", name, delivery, err, tc.delivery, errEnterNotConfirmed)
			}
		}
	}
}
