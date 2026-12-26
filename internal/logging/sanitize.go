package logging

import (
	"strings"
	"unicode"
)

// SanitizeValue keeps a user-supplied log field on one line even after a
// reader decodes the JSON record. Escape CR and LF explicitly (also recognized
// by CodeQL), keep horizontal tabs for existing column formatting, and replace
// other controls, Unicode line/paragraph separators and invalid UTF-8.
func SanitizeValue(s string) string {
	s = strings.ReplaceAll(s, "\r", `\r`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return strings.Map(func(r rune) rune {
		if (r != '\t' && unicode.IsControl(r)) || r == '\u2028' || r == '\u2029' {
			return unicode.ReplacementChar
		}
		return r
	}, s)
}
