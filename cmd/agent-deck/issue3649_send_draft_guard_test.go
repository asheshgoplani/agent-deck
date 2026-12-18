package main

import (
	"errors"
	"testing"
)

// Issue #3643 / PR #3649 review: every draft layout must stop executeSend
// before the typing transport is touched. The mock transport fails at the
// typing call, so a send that reaches it counts one SendKeys call.
func TestIssue3649_DraftLayoutsNeverReachTyping(t *testing.T) {
	const grey = "\x1b[38;5;240m"
	const normal = "\x1b[39m"
	const paste = "[Pasted text #1 +3 lines]"
	const image = "[Image #1]"
	const cursor = "\x1b[7m \x1b[0m"
	for _, tc := range []struct{ name, tool, raw string }{
		{"plain", "claude", claudeComposer("please check 界" + cursor)},
		{"chip-same-row", "claude", claudeComposer(grey + paste + normal + " please check 界" + cursor)},
		{"chip-next-row", "claude", claudeComposer(grey + paste + normal + "\n  please check 界" + cursor)},
		{"image-next-row", "claude", claudeComposer("\x1b[38;2;136;136;136m" + image + normal + "\n  please check 界" + cursor)},
		{"chip-only", "claude", claudeComposer(grey + paste + normal + cursor)},
		{"image-only", "claude", claudeComposer(grey + image + normal + cursor)},
		{"wide-first-then-chip", "claude", claudeComposer("界 " + grey + paste + normal + cursor)},
		{"inverse-first-then-chip", "claude", claudeComposer("\x1b[7ma\x1b[0m " + grey + image + normal)},
		{"codex-next-row", "codex", "› " + grey + paste + normal + "\n  operator draft\n\n  gpt-6 · project\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := &mockSendRetryTarget{panes: []string{tc.raw}, sendKeysErr: errors.New("mock transport stopped at typing boundary")}
			result, _ := executeSend(target, tc.tool, "send example", false, sendExecTuning{})
			if target.sendKeysCalls != 0 || result.delivery != deliveryComposerBlocked {
				t.Errorf("draft must block before typing: delivery=%s sends=%d", result.delivery, target.sendKeysCalls)
			}
		})
	}
}
