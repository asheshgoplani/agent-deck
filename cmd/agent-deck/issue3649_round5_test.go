package main

// Fifth review round of PR #3649: unframed Claude panes with a prompt-shaped
// row directly above the prompt, through the real executeSend path, with
// and without --require-input-prompt. The mock transport fails at the
// typing call, so a send that reaches typing counts one SendKeys call.

import (
	"errors"
	"strings"
	"testing"
)

func TestIssue3649_Round5StackedPromptsNeverReachTyping(t *testing.T) {
	const cur = "\x1b[7m \x1b[0m"
	const grey = "\x1b[38;5;240m"
	const reset = "\x1b[0m"
	bottom := "\n" + strings.Repeat("─", 40) + "\n  auto mode on\n"
	for _, tc := range []struct{ name, tool, raw string }{
		{"un2-empty-then-typed-row", "claude", "output\n❯ earlier line\n❯ \n  my typed draft continues here\n"},
		{"un2-hint-then-typed-paragraph", "claude", "output\n❯ earlier line\n❯ Try \"fix lint\"\n\n  and then my own words\n"},
		{"un2-hint-then-chip-row", "claude", "output\n❯ earlier line\n❯ Try \"fix lint\"\n  " + grey + "[Pasted text #1 +3 lines]" + reset + "\n"},
		{"un2-hint-end-cursor", "claude", "output\n❯ earlier line\n❯ Try \"fix lint\"" + cur + "\n"},
		{"un2-queued-then-typed", "claude", "output\n❯ earlier line\n❯ Press up to edit queued messages\n\n  typed below\n"},
		{"un2-empty-then-typed-bottom-rule", "claude", "❯ earlier line\n❯ \n  my typed draft" + bottom},
		{"un2-hint-cursor-bottom-rule", "claude", "❯ earlier line\n❯ Try \"fix lint\"" + cur + bottom},
		{"un1-empty-then-typed-row", "claude", "output\n❯ \n  my typed draft continues here\n"},
		{"status-under-draft", "claude", "output\n❯ please review\n❯ \x1b[2m~/proj main" + reset + "\n"},
		{"pfx-bold-red-split", "claude", claudeComposer("") + ""},
	} {
		if tc.name == "pfx-bold-red-split" {
			tc.raw = strings.Replace(tc.raw, "❯ ", "\x1b[1m\x1b[31m❯ 界"+grey+"notes"+reset, 1)
		}
		for _, require := range []bool{false, true} {
			t.Run(tc.name, func(t *testing.T) {
				target := &mockSendRetryTarget{panes: []string{tc.raw}, sendKeysErr: errors.New("mock transport stopped at typing boundary")}
				result, _ := executeSend(target, tc.tool, "send example", false, sendExecTuning{requireInputPrompt: require})
				t.Logf("%s prompt=%v delivery=%s sends=%d", tc.name, require, result.delivery, target.sendKeysCalls)
				if target.sendKeysCalls != 0 {
					t.Errorf("draft reached typing: prompt=%v delivery=%s sends=%d", require, result.delivery, target.sendKeysCalls)
				}
			})
		}
	}
}
