package tmux

import "testing"

func TestIndexDetachKeyReturnsTheEarliestEncoding(t *testing.T) {
	for data, want := range map[string]int{
		"a\x1b[113;5ub\x11":           1,
		"\x1b[113;5u\x1b[27;5;113~":   0,
		"ab\x1b[27;5;113~\x1b[113;5u": 2,
		"\x11\x1b[113;5u":             0,
		"plain":                       -1,
	} {
		if got := IndexDetachKey([]byte(data), 0x11); got != want {
			t.Errorf("IndexDetachKey(%q) = %d, want %d", data, got, want)
		}
	}
}
