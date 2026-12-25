package tmux

import (
	"os"
	"strings"
	"testing"
)

func TestIssue1977_OMPHasStatusPatterns(t *testing.T) {
	raw := DefaultRawPatterns("omp")
	if raw == nil {
		t.Fatal("DefaultRawPatterns(\"omp\") = nil, want omp-specific patterns")
	}
	if len(raw.BusyPatterns) == 0 {
		t.Error("omp has no busy patterns")
	}
	if len(raw.PromptPatterns) == 0 {
		t.Error("omp has no prompt patterns")
	}
}

func TestIssue1977_OMPReadinessUsesCapturedTUIStates(t *testing.T) {
	d := NewPromptDetector("omp")

	busy := "╭── Sonnet 5 · high ──╮\n⠋ Working… ⟨esc⟩"
	if d.HasPrompt(busy) {
		t.Fatal("busy omp pane was classified as waiting")
	}

	waiting := "Allow tool: bash\nCommand: echo hi\n\n  Approve\n   Deny"
	if !d.HasPrompt(waiting) {
		t.Fatal("omp approval prompt was not classified as waiting")
	}
}

// The question as Oh My Pi 19.8.14 draws it, in a frame over its input box.
func TestOMPQuestionInAFrame(t *testing.T) {
	b, err := os.ReadFile("testdata/omp-question.txt")
	if err != nil {
		t.Fatal(err)
	}
	question := string(b)
	patterns, err := CompilePatterns(DefaultRawPatterns("omp"))
	if err != nil {
		t.Fatal(err)
	}
	asked := func(content string) bool {
		for _, re := range patterns.PromptRegexps {
			if re.MatchString(content) {
				return true
			}
		}
		return false
	}
	d := NewPromptDetector("omp")
	if !asked(question) || !d.HasPrompt(question) {
		t.Error("the question was not seen")
	}
	if quoted := strings.Replace(question, "╯\n ⠸", "╯\n A frame in a reply.\n\n ⠸", 1); quoted == question || asked(quoted) || d.HasPrompt(quoted) {
		t.Error("a frame further up counts as a question")
	}
}
