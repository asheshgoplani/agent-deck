package session

import (
	"strings"
	"testing"
)

// Codex review finding 5: the recovery's first Enter accepted the body
// anywhere in the capture. It needs the composer itself to hold the body: a
// menu or transcript that echoes it is not the composer.
func TestConductorRecoveryFirstEnter_NeedsBodyInComposer(t *testing.T) {
	const body = "[CONDUCTOR RECOVERY] Run one bounded recovery turn. Recovery token: abc123."
	rule := strings.Repeat("─", 40)
	composer := func(in string) string {
		return "prior output\n" + rule + "\n❯ " + in + "\n" + rule + "\n  ? for shortcuts\n"
	}
	check := recoveryFirstEnterCheck(body)
	if ok, err := check(composer(body), nil); !ok {
		t.Fatalf("composer holding the body refused: %v", err)
	}
	for name, frame := range map[string]string{
		"body echoed in transcript, composer empty": "⏺ " + body + "\n" + composer(""),
		"body echoed above a menu":                  "⏺ " + body + "\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n",
	} {
		if ok, _ := check(frame, nil); ok {
			t.Fatalf("%s: first Enter allowed", name)
		}
	}
}
