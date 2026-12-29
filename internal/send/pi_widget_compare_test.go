package send

import (
	"strings"
	"testing"
)

func TestPiStockWidgets(t *testing.T) {
	fastInput(t)
	r := strings.Repeat("─", 32)
	for _, tc := range []struct{ name, prefix, tail string }{
		{"table with rows", "────────│────────\nx       │value\n", "\n~/work\n0.0%/128k (auto)"},
		{"padded model", "", "\n~/work\n0.0%/128k (auto)\nmodel  │"},
		{"padded path", "", "\n~/proj  │  model"},
		{"footer", "", "\n~/proj\n0.0%/128k (auto)  │"},
		{"table", "────────│ row\n", "\n~/proj\n0.0%/128k (auto)"},
		{"short table", "────────│\n", "\n~/proj\n0.0%/128k (auto)"},
		{"chat", "not a border ────────│ end\n", "\n~/proj\n0.0%/128k (auto)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := func(s string) string { return tc.prefix + r + "\n" + s + "\n" + r + tc.tail }
			p := &boxPane{before: frame(""), after: frame("check build")}
			err := sendTo(p, "pi", "check build")
			want := tc.name != "padded path" // main sends on all but this path-only footer
			if want && (err != nil || len(p.sent) != 2 || p.sent[1] != "Enter") || !want && (err == nil || len(p.sent) != 0) {
				t.Errorf("stock send=%v, keys=%q err=%v", want, p.sent, err)
			}
		})
	}
}
