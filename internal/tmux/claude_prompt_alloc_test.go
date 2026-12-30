package tmux

import (
	"strings"
	"testing"
)

func claudeMarkdownPromptPanes() []struct{ name, plain, star string } {
	starPane := strings.Repeat("* item one\n- item two\n*.go matches\n★★★★☆ rating 4*\n** bold **\n* Read more…\n", 30) + "\n──────────────────\n❯\n──────────────────"
	return []struct{ name, plain, star string }{
		{"single_bullet", "- Read more…\n" + realisticClaudeDoneContent, "* Read more…\n" + realisticClaudeDoneContent},
		{"markdown_tail", strings.ReplaceAll(starPane, "* ", "- "), starPane},
	}
}

func TestClaudeOrdinaryMarkdownPromptAllocations(t *testing.T) {
	detector := NewPromptDetector("claude")
	for _, tc := range claudeMarkdownPromptPanes() {
		t.Run(tc.name, func(t *testing.T) {
			if !detector.HasPrompt(tc.plain) || !detector.HasPrompt(tc.star) {
				t.Fatal("expected both equivalent panes to be waiting")
			}
			plain := testing.AllocsPerRun(100, func() { detector.HasPrompt(tc.plain) })
			star := testing.AllocsPerRun(100, func() { detector.HasPrompt(tc.star) })
			t.Logf("plain=%.0f allocs/op star=%.0f allocs/op", plain, star)
			if star > plain+2 {
				t.Errorf("ordinary star bullet costs %.0f additional allocations", star-plain)
			}
		})
	}
}

func BenchmarkClaudeMarkdownPrompt(b *testing.B) {
	detector := NewPromptDetector("claude")
	for _, tc := range claudeMarkdownPromptPanes() {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				detector.HasPrompt(tc.star)
			}
		})
	}
}
