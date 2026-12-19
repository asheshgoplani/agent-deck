package termtext

import (
	"math/rand"
	"strings"
	"testing"
)

// Issue #3639: the TUI cleans every session title on every snapshot refresh,
// so a title that is already safe must cost nothing, whatever its script.
// Before the fix only printable ASCII skipped the filter, and every CJK or
// emoji title paid for a full filter run each refresh.

// issue3639SafeUnicode are titles with nothing to drop: CJK, accents,
// combining marks, RTL scripts and emoji sequences (ZWJ, skin tones, flags,
// keycaps, variation selectors).
var issue3639SafeUnicode = []string{
	"修复登录页面的错误",
	"日本語のタイトル テスト",
	"한국어 세션 제목",
	"café résumé naïve",
	"e\u0301 combining acute, a\u0308",
	"مرحبا بالعالم",
	"שלום עולם",
	"हिन्दी देवनागरी",
	"ไทย ภาษา",
	"fork of 🚀 rocket",
	"👍🏽 skin tone",
	"👩\u200d💻 ZWJ coder",
	"👨\u200d👩\u200d👧\u200d👦 family",
	"🇯🇵🇺🇸 flags",
	"1\ufe0f\u20e3 keycap",
	"❤\ufe0f variation selector",
	"zwnj\u200cstays",
	"replacement \ufffd char is valid",
	"max rune \U0010FFFF",
	"",
}

// issue3639Nasty are inputs the filter must still see: controls, escape
// sequences, C1 (encoded and raw), bidi, invisible separators, broken UTF-8,
// encoded surrogates and overlong encodings, each mixed with non-ASCII text.
var issue3639Nasty = []string{
	"标题\x1b[2J",
	"标题\x1b]52;c;cHduZWQ=\a后",
	"🚀\u009b31m红",
	"日本\x9b2J語",
	"日本\u009d0;t\u009c語",
	"عربي\u202egnp.exe",
	"مرحبا\u061c",
	"עברית\u200f",
	"中\u2066文\u2069",
	"零\u200b宽",
	"\ufeffBOM 标题",
	"行\u2028分",
	"段\u2029落",
	"换\n行",
	"回\r车",
	"制\t表",
	"删\x7f除",
	"空\x00字",
	"bad \xff utf8 漢",
	"cut \xe6\x97",
	"surrogate \xed\xa0\x80 漢",
	"overlong \xc0\xaf 漢",
	"c1 encoded \u0085 next line",
	"\x1b",
	"🚀\x1b",
}

func TestIssue3639CleanFieldSafeUnicodeNoAllocs(t *testing.T) {
	for _, s := range issue3639SafeUnicode {
		allocs := testing.AllocsPerRun(100, func() {
			_ = CleanField(s)
		})
		if allocs != 0 {
			t.Errorf("CleanField(%q) allocs = %v, want 0", s, allocs)
		}
	}
}

func TestIssue3639CleanFieldFastPathMatchesFilter(t *testing.T) {
	check := func(s string) {
		t.Helper()
		want := Clean(run(s, false))
		if got := CleanField(s); got != want {
			t.Fatalf("CleanField(%q) = %q, want the filter's %q", s, got, want)
		}
	}
	for _, s := range issue3639SafeUnicode {
		check(s)
		// A safe title must come back unchanged, not just equal to itself
		// after cleaning twice.
		if got := CleanField(s); got != s {
			t.Errorf("CleanField(%q) = %q, want it unchanged", s, got)
		}
	}
	for _, s := range issue3639Nasty {
		check(s)
		if CleanField(s) == s {
			t.Errorf("CleanField(%q) returned it unchanged; it has something to drop", s)
		}
	}

	// Fuzz-ish: random mixes of safe runes, controls, sequences and broken
	// bytes, with a fixed seed so a failure reproduces.
	pieces := []string{
		"a", "Z", " ", "~", "漢", "字", "é", "e\u0301", "ع", "א", "🚀", "👍🏽",
		"👩\u200d💻", "🇯🇵", "1\ufe0f\u20e3", "\u200c", "\u200d", "\ufffd",
		"\x1b", "[", "]", "2J", "m", "\a", "\\", "\r", "\n", "\t", "\x00",
		"\x7f", "\u0085", "\u009b", "\u009c", "\u009d", "\x9b", "\x9c",
		"\xff", "\xe6", "\x97", "\xed\xa0\x80", "\xc0\xaf", "\u202e",
		"\u061c", "\u200e", "\u2066", "\u200b", "\ufeff", "\u2028", "\u2029",
	}
	rng := rand.New(rand.NewSource(3639))
	for i := 0; i < 20000; i++ {
		var b strings.Builder
		for n := rng.Intn(12); n >= 0; n-- {
			b.WriteString(pieces[rng.Intn(len(pieces))])
		}
		check(b.String())
	}
}

// FuzzIssue3639CleanFieldFastPath runs the seeds under go test; with -fuzz
// it searches for an input where the fast path and the filter disagree.
func FuzzIssue3639CleanFieldFastPath(f *testing.F) {
	for _, s := range issue3639SafeUnicode {
		f.Add(s)
	}
	for _, s := range issue3639Nasty {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if got, want := CleanField(s), Clean(run(s, false)); got != want {
			t.Fatalf("CleanField(%q) = %q, want the filter's %q", s, got, want)
		}
	})
}
