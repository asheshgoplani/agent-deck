package session

import (
	"strings"
	"testing"
)

// BenchmarkIssue3623ParseAntigravityReply: the reply parse over a full
// 2,000-row history capture, the size CaptureFullHistory returns.
func BenchmarkIssue3623ParseAntigravityReply(b *testing.B) {
	pane := strings.Repeat("  an older line of transcript output\n", 2000) + agyFinishedPane
	b.ReportAllocs()
	for b.Loop() {
		if reply, ok := parseAntigravityReply(pane); !ok || reply == "" {
			b.Fatal("no reply")
		}
	}
}
