package security

import (
	"testing"
	"time"
)

// TestParseLastHostileHosts: only the exact multiplexer pseudo-host shapes
// are local. A remote host name the client's reverse DNS controls (sshd with
// UseDNS yes) must never hide a login by starting with "screen" or "tmux(".
// Real accounts named like wtmp pseudo users still count when they log in
// from a remote source; the system records themselves are skipped.
func TestParseLastHostileHosts(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, loc)
	cases := []struct {
		line   string
		remote bool
	}{
		{"root     pts/0        screenshots.evil.example Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)", true},
		{"root     pts/0        screen.evil.example Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)", true},
		{"root     pts/0        screen Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)", true},
		{"root     pts/0        tmux(evil).example Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)", true},
		{"shutdown pts/1        203.0.113.7 Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)", true},
		{"reboot   pts/1        203.0.113.8 Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)", true},
		{"alice    pts/2        tmux(1234).%0 Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)", false},
		{"alice    pts/3        :pts/1:S.0 Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)", false},
		{"alice    pts/3        myhost:S.1 Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)", false},
		{"reboot   system boot  6.8.0-139-generic Sat Dec  5 10:11:12 2026   still running", false},
		{"shutdown system down  6.8.0-139-generic Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)", false},
		{"runlevel (to lvl 5)   6.8.0-139-generic Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)", false},
	}
	for _, c := range cases {
		got, err := parseLast([]byte(c.line+"\n"), loc, now, time.Time{})
		if err != nil {
			t.Fatalf("%q: %v", c.line, err)
		}
		if (len(got) == 1) != c.remote || len(got) > 1 {
			t.Errorf("%q: %d signals, want remote=%v", c.line, len(got), c.remote)
		}
	}
}
