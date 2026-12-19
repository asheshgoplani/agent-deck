package termtext

import (
	"math/rand"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// framePieces mixes text, SGR, links the pane renderer tagged, untagged and
// wrongly tagged links in every form, links CleanFrame must drop for their
// shape and every other kind of escape and control.
var framePieces = []string{
	"a", "plain text ", "é", "漢字", "😀", "👨\u200d👩\u200d👧", "\t", "\n", "\n", " ",
	"\x1b[0m", "\x1b[1;38;2;10;20;30m", "\x1b[4:3m", "\x1b[m", "\x1b[" + strings.Repeat("1;", 130) + "1m",
	"\x1b]8;" + linkTag + ";https://example.com/r?l=2\x07", "\x1b]8;" + linkTag + ":id=x:y;http://h/p\x07",
	"\x1b]8;" + linkTag + ";file:///tmp/a\x1b\\", "\x1b]8;" + linkTag + ":id=1;\x07", "\x1b]8;" + linkTag + "x;http://h\x07",
	"\x1b]8;deckp=AAAAAAAAAAAAAAAAAAAAAAAAAA;http://h\x07", "\x1b]8;x:" + linkTag + ";http://h\x07",
	"\x1b]8;;https://example.com/r?l=2\x07", "\x1b]8;;\x07", "\x1b]8;id=x:y;http://h/p\x07",
	"\x1b]8;;file:///tmp/a\x1b\\", "\x1b]8;;\x1b\\", "\x1b]8;id=1;\x07", "\x1b]8;;HTTP://E.COM\x07",
	"\x1b]8;;javascript:alert(1)\x07", "\x1b]8;;http://a b\x07", "\x1b]8;a;b;http://h\x07",
	"\x1b]8;;http://h", "\x1b]8;;http://h\x9c", "\u009d8;;http://h\u009c", "\x1b]8;;http://h/\u00e9\x07",
	"\x1b]8;;http://" + strings.Repeat("x", maxLinkURI) + "\x07", "\x1b]8;" + strings.Repeat("p", maxLinkParams+1) + ";http://h\x07",
	"\x1b]8;;ftp://h\x07", "\x1b]8;;http://\x07", "\x1b]8;;http://h\x1b",
	"\x1b]52;c;ZXZpbA==\x07", "\x1b]0;title\x1b\\", "\x1b[2;2H", "\x1b[?7l", "\x1b[?1049h", "\x1b[r", "\x1b[K",
	"\x1bPq#0\x1b\\", "\x1b_Gx\x1b\\", "\x1b^pm\x07", "\x1bXsos\x07", "\x9b2J", "\u009b2J", "\u009d52;c;x\u009c",
	"\x1b", "\x1b]", "\x1b[", "\x07", "\r", "\x18", "\x1a", "\x7f", "\x00", "\u202e", "\u200b", "\ufeff",
	"\xff", "\xc0\x9b", "\xe6\xbc", "\x1b(0", "\x1bc", "\x1b[6n", "\x1b[>4;2m",
}

func randomFrame(r *rand.Rand) string {
	var b strings.Builder
	for n := r.Intn(14); n >= 0; n-- {
		if r.Intn(8) == 0 {
			b.WriteByte(byte(r.Intn(256)))
			continue
		}
		b.WriteString(framePieces[r.Intn(len(framePieces))])
	}
	return b.String()
}

// checkCleanFrame checks every property CleanFrame promises for one input.
func checkCleanFrame(t *testing.T, in string) {
	t.Helper()
	out := CleanFrame(in)
	f := filter{keepSGR: true, frame: true}
	f.feed([]byte(in))
	f.finish()
	if full := string(f.out); full != out {
		t.Fatalf("fast path differs from full filter for %q:\n%q\n%q", in, out, full)
	}
	// Idempotent up to the tag: the kept links, tagged again, come out the same.
	if again := CleanFrame(TagLinks(out)); again != out {
		t.Fatalf("not idempotent for %q: %q -> %q", in, out, again)
	}
	// Provenance: with the tag taken out of the input (data cannot know it),
	// no link at all comes out.
	if untagged := CleanFrame(strings.ReplaceAll(in, linkTag, "deckp=GUESS")); strings.Contains(untagged, "\x1b]") {
		t.Fatalf("untagged link out for %q: %q", in, untagged)
	}
	if strings.Count(out, "\n") != strings.Count(in, "\n") {
		t.Fatalf("row count changed for %q: %q", in, out)
	}
	if !utf8.ValidString(out) {
		t.Fatalf("invalid UTF-8 out for %q: %q", in, out)
	}
	// Only text, \n, \t, SGR and checked OSC 8, links balanced per row.
	if strings.Contains(out, linkTag) {
		t.Fatalf("tag leaked for %q: %q", in, out)
	}
	open := false
	for i := 0; i < len(out); {
		c := out[i]
		switch {
		case c == '\n':
			if open {
				t.Fatalf("link spans a row for %q: %q", in, out)
			}
			i++
		case c == 0x1b && strings.HasPrefix(out[i:], "\x1b["):
			j := i + 2
			for j < len(out) && (out[j] >= '0' && out[j] <= '9' || out[j] == ';' || out[j] == ':') {
				j++
			}
			if j >= len(out) || out[j] != 'm' || j-i > maxFrameSGR {
				t.Fatalf("non-SGR CSI out for %q: %q", in, out[i:])
			}
			i = j + 1
		case c == 0x1b && strings.HasPrefix(out[i:], "\x1b]8;"):
			end := strings.IndexByte(out[i:], 0x07)
			if end < 0 {
				t.Fatalf("unended OSC 8 for %q: %q", in, out[i:])
			}
			params, uri, ok := parseLink(out[i+2 : i+end])
			if !ok || strings.ContainsAny(out[i+2:i+end], "\x1b\x07") {
				t.Fatalf("unchecked OSC 8 out for %q: %q", in, out[i:i+end+1])
			}
			if uri == "" {
				if !open || params != "" {
					t.Fatalf("stray closer for %q: %q", in, out)
				}
				open = false
			} else {
				open = true
			}
			i += end + 1
		default:
			r, size := utf8.DecodeRuneInString(out[i:])
			if r == 0x1b || r == '\r' || r == 0x7f || (r < 0x20 && r != '\t') ||
				unicode.IsControl(r) && r != '\t' || isBidiControl(r) || isInvisibleSeparator(r) {
				t.Fatalf("control %q out for %q: %q", r, in, out)
			}
			i += size
		}
	}
	if open {
		t.Fatalf("link left open at the end for %q: %q", in, out)
	}
	// Rows are independent: filtering each input row alone gives the same
	// row, so nothing on one row (a cut sequence, a link) alters another.
	rows := strings.Split(in, "\n")
	outRows := strings.Split(out, "\n")
	for k, row := range rows {
		if got := CleanFrame(row); got != outRows[k] {
			t.Fatalf("row %d not independent for %q: alone %q, in frame %q", k, in, got, outRows[k])
		}
	}
}

func TestCleanFrameRandom(t *testing.T) {
	n := 200000
	if testing.Short() {
		n = 20000
	}
	r := rand.New(rand.NewSource(3655))
	for i := 0; i < n; i++ {
		checkCleanFrame(t, randomFrame(r))
	}
}

func FuzzCleanFrame(f *testing.F) {
	for _, p := range framePieces {
		f.Add("x" + p + "y\nz")
	}
	f.Fuzz(func(t *testing.T, in string) { checkCleanFrame(t, in) })
}
