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

// The second review of PR #3649 tried 29 more layouts: prompt glyphs inside
// the draft, a line break right after the prompt with or without a frame,
// chips split across rows, cursors inside styled text, a hint-shaped first
// paragraph, and Codex drafts whose rows sit next to a one- or two-row
// footer. Every one holds operator input and must block before typing.
func TestIssue3649_ReviewLayoutsNeverReachTyping(t *testing.T) {
	const grey = "\x1b[38;5;240m"
	const rgb = "\x1b[38;2;130;134;132m"
	const dim = "\x1b[2m"
	const reset = "\x1b[0m"
	const end = "\x1b[7m " + reset
	const paste = "[Pasted text #4 +8 lines]"
	const image = "[Image #7]"
	const old = "\n  gpt-6-sol · /work/sb · Context 100% left\n"
	const one = "\n" + old
	const two = "\n\n  GPT-6.1 Terra low Fast · ~/work/proj\n  ← for agents · ? for shortcuts\n"
	const title = "› Ask Codex to do anything"
	const token = "› " + grey + "token" + reset
	const afterGap = "\n\n  keep my draft 界"
	for _, tc := range []struct{ name, tool, raw string }{
		{"framed-break-plain", "claude", claudeComposer("\n  operator draft 界" + end)},
		{"unframed-break-plain", "claude", "❯ \n  operator draft 界" + end + "\n"},
		{"unframed-break-image", "claude", "❯ \n  " + grey + image + reset + end + "\n"},
		{"unframed-chip-mixed", "claude", "❯ " + grey + paste + reset + "\n  note 🏠" + end + "\n"},
		{"framed-chip-split", "claude", claudeComposer(grey + "[Pas\n  ted Content #1 +4 lines]" + reset)},
		{"framed-image-split", "claude", claudeComposer(dim + "[Im\n  age #5]" + reset)},
		{"framed-cursor-middle", "claude", claudeComposer(rgb + "doc\x1b[7m界" + reset + dim + "more" + reset)},
		{"framed-cursor-start", "claude", claudeComposer("\x1b[7m界" + reset + "word" + end)},
		{"framed-mixed-cursor", "claude", claudeComposer(grey + "read " + reset + dim + "later" + reset + end)},
		{"framed-second-marker-plain", "claude", claudeComposer("first line\n  ❯ last line" + end)},
		{"framed-second-marker-grey", "claude", claudeComposer("first line\n  ❯ " + grey + "last line" + reset)},
		{"framed-second-marker-chip", "claude", claudeComposer(grey + paste + reset + "\n  › " + rgb + "last line" + reset)},
		{"framed-second-marker-middle", "claude", claudeComposer("first line\n  quoted ❯ " + grey + "last line" + reset)},
		{"framed-placeholder-break", "claude", claudeComposer("Try \"a change\"" + afterGap + end)},
		{"framed-placeholder-break-quoted", "claude", claudeComposer("Try \"a change\"" + afterGap + " \"quoted\"" + end)},
		{"framed-gap-plain", "claude", claudeComposer(grey + "abc" + reset + afterGap + end)},
		{"framed-inverse-gap", "claude", claudeComposer("\x1b[7m界" + reset + " " + grey + "last" + reset)},
		{"codex-chip-one", "codex", token + "\n  " + dim + image + reset + one},
		{"codex-chip-two", "codex", token + "\n  " + dim + paste + reset + two},
		{"codex-gap-separated-one", "codex", token + afterGap + one},
		{"codex-gap-separated-two", "codex", token + afterGap + two},
		{"codex-gap-direct-one", "codex", token + afterGap + old},
		{"codex-gap-direct-one-plain", "codex", title + afterGap + old},
		{"codex-gap-direct-one-image", "codex", token + "\n\n  " + image + old},
		{"codex-gap-direct-one-dim", "codex", "› " + dim + "token" + reset + afterGap + old},
		{"codex-gap-direct-one-control", "codex", "› token" + afterGap + old},
		{"codex-continuation-direct-one", "codex", token + "\n  keep my draft" + old},
		{"codex-plain-two", "codex", "› keep my draft" + two},
		{"codex-break-two", "codex", "› \n  note 界" + two},
		{"codex-break-one", "codex", "› \n  note 界" + one},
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
