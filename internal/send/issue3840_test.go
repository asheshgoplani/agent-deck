package send

import (
	"strings"
	"testing"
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
