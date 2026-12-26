package session

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// How each tool takes a message: which bodies only as a framed paste, and the
// key that submits it.
func TestMessageTransportForTool(t *testing.T) {
	for tool, want := range map[string]struct {
		paste  tmux.PasteOnly
		submit string
	}{
		"codex":       {tmux.PasteOnlyAlways, ""},
		"hermes":      {tmux.PasteOnlyAlways, ""},
		"antigravity": {tmux.PasteOnlyAlways, "M-m"},
		"Antigravity": {tmux.PasteOnlyAlways, "M-m"},
		"claude":      {tmux.PasteOnlyOneKey, ""},
		"pi":          {tmux.PasteOnlyNever, ""},
		"omp":         {tmux.PasteOnlyNever, ""},
		"gemini":      {tmux.PasteOnlyNever, ""},
		"opencode":    {tmux.PasteOnlyNever, ""},
		"devin":       {tmux.PasteOnlyNever, ""},
		"shell":       {tmux.PasteOnlyNever, ""},
		"":            {tmux.PasteOnlyNever, ""},
	} {
		if got := pasteOnlyForTool(tool); got != want.paste {
			t.Errorf("%q: paste-only %d, want %d", tool, got, want.paste)
		}
		if got := submitKeyForTool(tool); got != want.submit {
			t.Errorf("%q: submit key %q, want %q", tool, got, want.submit)
		}
	}
}
