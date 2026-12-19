package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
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

// The third round of review rendered nine composers in a private tmux
// (testdata/issue3649) and added layouts around the prompt row: a line
// break right after the prompt, a later or inline prompt glyph, a cursor
// alone on a row, a coloured first glyph, hint text holding a chip or a
// cursor, and Codex rows that only resemble a footer. All hold operator
// input and must block before typing.
func TestIssue3649_Round3LayoutsNeverReachTyping(t *testing.T) {
	const grey = "\x1b[38;5;240m"
	const rgb = "\x1b[38;2;120;124;120m"
	const dim = "\x1b[2m"
	const reset = "\x1b[0m"
	const cur = "\x1b[7m " + reset
	const chip = "[Pasted text #1 +3 lines]"
	const img = "[Image #2]"
	const direct = "\n  gpt-6-sol · /work/sb · Context 100% left\n"
	const hints = "\n  ← for agents · ? for shortcuts\n"
	const two = "\n\n  GPT-6.1 Terra low Fast · ~/work/proj" + hints
	const token = "› " + grey + "token" + reset
	const title = "› Ask Codex to do anything"
	div := strings.Repeat("─", 40)
	const unframed = "some prior output\n"
	type test struct{ name, tool, raw string }
	var cases []test
	files, err := filepath.Glob(filepath.Join("testdata", "issue3649", "*.ansi"))
	if err != nil || len(files) != 9 {
		t.Fatalf("captures: %v %v", files, err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(filepath.Base(f), ".ansi")
		tool := "claude"
		if strings.HasPrefix(name, "cx-") {
			tool = "codex"
		}
		cases = append(cases, test{name, tool, string(raw)})
	}
	cases = append(cases, []test{
		{"cl-break-dim", "claude", claudeComposer("\n  " + dim + "private draft" + reset)},
		{"cl-break-plain", "claude", claudeComposer("\n  private draft")},
		{"cl-break-chip", "claude", claudeComposer("\n  " + grey + chip + reset)},
		{"cl-break-red-then-grey", "claude", claudeComposer("\n  \x1b[31m界" + grey + "token" + reset)},
		{"cl-mid-gap", "claude", claudeComposer(rgb + "notes" + reset + "\n\n  " + dim + "keep my draft" + reset)},
		{"cl-mid-gap-normal", "claude", claudeComposer(rgb + "notes" + reset + "\n\n  keep my draft")},
		{"cl-unframed-quoted", "claude", "❯ " + chip + "\n  › " + rgb + "notes" + reset + "\n"},
		{"cl-unframed-inline", "claude", "❯ \n  keep the ❯ glyph" + cur + "\n"},
		{"cl-unframed-hr", "claude", "❯ \n  ----------\n  my draft 界" + cur + "\n"},
		{"cl-unframed-tag", "claude", "❯ \n  my draft 界" + cur + "\n"},
		{"cl-framed-marker", "claude", claudeComposer("first line\n  ❯ " + grey + "token" + reset)},
		{"cl-hint-image", "claude", claudeComposer("Try \"" + rgb + img + reset + "\"" + cur)},
		{"cl-hint-text", "claude", claudeComposer("Try \"use this branch\"" + cur)},
		{"cl-hint-middle", "claude", claudeComposer("Try \"use \x1b[7mt" + reset + "his branch\"")},
		{"cl-hint-split-chip", "claude", claudeComposer("Try \"" + grey + "[Pas\n  ted text #1 +3 lines]" + reset + "\"")},
		{"cl-hint-plus-text", "claude", claudeComposer("Try \"a\"\n\n  my notes" + cur)},
		{"cl-red-then-grey", "claude", claudeComposer("\x1b[31m界" + grey + "token" + reset)},
		{"cl-inverse-after", "claude", claudeComposer(grey + "token" + reset + "\n  " + cur)},
		{"cl-dim-inline", "claude", claudeComposer(dim + "token" + reset + " plain " + grey + "text" + reset)},
		{"cx-inline-no-chip", "codex", "› keep my draft 界 ❯ " + rgb + "token" + reset + direct},
		{"cx-inline-other", "codex", "› keep my draft 界 › " + rgb + "token" + reset + direct},
		{"cx-inline-dim", "codex", "› keep my draft 界 ❯ " + dim + "token" + reset + two},
		{"cx-empty-one", "codex", "› \n  " + img + direct},
		{"cx-empty-nofooter", "codex", "› \n  " + img + "\n"},
		{"cx-inverse-one", "codex", token + "\n  " + cur + direct},
		{"cx-inverse-same", "codex", token + cur + direct},
		{"cx-inverse-dim", "codex", "› " + dim + "token" + reset + "\n  " + cur + two},
		{"cx-inverse-title", "codex", title + cur + two},
		{"cx-hint-gap-dot", "codex", token + "\n\n  keep · my draft" + hints},
		{"cx-hint-gap-image", "codex", token + "\n\n  " + img + " for agents" + hints},
		{"cx-hint-gap-plain", "codex", title + "\n\n  ⚠ review my notes" + hints},
		{"cx-hint-gap-control", "codex", token + "\n\n  keep · my draft" + direct},
		{"cx-hint-2-control", "codex", token + "\n\n  " + img + " for agents" + two},
		{"cx-hint-gap-warning", "codex", token + "\n\n  ⚠ keep my draft\n  ⚠ 3 warnings · f2 to view\n"},
		{"cx-grey-plain-two", "codex", token + "\n  keep my draft 界" + two},
		{"cx-chip-wide-two", "codex", "› " + grey + chip + reset + "\n  界" + two},
		{"cx-mixed-plain-one", "codex", token + "\n  " + dim + "hold" + reset + " this" + direct},

		{"framed-later-glyph-grey", "claude", claudeComposer("please review\n  ❯ " + grey + "notes above" + reset)},
		{"framed-later-glyph-dim", "claude", claudeComposer("please review\n  › " + dim + "notes above" + reset)},
		{"unframed-later-glyph-grey", "claude", unframed + "❯ please review\n  ❯ " + grey + "notes above" + reset + "\n"},
		{"unframed-later-glyph-chip", "claude", unframed + "❯ please review\n  ❯ " + grey + "[Pasted text #1 +3 lines]" + reset + "\n"},
		{"framed-hint-then-row", "claude", claudeComposer("Try \"fix lint\"\n  and the tests")},
		{"framed-sgr-split-chip", "claude", claudeComposer(grey + "[Pas" + reset + grey + "ted text #2]" + reset)},
		{"framed-suggestion-then-chip-row", "claude", claudeComposer(dim + "run the tests\x1b[22m\n  " + grey + "[Image #2]" + reset)},
		{"framed-nbsp-chip", "claude", claudeComposer(grey + "[Pasted\u00a0text #1 +3 lines]" + reset)},
		{"two-frames-lower-holds-draft", "claude", "x\n" + div + "\n❯ " + dim + "ghost" + reset + "\n" + div + "\n" + div + "\n❯ typed\n" + div + "\n"},
		{"codex-break-then-typed-two-footer", "codex", "› \n  typed after break\n\n  GPT-6.1 Terra · ~/p\n  ← for agents · ? for shortcuts\n"},
		{"codex-chip-dot-row-two-footer", "codex", "› " + grey + "[Pasted Content 900 chars]" + reset + "\n  a · b\n\n  GPT-6.1 Terra · ~/p\n  ← for agents · ? for shortcuts\n"},
	}...)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			target := &mockSendRetryTarget{panes: []string{c.raw}, sendKeysErr: errors.New("mock transport stopped at typing boundary")}
			result, _ := executeSend(target, c.tool, "send example", false, sendExecTuning{})
			if target.sendKeysCalls != 0 || result.delivery != deliveryComposerBlocked {
				t.Errorf("draft must block before typing: delivery=%s sends=%d", result.delivery, target.sendKeysCalls)
			}
		})
	}
}
