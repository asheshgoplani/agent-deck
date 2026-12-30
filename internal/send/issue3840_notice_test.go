package send

import (
	"strings"
	"testing"
)

func TestClaudeMultilineDuringUpdates(t *testing.T) {
	before, after := read3840(t, "empty.txt"), read3840(t, "typed.txt")
	notice := strings.Replace(before, "◐ medium · /effort", "ctrl+y to paste deleted text", 1)
	clock := func(frame, now string) string { return strings.Replace(frame, "  ⏵⏵", now+"\n  ⏵⏵", 1) }
	for _, tc := range []struct{ name, b, a, msg string }{
		{"after clear", notice, after, "first\nsecond"},
		{"cursor", before, strings.Replace(after, "second", "second ", 1), "first\nsecond"},
		{"trailing space", before, after, "first \nsecond"},
		{"last space", before, after, "first\nsecond "},
		{"busy", "✻ Thinking…\n" + before, "✽ Thinking…\n" + after, "first\nsecond"},
		{"clock", clock(before, "  09:24:12"), clock(after, "  09:24:16"), "first\nsecond"},
		{"wide", before, strings.NewReplacer("first", "中文", "second", "日本語\n  続き ").Replace(after), "中文\n日本語続き"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, k, err := submit3840(t, GateClaude, tc.b, tc.a, tc.msg)
			if n != 1 || k != 1 || err != nil {
				t.Fatalf("paste=%d enter=%d err=%v", n, k, err)
			}
		})
	}
}

func TestClaudeNoticeBoundaries(t *testing.T) {
	b, a := read3840(t, "empty.txt"), read3840(t, "typed.txt")
	one := strings.Replace(strings.Replace(a, "in Vim\n", "in Vim\nAllow?\n", 1), "  second\n", "", 1)
	if _, k, _ := submit3840(t, GateClaude, b, one, "first\nsecond"); k != 0 {
		t.Error("entered below question")
	}
	hint := "   ctrl+g to edit in Vim"
	if newEditorHint([]string{"updated", hint, "answer"}, []string{"old", hint, "answer"}) {
		t.Error("update before old hint")
	}
	if newEditorHint([]string{hint, " ", ""}, nil) {
		t.Error("empty gap")
	}

}

func TestClaudeEditorDraftLines(t *testing.T) {
	for _, body := range []string{"❯\u00a0first second\n  ", "❯\u00a0\n  first\n  second"} {
		if match, _ := claudeEditorDraft(strings.Split(body, "\n"), "first\nsecond"); match {
			t.Errorf("matched %q", body)
		}
	}
}
