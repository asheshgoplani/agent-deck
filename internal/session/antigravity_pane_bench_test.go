package session

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// BenchmarkIssue3623ParseAntigravityReply: the reply parse over a full
// 2,000-row history capture, the size CaptureFullHistory returns.
func BenchmarkIssue3623ParseAntigravityReply(b *testing.B) {
	pane := strings.Repeat("  an older line of transcript output\n", 2000) + agyFinishedPane
	rec := tmux.NewSubmittedPrompt("Reply with exactly the word BRAVO, then finish.")
	b.ReportAllocs()
	for b.Loop() {
		if reply, ok := parseAntigravityReply(pane, &rec); !ok || reply == "" {
			b.Fatal("no reply")
		}
	}
}
