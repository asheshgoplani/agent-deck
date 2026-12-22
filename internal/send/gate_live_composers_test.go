package send

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Panes captured from the real CLIs (testdata/gate). A composer the gate or
// the startup wait does not know is never typed into, so an initial message
// waited until its timeout.
func TestLiveComposersAreReady(t *testing.T) {
	for name, tool := range map[string]string{
		"crush-1.1.0-idle.txt":      "crush",
		"copilot-1.0.129-idle.txt":  "copilot",
		"hermes-0.19.0-idle.txt":    "hermes",
		"gemini-0.74.1-idle.txt":    GateGemini,
		"opencode-1.19.6-home.txt":  GateOpenCode,
		"omp-19.7.0-idle.txt":       "omp",
		"omp-19.8.9-paste-menu.txt": "",
	} {
		content := gateCapture(t, name)
		ready := tool != ""
		if !ready {
			tool = "omp"
		}
		if got := ComposerAtInput(tool, tmux.StripANSI(content)); got != ready {
			t.Errorf("%s: composer at input = %v, want %v", name, got, ready)
		}
		if tool == GateGemini {
			continue // its status detector answers the startup wait
		}
		if got := paneShowsReadyPrompt(&startingPane{content}, tool, PromptGates{}); got != ready {
			t.Errorf("%s: ready prompt = %v, want %v", name, got, ready)
		}
	}
}

type startingPane struct{ content string }

func (p *startingPane) GetStatus() (string, error)        { return "starting", nil }
func (p *startingPane) CapturePaneFresh() (string, error) { return p.content, nil }

func TestCrushDialogIsNotAComposer(t *testing.T) {
	for name, frame := range map[string]string{
		"model picker": " Anthropic ─── ✓ Configured │\n Claude Opus 5.6            │\n enter confirm • ↑/↓ choose\n",
		"no editor":    "  > quoted reply\n\n some text\n / or ctrl+p commands • ctrl+c quit\n",
	} {
		if ComposerAtInput("crush", frame) {
			t.Errorf("%s read as Crush's composer", name)
		}
	}
}

// Muse is recognized by its placeholder, which typing replaces.
func TestPlaceholderPromptStillSubmits(t *testing.T) {
	const placeholder = "Type @ to search and insert workspace file paths"
	frame := func(row string) string {
		return "Muse Code\n\n◆ hello\n\n⟩ " + row + "\n\n echo · /work\n"
	}
	for name, shown := range map[string]func(string) string{
		"typed text":      func(in string) string { return in },
		"collapsed paste": func(string) string { return "[Pasted text #1 +12 lines]" },
	} {
		typed, enters, err := r3Submit(t, r3Family{family: "muse"}, func(in string) string {
			if in == "" {
				return frame(placeholder)
			}
			return frame(shown(in))
		}, "run the tests")
		if err != nil || typed != 1 || enters != 1 {
			t.Errorf("%s: typed=%d enters=%d err=%v, want one paste and one Enter", name, typed, enters, err)
		}
	}
	for name, after := range map[string]string{
		"other text": frame("delete everything"),
		"approval":   "Muse Code\n\n◆ hello\n\nRun this command?\n› 1. Yes\n  2. No\n",
	} {
		_, enters, err := r3Submit(t, r3Family{family: "muse"}, func(in string) string {
			if in == "" {
				return frame(placeholder)
			}
			return after
		}, "run the tests")
		if err == nil || enters != 0 {
			t.Errorf("%s: enters=%d err=%v, want the Enter withheld", name, enters, err)
		}
	}
}
