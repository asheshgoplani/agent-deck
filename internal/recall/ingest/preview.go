package ingest

import (
	"github.com/asheshgoplani/agent-deck/internal/recall"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// previewWithheld replaces a card preview whose two scrub orders disagree.
const previewWithheld = "[preview withheld]"

// cardPreview builds the stored card preview from the FULL first prompt: it
// is scrubbed before it is clipped, so a secret that crosses the clip limit
// is redacted whole instead of leaving a fragment the scrubber cannot
// recognise. Remote recall forwards the stored text as is.
//
// CleanText-then-Scrub and Scrub-then-CleanText-then-Scrub agree on any text
// without control or invisible bytes. They disagree only when such a byte
// interacts with a secret-shaped run (an escape eaten before a token, a
// zero-width byte gluing one), and then no single order is safe, so the
// preview is dropped (fail closed).
func cardPreview(full string) string {
	a := trace.Scrub(termtext.CleanText(full))
	b := trace.Scrub(termtext.CleanText(trace.Scrub(full)))
	if a != b {
		return previewWithheld
	}
	// CleanText also destroys secrets it cannot see whole: an escape sequence
	// swallows a character of a token, leaving pieces too short for any rule.
	// Both orders then agree and the pieces would pass. When cleaning changed
	// the text and a long token-shaped run is left, drop the preview as well.
	if cleaned := termtext.CleanText(full); cleaned != full && longRun(cleaned, 16) {
		return previewWithheld
	}
	clipped := recall.ClipBytes(a, previewChars)
	if len(clipped) < len(a) && wordLike(a[len(clipped)]) {
		// The clip cut a word-like run: drop its head too.
		end := len(clipped)
		for end > 0 && wordLike(clipped[end-1]) {
			end--
		}
		clipped = clipped[:end]
	}
	return clipped
}

func wordLike(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		c == '+' || c == '/' || c == '_' || c == '-' || c == '='
}

// longRun reports whether s holds n or more consecutive word-like bytes.
func longRun(s string, n int) bool {
	run := 0
	for i := 0; i < len(s); i++ {
		if wordLike(s[i]) {
			if run++; run >= n {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}
