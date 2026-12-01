package session

import "testing"

// An escape whose value does not fit the type it decodes to is not decoded:
// a \U value past the last Unicode code point is not wrapped into a negative
// rune, and an octal escape past \377 is not cut down to one byte.
func TestSpawnDiagnostics_UnescapeOutOfRangeEscapesStayLiteral(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"largest code point decodes", `a\U0010FFFFb`, "a\U0010FFFFb"},
		{"past the last code point stays", `a\U00110000b`, `aU00110000b`},
		{"uint32 max stays", `a\UFFFFFFFFb`, `aUFFFFFFFFb`},
		{"octal 377 decodes", `a\377b`, "aÿb"},
		{"octal 400 stays", `a\400b`, `a400b`},
		{"octal 777 stays", `a\777b`, `a777b`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := unescapeSpawnPromptBackslashes(tc.in); got != tc.want {
				t.Fatalf("unescapeSpawnPromptBackslashes(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
