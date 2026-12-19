// Package previewtext derives the card preview text from a first prompt:
// scrub, clip, and drop a trailing run that may be the start of a cut
// secret. Ingest (stored preview) and card sync (export/import) share it,
// so one derivation and one placeholder cover every path.
package previewtext

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/recall"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// PreviewChars is the card preview clip.
const PreviewChars = 200

// fragmentMin is the shortest trailing run syncPreview drops: a shorter
// piece is below every length gate of the scrubber (the shortest, a
// Bearer/Basic value, is 6) and too short to identify a secret.
const fragmentMin = 6

// redactedMarker is trace.Scrub's replacement text.
const redactedMarker = "[redacted]"

// previewWindow is how much of a prompt IngestPreview scrubs: the preview
// plus a margin that holds any secret the scrub rules recognise whole
// (the longest fixed-size ones are under 100 bytes; an unbounded blob or
// value is redacted from its first 40 bytes on). Scrubbing only this
// window keeps ingest linear in the preview size, not the prompt size.
const previewWindow = PreviewChars + 512

// IngestPreview is the card preview ingest stores, derived from the first
// prompt full. bodyClipped reports that full is itself a cut of the prompt
// (the msg body clip), so its end may lie inside a secret. It is the same
// derivation as exportPreview, so a stored preview and a synced one agree.
func IngestPreview(full string, bodyClipped bool) string {
	full = strings.TrimSpace(full)
	if len(full) > previewWindow {
		full = recall.ClipBytes(full, previewWindow)
		bodyClipped = true
	}
	out := Preview(full, bodyClipped)
	// A stored preview is served as is (local show, remote recall), so it
	// must also hold no piece of a secret that cleaning split: an escape
	// swallows a character of a token and both scrub orders then agree on
	// pieces below every length gate. When cleaning (apart from CRLF line
	// ends and a leading BOM, routine in pasted text) changed the text and a
	// long token-like run is left, withhold the preview.
	plain := strings.ReplaceAll(strings.TrimPrefix(full, "\ufeff"), "\r\n", "\n")
	if cleaned := termtext.CleanText(plain); cleaned != plain && hasRun(cleaned, 16) {
		return LegacyPlaceholder
	}
	return out
}

// hasRun reports whether s holds n or more consecutive secret-alphabet bytes.
func hasRun(s string, n int) bool {
	run := 0
	for i := 0; i < len(s); i++ {
		if isBase64Byte(s[i]) || isTokenByte(s[i]) {
			if run++; run >= n {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}

// BodyClipped reports that a stored msg body of n bytes may have been cut
// at the body clip.
func BodyClipped(n int) bool { return n > recall.TextClipBytes-utf8.UTFMax }

// Preview is scrub, then clip, then drop a trailing cut run: the one
// derivation shared by export and ingest. Only a window of full is scrubbed;
// a window cut is treated as a cut like the body clip is.
func Preview(full string, cut bool) string {
	if len(full) > previewWindow {
		full = recall.ClipBytes(full, previewWindow)
		cut = true
	}
	scrubbed, strict, ok := CleanScrub(full)
	if !ok {
		return LegacyPlaceholder
	}
	out := recall.ClipBytes(scrubbed, PreviewChars)
	if len(out) == len(scrubbed) {
		if cut {
			return DropFragment(out, strict)
		}
		return out
	}
	if len(out) > 0 && isFragmentByte(out[len(out)-1]) && isFragmentByte(scrubbed[len(out)]) {
		out = out[:len(out)-fragmentRun(out, strict)]
	}
	// A clip inside a marker leaves a piece such as "[redac": drop it.
	return TrimMarker(out)
}

// LegacyPlaceholder replaces the preview of a card from an older sender
// whose text may be a clip of a longer prompt.
const LegacyPlaceholder = "[preview unavailable]"

// CleanScrub is the one canonical text step of every preview path. It runs
// both orders of the two text steps:
//
//	A  = Scrub(CleanText(s))      normalise, then scrub
//	B  = CleanText(Scrub(s))      scrub the raw text, then normalise
//	B2 = Scrub(B)
//
// and returns A only when A == B2. Neither order is safe alone: scrubbing
// the raw text lets an escape or invisible byte hide a token from the
// scrub's word-boundary rules or glue a tail onto "[redacted]" once the
// byte is removed; normalising first lets an escape eat the first letter of
// a complete token (ESC[ AKIA...) or glue it to the word before it (BEL,
// ZWSP, LRI, ESC=), so the scrub misses a token the raw scrub redacted.
// The two orders disagree only when control or invisible bytes interact
// with a secret-shaped run, so failing closed then (ok=false: the caller
// stores LegacyPlaceholder instead of a preview) is never weaker than
// either order. Text without such bytes always gives A == B2.
//
// strict reports that normalising changed the text, so a CSI sequence may
// have eaten bytes; a cut run is then dropped by the wider strict fragment
// rule (see fragmentRun).
func CleanScrub(s string) (out string, strict, ok bool) {
	clean := termtext.CleanText(s)
	a := trace.Scrub(clean)
	b2 := trace.Scrub(termtext.CleanText(trace.Scrub(s)))
	return a, clean != s, a == b2
}

// DropFragment drops the trailing fragment run of s when it is fragmentMin
// bytes or longer; strict widens the run (fragmentRun).
func DropFragment(s string, strict bool) string {
	if n := fragmentRun(s, strict); n >= fragmentMin {
		return s[:len(s)-n]
	}
	return s
}

// TrimMarker drops a "[redacted]" marker cut at the end of s, such as
// "[redac".
func TrimMarker(s string) string {
	for i := len(redactedMarker) - 1; i > 0; i-- {
		if strings.HasSuffix(s, redactedMarker[:i]) {
			return s[:len(s)-i]
		}
	}
	return s
}

// fragmentRun is the length of the longest suffix of s that can be the
// start of a secret a length-gated scrub rule matches, measured in that
// rule's alphabet:
//   - a base64 blob: [A-Za-z0-9+/_=]
//   - a provider token (sk-, gh*_, github_pat_, xox*-, AIza, glpat-), a
//     hex blob or an AWS key id: [A-Za-z0-9_-]
//   - a JWT: [A-Za-z0-9_.-] from an "eyJ" at a word start
//   - a URL password: everything after the ":" of a trailing
//     scheme://user: up to the end, punctuation included, since a cut
//     password never reaches the "@" the scrub rule needs
//
// So a dotted name or a path such as docs/guide.md only yields its last
// word-like piece. A Bearer/Basic value and a name=value pair need no drop:
// their rules match a cut value of 6 bytes or more (or of any length).
func fragmentRun(s string, strict bool) int {
	n := max(suffixRun(s, isBase64Byte), suffixRun(s, isTokenByte))
	if strict {
		// Cleaning may have removed the head of a dotted token: the whole
		// trailing dotted run goes, an unrecognisable JWT piece included.
		n = max(n, suffixRun(s, isJWTByte))
	}
	if m := urlPasswordTail.FindStringSubmatchIndex(s); m != nil {
		n = max(n, len(s)-m[2])
	}
	dotted := s[len(s)-suffixRun(s, isJWTByte):]
	for i := 0; i+3 <= len(dotted); i++ {
		if dotted[i:i+3] == "eyJ" && (i == 0 || !isWordByte(dotted[i-1])) {
			return max(n, len(dotted)-i)
		}
	}
	return n
}

// urlPasswordTail matches a URL whose userinfo password runs to the end
// of the text; group 1 is the password. The scheme is not matched: an
// earlier scrub rule may already have replaced it, glued to the text
// before it, with "[redacted]".
var urlPasswordTail = regexp.MustCompile(`://[^\s:/?#@\[\]]*:([^\s/?#]*)$`)

func suffixRun(s string, in func(byte) bool) int {
	n := 0
	for n < len(s) && in(s[len(s)-1-n]) {
		n++
	}
	return n
}

func isWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func isBase64Byte(c byte) bool { return isWordByte(c) || c == '+' || c == '/' || c == '=' }

func isTokenByte(c byte) bool { return isWordByte(c) || c == '-' }

func isJWTByte(c byte) bool { return isTokenByte(c) || c == '.' }

func isFragmentByte(c byte) bool { return isBase64Byte(c) || isJWTByte(c) }
