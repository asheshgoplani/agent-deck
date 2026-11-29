package tmux

import (
	"strings"
	"testing"
)

// A message body is text. An ESC[201~ inside it ended the bracketed paste
// early, so the rest of the body reached the composer as keystrokes and one
// `session send` became several submissions. ESC, the other C0 controls
// (except TAB and LF), DEL and C1 must never reach a tmux call.
func TestSendKeysAndEnter_StripsControlBytes(t *testing.T) {
	large := strings.Repeat("filler text for the paste path. ", canonicalSafeBytes/32+1)
	cases := map[string]string{
		"single line":  "hello\x1b[201~INJECTED",
		"multi line":   "hello\x1b[201~\nINJECTED LINE",
		"large":        large + "\x1b[201~\nINJECTED LINE",
		"other c0/c1":  "a\x00b\x07c\x08d\x7fe\u009b201~f\x1b]52;c;eA==\x07g\tTAB",
		"bare esc end": "trailing\x1b",
	}
	for name, msg := range cases {
		t.Run(name, func(t *testing.T) {
			calls := recordTransport(t)
			s := &Session{Name: "ctl-strip"}
			if err := s.SendKeysAndEnter(msg); err != nil {
				t.Fatalf("SendKeysAndEnter: %v", err)
			}
			for _, c := range *calls {
				parts := append(append([]string(nil), c.argv...), c.stdin.String())
				for _, p := range parts {
					if bad := firstControl(p); bad >= 0 {
						t.Fatalf("control byte %#x reached tmux in %v (stdin %q)", bad, c.argv, c.stdin.String())
					}
				}
			}
			got := deliveredBytes(*calls)
			got = strings.TrimSuffix(strings.TrimPrefix(got, pasteStart), pasteEnd)
			if strings.Contains(got, pasteEnd) {
				t.Fatalf("body ended the bracketed paste early: %q", got)
			}
			if strings.Contains(msg, "INJECTED") && !strings.Contains(got, "INJECTED") {
				t.Fatalf("text around the control bytes was dropped: %q", got)
			}
		})
	}
}

// firstControl returns the first rune of s that is ESC, a C0 control other
// than TAB or LF, DEL or C1, or -1.
func firstControl(s string) rune {
	for _, r := range s {
		if r == '\t' || r == '\n' {
			continue
		}
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return r
		}
	}
	return -1
}

func TestStripMessageControls(t *testing.T) {
	for in, want := range map[string]string{
		"plain text, ünïcödé ✓": "plain text, ünïcödé ✓",
		"tab\tand\nnewline":     "tab\tand\nnewline",
		"\x1b\x1b[201~ab\x1b":   "[201~ab",
		"x\x9b201~y":            "x201~y", // stray 8-bit CSI byte
		"x\u009b201~y":          "x201~y", // encoded C1 CSI
		"keep\xffstray":         "keep\xffstray",
		"":                      "",
	} {
		if got := stripMessageControls(in); got != want {
			t.Errorf("stripMessageControls(%q) = %q, want %q", in, got, want)
		}
	}
}

// InsertTextToPrimaryWindow types text into the composer and never presses
// Enter; an ESC sequence in that text must not reach the pane either (it
// could submit, clear or drive the composer). Its caller cleans the line
// already; this is the second layer.
func TestInsertTextToPrimaryWindow_StripsControlBytes(t *testing.T) {
	calls := recordTransport(t)
	s := &Session{Name: "ctl-strip-insert"}
	if err := s.InsertTextToPrimaryWindow("ref\x1b[201~\x1b]52;c;eA==\x07 tail\x00"); err != nil {
		t.Fatalf("InsertTextToPrimaryWindow: %v", err)
	}
	for _, c := range *calls {
		for _, p := range c.argv {
			if bad := firstControl(p); bad >= 0 {
				t.Fatalf("control byte %#x reached tmux in %q", bad, c.argv)
			}
		}
	}
	if got := deliveredBytes(*calls); !strings.Contains(got, "ref[201~]52;c;eA== tail") {
		t.Fatalf("text around the control bytes was not kept: %q", got)
	}
}

// SendKeys is the raw keystroke primitive of insert mode: a human's arrow
// key arrives as ESC[C and must still reach the pane unchanged.
func TestSendKeys_KeepsInsertModeKeystrokes(t *testing.T) {
	calls := recordTransport(t)
	s := &Session{Name: "ctl-keep-keys"}
	if err := s.SendKeys("\x1b[C"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	if len(*calls) != 1 || !strings.Contains(strings.Join((*calls)[0].argv, " "), "\x1b[C") {
		t.Fatalf("arrow key not forwarded as is: %q", argvs(*calls))
	}
}
