package send

import (
	"fmt"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3649 review: a foreground set on an earlier row (a full-width rule)
// carries onto the prompt row, since tmux does not repeat it. Every
// non-suggestion colour on the first glyph must keep the draft, whichever
// row the colour starts on; and a draft above a prompt-shaped status line
// must never read as empty, whatever its colour.
func TestIssue3649_CarriedColourKeepsTheDraft(t *testing.T) {
	const tail = "界\x1b[38;5;240mnotes\x1b[39m"
	const footer = "\n\n  GPT-6.1 Terra low Fast · ~/work/proj\n  ← for agents · ? for shortcuts\n"
	const status = "\x1b[7m \x1b[0m\n❯ \x1b[38;5;240m~/proj main\x1b[0m\n"
	div := strings.Repeat("─", 52)
	for _, tc := range []struct {
		name, prev, glyph, post string
		read                    ComposerDraftReader
	}{
		{"framed", div + "\n", "❯ ", tail + "\n" + div + "\n", ComposerDraft},
		{"unframed", strings.Repeat("x", 52) + "\n", "❯ ", tail + "\n", ComposerDraft},
		{"codex", strings.Repeat("x", 52) + "\n", "› ", tail + footer, CodexComposerDraft},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, before, on := 0, 0, 0
			for i := 0; i <= 255; i++ {
				if i == 8 || i >= 238 && i <= 246 {
					continue
				}
				n++
				fg := fmt.Sprintf("\x1b[38;5;%dm", i)
				a := fg + tc.prev + tc.glyph + tc.post
				b := tc.prev + fg + tc.glyph + tc.post
				if tmux.StripANSI(a) != tmux.StripANSI(b) {
					t.Fatal("mismatched pair")
				}
				if d, ok := tc.read(a, tmux.StripANSI); !ok || d == "" {
					before++
				}
				if d, ok := tc.read(b, tmux.StripANSI); !ok || d == "" {
					on++
				}
			}
			t.Logf("%s pairs=%d previousRowEmpty=%d sameRowEmpty=%d", tc.name, n, before, on)
			if before+on > 0 {
				t.Error("explicitly coloured first glyph was lost")
			}
		})
	}
	t.Run("status", func(t *testing.T) {
		var cleared []int
		for i := 0; i <= 255; i++ {
			raw := fmt.Sprintf("❯ \x1b[38;5;%dmplease check 界\x1b[39m%s", i, status)
			if d, ok := ComposerDraft(raw, tmux.StripANSI); !ok || d == "" {
				cleared = append(cleared, i)
			}
		}
		t.Logf("foreground-only cleared=%d/256 indices=%v", len(cleared), cleared)
		if len(cleared) > 0 {
			t.Error("draft with end cursor above status lost")
		}
	})
}
