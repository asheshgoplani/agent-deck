package send

import (
	"strings"
	"testing"
)

func TestClaudeEditorTransition(t *testing.T) {
	b, a := read3840(t, "empty.txt"), read3840(t, "typed.txt")
	if _, k, e := submit3840(t, GateClaude, b+"\n  esc to interrupt", a, "first\nsecond"); k != 0 || e == nil {
		t.Error("interrupt footer vanished during paste")
	}
	for _, row := range []string{"Claude has a question for you.\u00a0", "Claude has a suggestion for you."} {
		for _, msg := range []string{"first", "first\nsecond"} {
			after := a
			if msg == "first" {
				after = strings.Replace(b, "❯\u00a0", "❯\u00a0first", 1)
			}
			if _, k, e := submit3840(t, GateClaude, b, row+"\n"+after, msg); k != 0 || e == nil {
				t.Errorf("submitted %q with %q", msg, row)
			}
		}
	}
}

func TestClaudeQuotedNoticeDoesNotBlock(t *testing.T) {
	b, a := read3840(t, "empty.txt"), read3840(t, "typed.txt")
	quote := "  Claude has a question for you.\n"
	one := strings.Replace(b, "❯\u00a0", "❯\u00a0first", 1)
	for msg, after := range map[string]string{"first": one, "first\nsecond": a} {
		if _, k, e := submit3840(t, GateClaude, quote+b, quote+after, msg); k != 1 || e != nil {
			t.Errorf("quoted notice held %q: %d keys, %v", msg, k, e)
		}
	}
}
