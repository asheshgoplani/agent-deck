package main

// Sixth review round of PR #3649: unframed stacked prompts whose typed
// upper row carries a foreground colour with a 40-48 or 100-107
// sub-parameter (not a background), through the real executeSend path,
// with and without --require-input-prompt. A send that reaches typing
// counts one SendKeys call.

import (
	"errors"
	"testing"
)

func TestIssue3649_Round6ForegroundParamsAreNotBackgrounds(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"fg256-45-glyph-empty", "output\n\x1b[38;5;45m❯\x1b[39m please review\n❯ \n"},
		{"fgrgb-light-grey-glyph-empty", "output\n\x1b[38;2;102;102;102m❯\x1b[39m please review\n❯ \n"},
		{"fgrgb-mention-in-text-empty", "output\n❯ please check \x1b[38;2;87;105;247m@src/main.go\x1b[39m\n❯ \n"},
		{"fg256-glyph-status-dim", "output\n\x1b[38;5;45m❯\x1b[39m please review\n❯ \x1b[2m~/proj main\x1b[0m\n"},
		{"fgrgb-glyph-hint", "output\n\x1b[38;2;102;102;102m❯\x1b[39m please review\n❯ Try \"fix lint\"\n"},
		{"plain-glyph-empty", "output\n❯ please review\n❯ \n"},
		{"plain-glyph-status-dim", "output\n❯ please review\n❯ \x1b[2m~/proj main\x1b[0m\n"},
	} {
		for _, require := range []bool{false, true} {
			t.Run(tc.name, func(t *testing.T) {
				target := &mockSendRetryTarget{panes: []string{tc.raw}, sendKeysErr: errors.New("mock transport stopped at typing boundary")}
				result, _ := executeSend(target, "claude", "send example", false, sendExecTuning{requireInputPrompt: require})
				t.Logf("%s prompt=%v delivery=%s sends=%d", tc.name, require, result.delivery, target.sendKeysCalls)
				if target.sendKeysCalls != 0 {
					t.Errorf("draft reached typing: prompt=%v delivery=%s sends=%d", require, result.delivery, target.sendKeysCalls)
				}
			})
		}
	}
}
