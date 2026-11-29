package remoteid

import (
	"strings"
	"testing"
)

func TestValidSessionID(t *testing.T) {
	for _, tc := range []struct {
		id string
		ok bool
	}{
		{"sess-1", true},
		{"abc.def:2", true},
		{"a_b", true},
		{strings.Repeat("a", MaxLen), true},
		{"", false},
		{strings.Repeat("a", MaxLen+1), false},
		{"bad id", false},
		{"abc;rm", false},
		{"a\x1bb", false},
		{"abc⁠", false},
	} {
		if got := ValidSessionID(tc.id); got != tc.ok {
			t.Errorf("ValidSessionID(%q) = %v, want %v", tc.id, got, tc.ok)
		}
	}
}
