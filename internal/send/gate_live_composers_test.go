package send

import (
	"strings"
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

const testRule = "──────────────────────────────"

// Dialogs that share the composer's glyphs or leave the composer visible.
func TestDialogsNearLiveComposersRefuse(t *testing.T) {
	bar := strings.Repeat("▀", 30)
	top := strings.Repeat("▄", 30)
	frames := []struct{ name, tool, content string }{
		{"crush permission", "crush", gateCapture(t, "crush-1.1.0-permission.txt")},
		{"crush permission, idle footer", "crush", strings.Replace(tmux.StripANSI(gateCapture(t, "crush-1.1.0-permission.txt")), "esc cancel • ", "", 1)},
		{"copilot permission", "copilot", gateCapture(t, "copilot-1.0.129-permission.txt")},
		{"copilot trust", "copilot", gateCapture(t, "copilot-1.0.129-trust.txt")},
		{"hermes approval", "hermes", gateCapture(t, "hermes-0.19.0-approval.txt")},
		{"gemini later bar", GateGemini, top + "\n > old prompt\n" + bar + "\n Run rm -rf build?\n Allow once\n" + bar + "\n"},
	}
	for _, tool := range []string{"copilot", "hermes"} {
		for name, body := range map[string]string{
			"blank between options": testRule + "\n❯ Yes, run it\n\n  No\n" + testRule + "\n",
			"long description":      testRule + "\n❯ Yes\n  " + strings.Repeat("this option also remembers the choice ", 3) + "\n  No\n" + testRule + "\n",
			"question below":        testRule + "\n❯\n" + testRule + "\n Run this command? (y/n)\n ctrl+c quit\n",
			"question above":        "Run this command? [y/N]\n" + testRule + "\n❯\n" + testRule + "\n",
		} {
			frames = append(frames, struct{ name, tool, content string }{tool + " " + name, tool, body})
		}
	}
	for _, f := range frames {
		if ComposerAtInput(f.tool, tmux.StripANSI(f.content)) {
			t.Errorf("%s read as a composer", f.name)
		}
	}
}

// A message that wraps or has several lines still gets its Enter.
func TestRuledComposerSubmitsMultilineText(t *testing.T) {
	message := "first line\nsecond line\n\nlast line"
	for _, tool := range []string{"copilot", "hermes"} {
		typed, enters, err := r3Submit(t, r3Family{family: tool}, func(in string) string {
			return "ready\n" + testRule + "\n❯ " + strings.ReplaceAll(in, "\n", "\n  ") + "\n" + testRule + "\n / commands\n"
		}, message)
		if err != nil || typed != 1 || enters != 1 {
			t.Errorf("%s: typed=%d enters=%d err=%v, want one paste and one Enter", tool, typed, enters, err)
		}
	}
}
