package send

import (
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"
)

// Captured from Claude Code 2.1.358. The second send consumes a blank
// row above the composer. At 48 columns Claude splits words mid-path.
func TestIssue3840(t *testing.T) {
	for _, c := range []struct{ name, msg string }{
		{"gap", "Second message.\nReply with A6"},
		{"path", "look at /home/user/averyveryverylongpath/withoutanyspace/thathastobreak/somewhere/inside/theword/file.go:123\nand say ok"},
		{"wide", "阅读 📁 https://example.invalid/" + strings.Repeat("abcde", 14) + "\n次の行です"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, a := read3840(t, c.name+".before"), read3840(t, c.name+".typed")
			n, k, e := submit3840(t, GateClaude, b, a, c.msg)
			if n != 1 || k != 1 || e != nil {
				t.Fatalf("paste=%d enter=%d err=%v", n, k, e)
			}
			for _, changed := range []string{"Allow access?\n" + a, a + "Enter to select\n", strings.Replace(a, "❯\u00a0", "❯\u00a0X", 1)} {
				if _, k, e := submit3840(t, GateClaude, b, changed, c.msg); k != 0 || e == nil {
					t.Errorf("changed frame: enter=%d err=%v", k, e)
				}
			}
		})
	}
}

func TestIssue3840RowBoundaries(t *testing.T) {
	rows := []string{"❯\u00a0a b", "  cd", "  ef"}
	for _, msg := range []string{"a b cd\nef", "a b\ncdef", "a bcd ef"} {
		if !claudeDraftMatches(rows, msg) {
			t.Errorf("did not match %q", msg)
		}
	}
	for _, msg := range []string{"ab cd\nef", "a  b cd\nef", "a b  cd\nef", "a bc\nef", "a b cd\nefg", "a b cd\nef\n"} {
		if claudeDraftMatches(rows, msg) {
			t.Errorf("unexpected match for %q", msg)
		}
	}
}

func TestIssue3840Echo(t *testing.T) {
	b, a := read3840(t, "empty.txt"), read3840(t, "typed.txt")
	msg := "first\nsecond"
	t.Run("extra blank", func(t *testing.T) {
		if claudeDraftMatches([]string{"❯\u00a0a", "", "  b", "  c"}, "a b\nc") {
			t.Fatal("blank consumed a space")
		}
	})
	t.Run("retained space", func(t *testing.T) {
		if !claudeDraftMatches([]string{"❯\u00a0a", "   next", "  c"}, "a next\nc") {
			t.Fatal("lost space")
		}
	})
	t.Run("wide title", func(t *testing.T) {
		title := func(s string) string {
			return strings.Replace(s, strings.Repeat("─", 100), strings.Repeat("─", 93)+" 项目 ─", 1)
		}
		if _, k, e := submit3840(t, GateClaude, title(b), title(a), msg); k != 1 || e != nil {
			t.Fatalf("enter=%d %v", k, e)
		}
	})
	t.Run("displaced", func(t *testing.T) {
		panel := strings.Replace(a, "in Vim\n", "in Vim  \nAllow?\n\n", 1)
		panel = strings.Replace(panel, "  second", "second", 1)
		if _, k, _ := submit3840(t, GateClaude, b, panel, msg); k != 0 {
			t.Fatal("entered choice")
		}
	})
	t.Run("repaint", func(t *testing.T) {
		reads := 0
		n, k, e := r3Submit(t, r3Family{family: GateClaude}, func(s string) string {
			if s == "" {
				return b
			}
			reads++
			if reads < 3 {
				return strings.Replace(a, "second", "sec", 1)
			}
			return a
		}, msg)
		if n != 1 || k != 1 || e != nil || reads < 3 {
			t.Fatalf("paste=%d enter=%d reads=%d %v", n, k, reads, e)
		}
	})
}

func claudeDraftMatches(rows []string, msg string) bool {
	ok, _ := claudeDraftStatus(rows, msg)
	return ok
}

func TestIssue3840HistoricalHint(t *testing.T) {
	hint := "     ctrl+g to edit in Vim"
	before := []string{hint, "previous answer"}
	if newEditorHint(before, before) {
		t.Fatal("unchanged hint treated as new")
	}
	if !newEditorHint([]string{hint, "Allow?"}, []string{hint, " ◐ medium · /effort"}) {
		t.Fatal("missed changed row above rule")
	}
	b, a := read3840(t, "empty.txt"), read3840(t, "typed.txt")
	hint = strings.Repeat(" ", 77) + "ctrl+g to edit in Vim"
	b = hint + "\n" + b
	a = hint + "\n" + strings.Replace(a, hint, "Allow?", 1)
	a = strings.Replace(a, "  second", "second", 1)
	if _, k, _ := submit3840(t, GateClaude, b, a, "first\nsecond"); k != 0 {
		t.Fatal("entered choice below old hint")
	}
}

func TestIssue3840EmptyRows(t *testing.T) {
	for _, blank := range []string{"", "  "} {
		rows := []string{"❯\u00a0a", blank, "  b"}
		for _, msg := range []string{"a\nb", "a\n b"} {
			if claudeDraftMatches(rows, msg) {
				t.Errorf("accepted extra row in %q for %q", rows, msg)
			}
		}
		if !claudeDraftMatches(rows, "a\n\nb") {
			t.Errorf("lost real blank in %q", rows)
		}
	}
	if claudeDraftMatches([]string{"❯\u00a0", "  a", "  b"}, "a\nb") {
		t.Error("empty prompt consumed no newline")
	}
}

func TestIssue3840AmbiguousWidth(t *testing.T) {
	original := runewidth.DefaultCondition
	wide := runewidth.NewCondition()
	wide.EastAsianWidth = true
	runewidth.DefaultCondition = wide
	t.Cleanup(func() { runewidth.DefaultCondition = original })
	b, a := read3840(t, "empty.txt"), read3840(t, "typed.txt")
	if _, k, e := submit3840(t, GateClaude, b, a, "first\nsecond"); k != 1 || e != nil {
		t.Fatalf("enter=%d %v", k, e)
	}
}
