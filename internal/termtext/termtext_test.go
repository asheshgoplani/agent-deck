package termtext

import (
	"testing"
	"unicode/utf8"
)

func TestClean(t *testing.T) {
	tests := map[string]string{
		"plain name":                        "plain name",
		"\x1b]52;c;aGk=\x07clip":            "]52;c;aGk=clip",
		"\x1b[2J\x1b[Hwipe":                 "[2J[Hwipe",
		"a\r\nb\tc":                         "abc",
		"csi\u009b31m":                      "csi31m",
		"del\x7f":                           "del",
		"evil‮gnp.exe":                      "evilgnp.exe",
		"⁦iso⁩ ‏mark":                       "iso mark",
		"emoji 🦀 and ünïcode stay":          "emoji 🦀 and ünïcode stay",
		"\xff":                              "�",
		"zw\u200Bsp\uFEFFace\u2028x\u2029y": "zwspacexy",
		"family 👨\u200D👩\u200D👧 kept":       "family 👨\u200D👩\u200D👧 kept",
	}
	for in, want := range tests {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSkipEscape(t *testing.T) {
	next := func(s string) func(int) (rune, int, bool) {
		return func(at int) (rune, int, bool) {
			if at >= len(s) {
				return 0, 0, false
			}
			r, n := utf8.DecodeRuneInString(s[at:])
			return r, n, true
		}
	}
	for _, tc := range []struct {
		in   string // ESC at 0
		want int    // end of the sequence
	}{
		{"\x1b[1;32mok", 7},
		{"\x1b[?25lx", 6},
		{"\x1b[201~x", 6},
		{"\x1b[", 2},
		{"\x1b]52;c;eA==\x07x", 12},
		{"\x1b]8;;file:///x\x1b\\x", 16},
		{"\x1b]0;t\u009cx", 7},
		{"\x1b]0;t\nx", 5},
		{"\x1bPq\x1b\\x", 5},
		{"\x1b7x", 2},
		{"\x1b(Bx", 3},
		{"\x1b\x1b[2J", 1},
		{"\x1b", 1},
		{"\x1bé", 1},
	} {
		if got := SkipEscape(next(tc.in), 1); got != tc.want {
			t.Errorf("SkipEscape(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}
