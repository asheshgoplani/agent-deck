package send

import (
	"os"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// CodexComposerInput reads only the input rows of a Codex composer: Codex
// 0.167 draws its model and warnings footer after a blank row, and older
// Codex draws one footer row right under the input (#3660).
func TestCodexComposerInput(t *testing.T) {
	b, err := os.ReadFile("../../cmd/agent-deck/testdata/issue3085/terra-draft.txt")
	if err != nil {
		t.Fatal(err)
	}
	if in, ok := CodexComposerInput(string(b), tmux.StripANSI); !ok || in != "half typed operator draft" {
		t.Fatalf("terra-draft: input %q visible %v", in, ok)
	}
	for name, c := range map[string]struct{ pane, want string }{
		"0.167 wrapped": {"› first part of the\n  message here\n\n  GPT-6.1 Terra low Fast · ~/work/proj\n  ← for agents · ? for shortcuts\n", "first part of the message here"},
		"0.15x footer":  {"› hello there\n  gpt-6-sol · /work/sb · Context 100% left\n", "hello there"},
		"0.15x wrapped": {"› hello\n  there\n  gpt-6-sol · /work/sb · Context 100% left\n", "hello there"},
		"placeholder":   {"› Ask Codex to do anything\n\n  GPT-6.1 Terra low Fast · ~/work/proj\n", ""},
		// Our text echoed in the transcript, reply rows under it: the
		// rows after the blank are not a footer, so they stay in.
		"transcript echo": {"› hello there\n\n  one\n  two\n  three\n  four\n", "hello there one two three"},
		"no composer":     {"  Press enter to continue\n", ""},
	} {
		in, ok := CodexComposerInput(c.pane, tmux.StripANSI)
		if in != c.want || ok != (name != "no composer") {
			t.Errorf("%s: input %q visible %v, want %q", name, in, ok, c.want)
		}
	}
	// The draft reader keeps its reading: the guard sees every row.
	if d, _ := CodexComposerDraft(string(b), tmux.StripANSI); !strings.HasPrefix(d, "half typed operator draft") {
		t.Fatalf("CodexComposerDraft changed: %q", d)
	}
}
