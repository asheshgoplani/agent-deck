package send

import (
	"os"
	"strings"
	"testing"
)

func TestIssue3839ClaudeEditorHint(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile("testdata/3839/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// Bottom rows from Claude Code 2.1.358 before and after a
	// bracketed paste in a private tmux server. No Enter was sent.
	before, after := read("empty.txt"), read("typed.txt")
	submit := func(empty, full, msg string) (int, int, error) {
		frame := func(s string) string {
			if s == "" {
				return empty
			}
			return full
		}
		return r3Submit(t, r3Family{family: GateClaude}, frame, msg)
	}
	for _, tc := range []struct{ name, empty, full, msg string }{
		{"wrapped", read("48-wrap.before"), read("48-wrap.after"), "[agent-deck from:example]\nthis is a line that wraps because it has more than forty-eight columns"},
		{"status line", read("80-status.before"), read("80-status.after"), "first\nsecond"},
		{"no editor", before, after, "first\nsecond"},
		{"visual", read("100-visual.before"), read("100-visual.after"), "first\nsecond"},
		{"VS Code", read("100-code.before"), read("100-code.after"), "first\nsecond"},
		{"Sublime Text", read("100-subl.before"), read("100-subl.after"), "first\nsecond"},
		{"narrow", read("32-short.before"), read("32-short.after"), "first\nsecond"},
		{"tagged", read("100-tag.before"), read("100-tag.after"), "[agent-deck from:lab]\nsecond"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, k, err := submit(tc.empty, tc.full, tc.msg)
			if n != 1 || k != 1 || err != nil {
				t.Fatalf("paste=%d enter=%d err=%v", n, k, err)
			}
		})
	}
	// A later send cannot claim the previous operation's draft.
	if n, k, err := submit(after, after, "next"); n != 0 || k != 0 || err == nil || ClaudeComposerReady(after).Ready || ComposerEmptyWhileBusy(after).Ready {
		t.Fatalf("occupied pane: paste=%d enter=%d err=%v", n, k, err)
	}
	for name, panel := range map[string]string{
		"extra option":           strings.Replace(after, "  second", "  second\n  Cancel", 1),
		"different option":       strings.Replace(after, "second", "Deny", 1),
		"selection footer":       after + "  Enter to select\n",
		"permission":             strings.Replace(after, "\n\n", "\nAllow tool: bash\n", 1),
		"permission above blank": "Allow access? (y/n)" + after,
		"hint with question":     strings.Replace(read("100-code.after"), "VS Code", "Yes  No", 1),
		"fake hint":              strings.Replace(after, "ctrl+g", "ctrl+x", 1),
		"left hint":              strings.Replace(after, strings.Repeat(" ", 77), "", 1),
		"menu cursor":            strings.Replace(after, "❯\u00a0", "❯ ", 1),
		"new status":             strings.Replace(after, "ctrl+g to edit in Vim", "Queued messages", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if panel == after {
				t.Fatal("panel fixture unchanged")
			}
			n, k, err := submit(before, panel, "first\nsecond")
			if n != 1 || k != 0 || err == nil {
				t.Fatalf("paste=%d enter=%d err=%v", n, k, err)
			}
		})
	}
}
