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
		// A screen window opened from a remote session carries that host: a
		// remote source (fail-safe), never hidden by a ":S.<n>" suffix.
		{"alice    pts/3        myhost:S.1 Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)", true},
		{"alice    pts/3        evil.example:S.0 Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)", true},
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

// TestParseLastMinuteOnlySince: macOS `last` prints login times to the
// minute. A login later in the same minute as the previous run (since)
// reads as hh:mm:00, before since; it must still be listed, or it falls
// between two runs and is never reported. The signal key dedupes a login
// listed by both runs.
func TestParseLastMinuteOnlySince(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, loc)
	since := time.Date(2026, 12, 5, 10, 11, 30, 0, loc)
	short := "root      ttys001  203.0.113.9      Sat Dec  5 10:11   still logged in\n"
	got, err := parseLast([]byte(short), loc, now, since)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("minute-only login in the since minute: %d signals, want 1", len(got))
	}
	// Second precision keeps the exact comparison.
	long := "root     pts/0        203.0.113.9 Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)\n"
	got, err = parseLast([]byte(long), loc, now, since)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("second-precision login before since: %d signals, want 0", len(got))
	}
	// A minute-only login in an earlier minute is still before since.
	earlier := "root      ttys001  203.0.113.9      Sat Dec  5 10:10   still logged in\n"
	if got, _ = parseLast([]byte(earlier), loc, now, since); len(got) != 0 {
		t.Fatalf("minute-only login in an earlier minute: %d signals, want 0", len(got))
	}
}

// TestParseLastSubSecondSince: a Linux login in the same second as a
// sub-second since is listed (the key dedupes it across runs).
func TestParseLastSubSecondSince(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, loc)
	since := time.Date(2026, 12, 5, 10, 11, 12, 500_000_000, loc)
	line := "root     pts/0        203.0.113.9 Sat Dec  5 10:11:12 2026 - Sat Dec  5 10:20:00 2026  (00:08)\n"
	got, err := parseLast([]byte(line), loc, now, since)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("login in since's second: %d signals, want 1", len(got))
	}
}
