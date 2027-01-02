package send

import (
	"strings"
	"testing"
)

func TestClaudeAnswerOnlyDraft(t *testing.T) {
	before, typed := read3840(t, "empty.txt"), read3840(t, "typed.txt")
	for _, msg := range []string{"Yes\nNo", "1\n2", "y\nn", "Allow\nDeny", "YES!\nnO.", "7?\n42。", "Y…\nn!", "1. Yes\n2. No", "Yes, always\nNo", "Yes, allow once\nNo, cancel", "Yes, and don’t ask again\nAllow all", "Always allow\nNo", "Yes, don't ask again\nNo", "Always\nConfirm", "Yes, allow for this session\nNo", "Yes, allow all\nNo"} {
		a, b, _ := strings.Cut(msg, "\n")
		frame := strings.NewReplacer("first", a, "second", b).Replace(typed)
		if _, k, e := submit3840(t, GateClaude, before, frame, msg); k != 0 || e == nil {
			t.Errorf("%q: enter=%d err=%v", msg, k, e)
		}
	}
}

// Claude can retain the complete draft below the live choices.
func TestClaudeQuestionOverDraft(t *testing.T) {
	before, typed := read3840(t, "empty.txt"), read3840(t, "typed.txt")
	for _, panel := range []string{"  Ask · Pick\n\n  Which one?\n    1. Blue\n    2. Green\n  Send or clear your message to answer · ctrl+s…\n", "    1. Blue\n    2. Green\n"} {
		frame := panel + strings.NewReplacer("first", "Blue", "second", "Green").Replace(typed)
		if _, k, e := submit3840(t, GateClaude, before, frame, "Blue\nGreen"); k != 0 || e == nil {
			t.Errorf("question over editor: enter=%d err=%v", k, e)
		}
	}
}
