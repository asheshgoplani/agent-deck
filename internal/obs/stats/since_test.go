package stats_test

import (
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
	} {
		got, err := stats.ParseSince(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("ParseSince(%q) = (%v, %v), want (%v, nil)", tc.in, got, err, tc.want)
		}
	}
	for _, in := range []string{"soon", "0d", "-1d", "0s", "-5m", "36501d", "106752d", "7 d", "d", "1.5d"} {
		if got, err := stats.ParseSince(in); err == nil {
			t.Fatalf("ParseSince(%q) = %v, want an error", in, got)
		}
	}
}
