package tmux

import (
	"strings"
	"testing"
)

func TestAntigravityUsageIndicator(t *testing.T) {
	dir := t.TempDir()
	for _, width := range []int{40, 60, 80, 200} {
		rule := strings.Repeat("─", width)
		for _, tail := range []string{"", " ctx 6% ──", " quota 12/24 ──"} {
			bottom := strings.Repeat("─", width-len([]rune(tail))) + tail
			frame := rule + "\n>\n" + bottom + "\n"
			for _, tc := range []struct {
				name, pane    string
				busy, waiting bool
			}{
				{"working", frame + "esc to cancel", true, false},
				{"question", "Which one?\n" + frame + "? for shortcuts", false, true},
				{"approval", "Allow command?\n> Yes\n  No\n" + frame + "? for shortcuts", false, true},
				{"queued", frame + "Press up to edit queued messages\n? for shortcuts", true, false},
				{"task", frame + "  ● [02:27:43] 4h 2m timer running\n" + rule + "\nesc to cancel", true, false},
			} {
				s := NewSession("indicator", dir)
				s.Command = "agy"
				if s.hasBusyIndicator(tc.pane) != tc.busy || s.hasPromptIndicator(tc.pane) != tc.waiting {
					t.Errorf("%s width %d label %q", tc.name, width, tail)
				}
			}
			drawer := frame + "  ● [02:27:43] 4h 2m timer running\n" + rule + "\n? for shortcuts"
			if WithoutAntigravityTasks(drawer) != frame+"? for shortcuts" {
				t.Errorf("task removal width %d label %q", width, tail)
			}
			if ClassifyAntigravitySubstate(frame+"? for shortcuts") != SubstateIdleAtEmptyPrompt {
				t.Errorf("empty width %d label %q", width, tail)
			}
		}
	}
}

func TestAntigravityIndicatorBoundaries(t *testing.T) {
	const label = "───── ctx 420k/1M ──"
	if !IsAntigravityBottomRule(label) {
		t.Fatal("token count divider missing")
	}
	for _, line := range []string{"───── text here ──", "┌───── ctx 6% ──┐", "─────┼─────", "───── ctx 6% ── and more", "───── ctx " + strings.Repeat("9", 40) + " ──"} {
		if IsAntigravityBottomRule(line) {
			t.Errorf("accepted %q", line)
		}
	}
	if AntigravityComposerAtBottom(label + "\n>\n─────\n? for shortcuts") {
		t.Fatal("label on upper border")
	}
}

func TestAntigravityUsageInDraft(t *testing.T) {
	for _, footer := range []string{"esc to cancel", "? for shortcuts", "Press up to edit queued messages"} {
		pane := "────────────────────\n> draft\n  ────────── ctx 6% ──\n  " + footer + "\n────────────────────\n                    Gemini"
		if AntigravityComposerAtBottom(pane) {
			t.Errorf("read a label and %q inside a draft as the footer", footer)
		}
	}
}
