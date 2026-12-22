package stats_test

import (
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
)

// TestPathCell_VS16TailFitsMax: a long path whose kept tail holds an emoji
// with VS16 (🏷️, two cells) must still fit in max cells. The tail used to
// add widths rune by rune, counting 🏷 as one cell and VS16 as zero, so the
// cell came out one column wider than max and pushed the table out of line.
func TestPathCell_VS16TailFitsMax(t *testing.T) {
	cases := []struct {
		name string
		in   string
		max  int
	}{
		{"label emoji in last segment", "/srv/" + strings.Repeat("a", 60) + "/proj-🏷️-tag", 48},
		{"label emoji at tail cut", "/srv/" + strings.Repeat("b", 60) + "/x🏷️abcdefghijklmnopqrstuvwxyz0123456", 48},
		{"heart emoji", "/srv/" + strings.Repeat("c", 60) + "/love-❤️-it", 20},
		{"several emoji", "/srv/" + strings.Repeat("d", 60) + "/🏷️🏷️🏷️🏷️🏷️🏷️", 12},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Every width from the gate up must hold, so the cut lands on
			// each emoji at least once.
			for max := 5; max <= tc.max; max++ {
				out := stats.PathCell(tc.in, max)
				if got := runewidth.StringWidth(out); got > max {
					t.Fatalf("PathCell(%q, %d) = %q is %d cells, want <= %d", tc.in, max, out, got, max)
				}
				if !strings.Contains(out, "...") {
					t.Fatalf("PathCell(%q, %d) = %q, want a middle ellipsis", tc.in, max, out)
				}
			}
		})
	}
}
