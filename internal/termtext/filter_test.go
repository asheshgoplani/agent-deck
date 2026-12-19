package termtext

import (
	"bytes"
	"strings"
	"testing"
)

func TestCleanField_DropsWholeSequences(t *testing.T) {
	tests := map[string]string{
		"plain":                         "plain",
		"e\x1b]52;c;cHduZWQ=\a\x1b[2J":  "e",
		"systemd\x1b[2J":                "systemd",
		"\x1b]52;c;cHduZWQ=\x1b\\after": "after",
		"\x1b]8;;file:///tmp/x\x1b\\link\x1b]8;;\x1b\\": "link",
		"csi\u009b31mred":             "csired",
		"raw\x9b2Jc1":                 "rawc1",
		"osc\u009d0;title\u009cend":   "oscend",
		"a\r\nb\tc":                   "abc",
		"evil\u202egnp.exe":           "evilgnp.exe",
		"zw\u200bsp":                  "zwsp",
		"\xff":                        "\uFFFD",
		"🦀 ünï":                       "🦀 ünï",
		"esc at end\x1b":              "esc at end",
		"\x1b(Bcharset":               "charset",
		"\x1b7save":                   "save",
		"unterminated \x1b]0;t\nnext": "unterminated next",
		"csi\x1b[1;2\x18cancel":       "csicancel",
	}
	for in, want := range tests {
		if got := CleanField(in); got != want {
			t.Errorf("CleanField(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanText_KeepsLinesDropsSequences(t *testing.T) {
	tests := map[string]string{
		"boom\x1b]52;c;cHduZWQ=\a\nline 2\tx": "boom\nline 2\tx",
		"crlf\r\nline":                        "crlf\nline",
		"10%\r50%\r100%\n":                    "10%\n50%\n100%\n",
		"trailing cr\r":                       "trailing cr\n",
		"C:\\build\\run {create|move} \"q":    "C:\\build\\run {create|move} \"q",
		"\x1b[31mred\x1b[0m":                  "red",
		"bell\a del\x7f":                      "bell del",
	}
	for in, want := range tests {
		if got := CleanText(in); got != want {
			t.Errorf("CleanText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanKeepSGR_KeepsColoursOnly(t *testing.T) {
	tests := map[string]string{
		"\x1b[31mred\x1b[0m":                                        "\x1b[31mred\x1b[0m",
		"\x1b[38;2;1;2;3mrgb\x1b[38:5:1mx\x1b[m":                    "\x1b[38;2;1;2;3mrgb\x1b[38:5:1mx\x1b[m",
		"\x1b]8;;file:///tmp/x\x1b\\link\x1b]8;;\x1b\\ \x1b[31mred": "link \x1b[31mred",
		"\x1b]8;id=1;https://e.x\alink\x1b]8;;\a":                   "link",
		"\x1b[2J\x1b[Hwipe":                                         "wipe",
		"\x1b[?1049hscreen":                                         "screen",
		"\x1b]52;c;cHduZWQ=\aclip":                                  "clip",
		"\u009b31m8bit":                                             "8bit",
		"\x1b[>31mprivate":                                          "private",
		"line1\nline2":                                              "line1\nline2",
	}
	for in, want := range tests {
		if got := CleanKeepSGR(in); got != want {
			t.Errorf("CleanKeepSGR(%q) = %q, want %q", in, got, want)
		}
	}
}

// The stream gives what CleanText gives, whatever the write boundaries.
func TestWriter_SameAsCleanTextAtEveryCut(t *testing.T) {
	inputs := []string{
		"ok\x1b]52;c;cHduZWQ=\a\x1b[2Jdone\r\nnext \u009b31mx ünï 🦀\r",
		"\x1b]8;;file:///x\x1b\\link\x1b]8;;\x1b\\\tend",
		"cut é",
	}
	for _, in := range inputs {
		want := CleanText(in)
		for cut := 0; cut <= len(in); cut++ {
			var buf bytes.Buffer
			w := NewWriter(&buf)
			_, _ = w.Write([]byte(in[:cut]))
			_, _ = w.Write([]byte(in[cut:]))
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if buf.String() != want {
				t.Fatalf("cut %d of %q: got %q, want %q", cut, in, buf.String(), want)
			}
		}
	}
}

func TestWriter_CloseFlushesPartialUTF8AndCR(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	_, _ = w.Write([]byte("tail \xc3"))
	if strings.Contains(buf.String(), "\uFFFD") {
		t.Fatalf("partial rune written before Close: %q", buf.String())
	}
	_ = w.Close()
	if got := buf.String(); got != "tail \uFFFD" {
		t.Fatalf("after Close: %q, want the held byte shown as U+FFFD", got)
	}
	buf.Reset()
	w = NewWriter(&buf)
	_, _ = w.Write([]byte("progress\r"))
	_ = w.Close()
	if got := buf.String(); got != "progress\n" {
		t.Fatalf("trailing CR after Close: %q", got)
	}
}

func TestSafe(t *testing.T) {
	if !Safe("work/sub group ü") || Safe("work\x1b[2J") || Safe("a\u200bb") || Safe("a\nb") {
		t.Fatal("Safe misjudged")
	}
}

func TestCleanUTF8With0x9CInControlString(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"check mark emoji in OSC title", "\x1b]0;Build ✅ passed\x07ok", "ok"},
		{"U-umlaut in OSC title", "\x1b]0;Über\x07ok", "ok"},
		{"CJK with 0x9c continuation byte in OSC-8 URL", "\x1b]8;;https://example.com/东/p\x1b\\link\x1b]8;;\x1b\\", "link"},
		{"rune with 0x9c followed by 0x9b in OSC title", "\x1b]0;▛title\x07visible", "visible"},
		{"raw 8-bit ST terminates control string", "\x1b]0;t\x9cok", "ok"},
		{"UTF-8 U+009C ST terminates control string", "\x1b]0;t\u009cok", "ok"},
		{"cut UTF-8 inside control string dropped on finish", "\x1b]0;cut \xc3", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CleanText(tc.in); got != tc.want {
				t.Fatalf("CleanText(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if got := CleanField(tc.in); got != tc.want {
				t.Fatalf("CleanField(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if got := CleanKeepSGR(tc.in); got != tc.want {
				t.Fatalf("CleanKeepSGR(%q) = %q, want %q", tc.in, got, tc.want)
			}
			for cut := 0; cut <= len(tc.in); cut++ {
				var buf bytes.Buffer
				w := NewWriter(&buf)
				_, _ = w.Write([]byte(tc.in[:cut]))
				_, _ = w.Write([]byte(tc.in[cut:]))
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				if buf.String() != tc.want {
					t.Fatalf("Writer cut %d of %q = %q, want %q", cut, tc.in, buf.String(), tc.want)
				}
			}
		})
	}
}

func TestCleanKeepSGRPlainLineDoesNotAllocate(t *testing.T) {
	s := "plain notes line with /paths and 123"
	if n := testing.AllocsPerRun(100, func() { _ = CleanKeepSGR(s) }); n != 0 {
		t.Fatalf("allocs = %v, want 0", n)
	}
	if CleanKeepSGR(s) != s {
		t.Fatal("plain line changed")
	}
}
