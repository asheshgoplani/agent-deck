package tmux

import (
	"strings"
	"testing"
)

// Derived from a refused guarded send to Pi with pi-powerline-footer: the
// empty editor's > is followed by a rule and several footer rows.
const piGuardedIdle = `Package Updates Available
Package updates are available. Run pi update --extensions
────────────────────────────────────────────────────────────────────────────────────────────
 model | think:med | project
 ──────────────────────────────────────────────────────────────────────────────────────────
 >
 ──────────────────────────────────────────────────────────────────────────────────────────
 model | developer | Session $0.00
 branch | 0/1.0M (0.0%) | MCP: 2 servers enabled
`

func BenchmarkPiGuardedPrompt(b *testing.B) {
	detector := NewPromptDetector("pi")
	b.ReportAllocs()
	for b.Loop() {
		detector.HasPrompt(piGuardedIdle)
	}
}

func TestPiGuardedPrompt(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		want          bool
	}{
		{"powerline footer", piGuardedIdle, true},
		{"stock empty editor", "────────────────\n\n────────────────\n~/project\n0.0%/1.0M (auto) (provider) model\n", true},
		{"coloured editor", strings.ReplaceAll(piGuardedIdle, " >\n", " \x1b[36m>\x1b[0m\n"), true},
		{"alternate editor marker", strings.ReplaceAll(piGuardedIdle, " >\n", " ❯\n"), true},
		{"stock token arrows", "────────────────\n\n────────────────\n~/project\n↑5.9k ↓77 $0.017\n", true},
		{"scrolled blank tail", "──────────────── ↑ 3 more ────────────────\n\n\n\n──────────────────────────────────────────\n~/project\n0.0%/1.0M (auto)\n", false},
		{"scrolled blank head", "────────────────\n\n──────────────── ↓ 3 more ────────────────\n~/project\n0.0%/1.0M (auto)\n", false},
		{"powerline scrolled marker", strings.ReplaceAll(piGuardedIdle, " >\n ───", " >\n ↓───"), false},
		{"legacy prompt", "response\npi> ", true},
		{"legacy busy prompt", "esc to interrupt\npi> ", false},
		{"draft", strings.ReplaceAll(piGuardedIdle, " >\n", " > unsent draft\n"), false},
		{"draft before interior rule", "────────────────\nold unsent draft\n────────────────\n\n────────────────\n~/project\n0.0%/1.0M (auto)\n", false},
		{"scroll before interior rule", "──────────────── ↑ 3 more ────────────────\nold unsent draft\n──────────────────────────────────────────\n\n──────────────────────────────────────────\n~/project\n0.0%/1.0M (auto)\n", false},
		{"two markers are a draft", strings.ReplaceAll(piGuardedIdle, " >\n", " >❯\n"), false},
		{"multiline draft", strings.ReplaceAll(piGuardedIdle, " >\n", " >\n unsent draft\n"), false},
		{"stale banner", "── ⠴ Working ──\n" + piGuardedIdle, true},
		{"quoted interrupt", "```text\nescape interrupt\n```\n" + piGuardedIdle, true},
		{"question replaces editor", strings.ReplaceAll(piGuardedIdle, " >\n", " Which option?\n > 1. Yes\n   2. No\n Enter to select\n"), false},
		{"live interrupt", "escape interrupt · ctrl+c/ctrl+d clear/exit\n" + piGuardedIdle, false},
		{"live banner", strings.ReplaceAll(piGuardedIdle, " model | think:med | project\n ──────────────────────────────────────────────────────────────────────────────────────────", "── ⠴ Working ──"), false},
		{"starting", "Pi is starting", false},
		{"shell prompt is not pi", "user@host $", false},
		{"bare marker without editor", ">\nmodel | footer", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NewPromptDetector("pi").HasPrompt(tc.content); got != tc.want {
				t.Fatalf("HasPrompt()=%v, want %v", got, tc.want)
			}
		})
	}
}
