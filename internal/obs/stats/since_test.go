package stats_test

import (
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
)

// ParseSince is the one --since / ?since= parser: surrounding white space
// is trimmed, whole days and Go durations are accepted, anything not
// positive or longer than 100 years is refused.
func TestParseSince(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want time.Duration
	}{
		{"", 0},
		{"   ", 0},
		{"7d", 7 * 24 * time.Hour},
		{" 7d", 7 * 24 * time.Hour},
		{"7d\t", 7 * 24 * time.Hour},
		{"\n30m ", 30 * time.Minute},
		{"24h", 24 * time.Hour},
		{"36500d", 36500 * 24 * time.Hour},
		{"876000h", 36500 * 24 * time.Hour},
	} {
		got, err := stats.ParseSince(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("ParseSince(%q) = (%v, %v), want (%v, nil)", tc.in, got, err, tc.want)
		}
	}
	for _, in := range []string{"soon", "0d", "-1d", "0s", "-5m", "36501d", "106752d", "7 d", "d", "1.5d", "876001h", "1000000h", "2562047h"} {
		if got, err := stats.ParseSince(in); err == nil {
			t.Fatalf("ParseSince(%q) = %v, want an error", in, got)
		}
	}
}

// FuzzParseSince: any input either fails or yields a positive duration (0
// only for blank input), and never panics.
func FuzzParseSince(f *testing.F) {
	for _, s := range []string{"", "7d", " 30m ", "-1d", "106752d", "9223372036854775807ns", "1e9h", "\x00d", "７d"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		d, err := stats.ParseSince(s)
		if err != nil {
			return
		}
		if d < 0 {
			t.Fatalf("ParseSince(%q) = %v", s, d)
		}
		if d == 0 && strings.TrimSpace(s) != "" {
			t.Fatalf("ParseSince(%q) = 0 for a non-blank value", s)
		}
	})
}
