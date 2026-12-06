package stats

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// MaxSinceDays bounds a since value of whole days (100 years): any larger
// day count would overflow time.Duration.
const MaxSinceDays = 36500

// ParseSince reads a --since / ?since= value: a Go duration (30m, 24h) or
// whole days (7d), with surrounding white space trimmed. Empty means no
// filter (0). Zero, negative and over-MaxSinceDays values are refused. The
// CLI and GET /api/stats both use it, so they accept the same values.
func ParseSince(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	var d time.Duration
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q (use 30m, 24h or 7d)", s)
		}
		if n <= 0 {
			return 0, fmt.Errorf("duration %q must be positive", s)
		}
		if n > MaxSinceDays {
			return 0, fmt.Errorf("duration %q is too long (at most %dd)", s, MaxSinceDays)
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		parsed, err := time.ParseDuration(s)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q (use 30m, 24h or 7d)", s)
		}
		d = parsed
	}
	if d <= 0 {
		return 0, fmt.Errorf("duration %q must be positive", s)
	}
	if d > MaxSinceDays*24*time.Hour {
		return 0, fmt.Errorf("duration %q is too long (at most %dd)", s, MaxSinceDays)
	}
	return d, nil
}
