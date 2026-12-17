package termtext

import (
	"strings"
	"testing"
)

var frameHostile = []string{
	"\x1b]52;c;ZXZpbA==\x07",
	"\x1b]8;;javascript:alert(1)\x1b\\link\x1b]8;;\x1b\\",
	"\u009d8;;http://evil.example\u009clink",
	"\x1b]8;;http://evil example\x07link",
	"\x1b]8;a b;http://evil.example\x07link",
	"\x1b]8;;ftp://evil.example\x07link",
	"\x1b]8;;http://ev\u00efl.example\x07link",
	"\x1b]8;;http://\x07link",
	"\x1b]8;;http://evil.example\x9clink",
	"\x1b]8;;http://evil.example",
	"\x1b]8;;\x07",
	"\x1b[2;2H",
	"\x1b[?7l",
	"\x1bPq#0;2;0;0;0\x1b\\",
	"\u009d52;c;ZXZpbA==\u009c",
	"\x9b2J",
	"\x1b",
	"\x07",
	"\r",
	"\u202e",
	"\xff",
}

func TestCleanFrameKeepsTextNewlinesAndSGR(t *testing.T) {
	in := "\x1b[1;38;2;10;20;30mTitle\x1b[0m\n\tcafé ✓ 漢字\x1b[m\n"
	if got := CleanFrame(in); got != in {
		t.Fatalf("clean frame changed: %q", got)
	}
}

func TestCleanFrameDropsEverythingElse(t *testing.T) {
	for _, p := range frameHostile {
		in := "\x1b[31mrow1 a" + p + "b\x1b[0m\nrow2"
		got := CleanFrame(in)
		rest := strings.NewReplacer("\x1b[31m", "", "\x1b[0m", "").Replace(got)
		if strings.ContainsAny(rest, "\x1b\x07\r\u009b\u009d\u009c\u202e") || strings.Contains(rest, "\x9b") {
			t.Fatalf("payload %q survived: %q", p, got)
		}
		if strings.Count(got, "\n") != 1 || !strings.HasPrefix(got, "\x1b[31mrow1 a") || !strings.HasSuffix(got, "\x1b[0m\nrow2") {
			t.Fatalf("payload %q: frame shape broken: %q", p, got)
		}
	}
}

// The fast path and the filter must agree: CleanFrame starting the filter at
// the first dirty byte is the same as filtering the whole frame.
func TestCleanFrameMatchesFullFilter(t *testing.T) {
	parts := append([]string{"plain ", "\x1b[0m", "\x1b[38;5;99m", "\n", "\t", "é", "✓", "\x1b[m",
		"\x1b]8;;http://e.com\x07", "\x1b]8;;\x07", "\x1b]8;p=1;https://e.com/x\x1b\\"}, frameHostile...)
	for _, a := range parts {
		for _, b := range parts {
			for _, c := range parts {
				s := a + b + c + "z"
				f := filter{keepSGR: true, frame: true}
				for i := 0; i < len(s); i++ {
					f.byte(s[i])
				}
				f.finish()
				if got, want := CleanFrame(s), string(f.out); got != want {
					t.Fatalf("CleanFrame(%q) = %q, full filter %q", s, got, want)
				}
			}
		}
	}
}

// OSC 8 links (the embedded terminal's and the pane preview's) are kept, but
// re-emitted from their checked parts: BEL-ended, the closer without params.
func TestCleanFrameKeepsCheckedLinks(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		// the vt emulator's own form passes unchanged (fast path)
		{"a\x1b]8;;https://example.com/r?l=2#x\x07LINK\x1b]8;;\x07b", ""},
		{"\x1b]8;id=a.b:c_d-1;http://h/p\x07L\x1b]8;;\x07", ""},
		{"\x1b]8;;file:///tmp/x.go\x07L\x1b]8;;\x07\n\x1b]8;;HTTPS://E.COM\x07M\x1b]8;;\x07", ""},
		// ESC \ is normalised to BEL, closer params dropped
		{"\x1b]8;;http://e.com\x1b\\L\x1b]8;id=1;\x1b\\", "\x1b]8;;http://e.com\x07L\x1b]8;;\x07"},
		// a link still open at a newline or at the end is closed there
		{"\x1b]8;;http://e.com\x07L\nM", "\x1b]8;;http://e.com\x07L\x1b]8;;\x07\nM"},
		{"\x1b]8;;http://e.com\x07L", "\x1b]8;;http://e.com\x07L\x1b]8;;\x07"},
		// a dropped OSC 8 (or any dropped string) closes the open link
		{"\x1b]8;;http://e.com\x07L\x1b]8;;javascript:x\x07M", "\x1b]8;;http://e.com\x07L\x1b]8;;\x07M"},
		// a later dirty byte in a row with an open link
		{"\x1b]8;;http://e.com\x07L\x07M", "\x1b]8;;http://e.com\x07LM\x1b]8;;\x07"},
		// a closer with no link open goes
		{"a\x1b]8;;\x07b", "ab"},
	} {
		want := tc.want
		if want == "" {
			want = tc.in
		}
		if got := CleanFrame(tc.in); got != want {
			t.Errorf("CleanFrame(%q)\n got %q\nwant %q", tc.in, got, want)
		}
	}
}

func TestCleanFrameKeepsLongSGRDropsOverlong(t *testing.T) {
	long := "\x1b[" + strings.Repeat("1;", 60) + "1m" // > maxSGR, < maxFrameSGR
	if got := CleanFrame(long + "x"); got != long+"x" {
		t.Fatalf("long SGR dropped: %q", got)
	}
	over := "\x1b[" + strings.Repeat("1;", 200) + "1m"
	if got := CleanFrame(over + "x"); got != "x" {
		t.Fatalf("overlong SGR kept: %q", got)
	}
}

func TestCleanFrameCleanFrameDoesNotAllocate(t *testing.T) {
	frame := strings.Repeat("\x1b[1;38;2;1;2;3m● session title\x1b[0m  café ✓\n", 50)
	if n := testing.AllocsPerRun(100, func() { _ = CleanFrame(frame) }); n != 0 {
		t.Fatalf("clean frame: %v allocs, want 0", n)
	}
}

func BenchmarkCleanFrame(b *testing.B) {
	frame := strings.Repeat("\x1b[1;38;2;1;2;3m● session title\x1b[0m  café ✓ "+strings.Repeat("x", 100)+"\n", 50)
	b.ReportAllocs()
	b.SetBytes(int64(len(frame)))
	for i := 0; i < b.N; i++ {
		_ = CleanFrame(frame)
	}
}
