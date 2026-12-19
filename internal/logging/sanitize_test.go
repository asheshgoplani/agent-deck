package logging

import "testing"

func TestSanitizeValue(t *testing.T) {
	cases := []struct {
		name  string
		in    string
		want  string
		dirty bool // sanity check: dirty input must not equal itself after sanitizing
	}{
		{name: "empty", in: "", want: ""},
		{name: "clean", in: "my-session-42", want: "my-session-42"},
		{name: "newline", in: "evil\nfake_log_line=1", want: `evil\nfake_log_line=1`, dirty: true},
		{name: "carriage_return", in: "evil\r\ninjected", want: `evil\r\ninjected`, dirty: true},
		{name: "tab_preserved", in: "col1\tcol2", want: "col1\tcol2"},
		{name: "control_char", in: "bad\x00value", want: "bad�value", dirty: true},
		{name: "unicode_preserved", in: "sess-éè", want: "sess-éè"},
		// Rebuilding rune by rune replaces undecodable bytes. Intentional: raw
		// invalid bytes are exactly what corrupts a log stream.
		{name: "invalid_utf8_replaced", in: "bad-\xff-byte", want: "bad-\uFFFD-byte", dirty: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeValue(tc.in)
			if got != tc.want {
				t.Fatalf("SanitizeValue(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if tc.dirty && got == tc.in {
				t.Fatalf("SanitizeValue(%q) left the injected control character untouched", tc.in)
			}
		})
	}
}

func TestSanitizeValue_CleanInputRoundTrips(t *testing.T) {
	for _, in := range []string{"", "my-session-42", "col1\tcol2", "sess-\u00e9\u00e8", "/path/to/thing:42"} {
		if got := SanitizeValue(in); got != in {
			t.Fatalf("SanitizeValue(%q) = %q, want the value unchanged", in, got)
		}
	}
}

func TestSanitizeValueUnicodeControls(t *testing.T) {
	if got := SanitizeValue("a\u0085b\u009bc\u2028d\u2029e"); got != "a�b�c�d�e" {
		t.Errorf("record separators and C1 controls survived: %q", got)
	}
}

func BenchmarkSanitizeValueSessionField(b *testing.B) {
	for b.Loop() {
		SanitizeValue("/work/projects/my-repository")
	}
}
