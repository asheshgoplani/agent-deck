package termtext

import (
	"crypto/rand"
	"strings"
)

// Link provenance. CleanFrame keeps an OSC 8 link only if the deck's own pane
// renderer (the vt emulator behind the embedded terminal and the attached-pane
// preview) made it: TagLinks marks each link that renderer emits with
// linkTag, a random value drawn once per process, and CleanFrame drops every
// OSC 8 opener whose params do not start with it, then strips it from the
// links it keeps. The tag is never printed, logged or stored, so text from
// the store, the web, a remote or an agent cannot carry it: a draw site that
// forgets to clean such text can no longer show a link.

// linkTagKey names the tag inside the OSC 8 params (key=value pairs joined
// by ':').
const linkTagKey = "deckp="

// linkTag is linkTagKey and 26 random base32 characters (130 bits).
var linkTag = linkTagKey + rand.Text()

// cutLinkTag returns params without the tag, and whether it was there: the
// whole params, or its first key=value pair.
func cutLinkTag(params []byte) ([]byte, bool) {
	if len(params) < len(linkTag) || string(params[:len(linkTag)]) != linkTag {
		return nil, false
	}
	rest := params[len(linkTag):]
	if len(rest) == 0 {
		return rest, true
	}
	if rest[0] != ':' {
		return nil, false
	}
	return rest[1:], true
}

// TagLinks marks the OSC 8 links in s as the deck's own, for CleanFrame to
// keep. Call it ONLY on what the vt emulator rendered from pane output (the
// embedded terminal and the attached-pane preview), never on stored, web,
// remote or other text. Each opener parseLink accepts is rewritten as
// ESC ] 8 ; tag[:params] ; uri BEL; everything else is left as it is, for
// CleanFrame to judge (it drops untagged openers). Text without an OSC 8 is
// returned as is, without allocating.
func TagLinks(s string) string {
	i := strings.Index(s, "\x1b]8;")
	if i < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 4*len(linkTag))
	for i >= 0 {
		b.WriteString(s[:i])
		s = s[i:]
		body, n := oscBody(s)
		params, uri, ok := parseLink(body)
		if n > 0 && ok && len(uri) > 0 {
			b.WriteString("\x1b]8;")
			b.WriteString(linkTag)
			// Params that would not fit beside the tag are dropped: they
			// are only hints (an id), the link itself is the uri.
			if len(params) > 0 && len(linkTag)+1+len(params) <= maxLinkParams {
				b.WriteByte(':')
				b.WriteString(params)
			}
			b.WriteByte(';')
			b.WriteString(uri)
			b.WriteByte(0x07)
			s = s[n:]
		} else {
			// Not a link to tag: copy its ESC ] and go on after it.
			b.WriteString(s[:2])
			s = s[2:]
		}
		i = strings.Index(s, "\x1b]8;")
	}
	b.WriteString(s)
	return b.String()
}

// oscBody reads the OSC string at the start of s (ESC ] body ST, ST being
// BEL or ESC \) and returns its body and its whole length, or n == 0 when it
// is not ended within the bound of a link body.
func oscBody(s string) (body string, n int) {
	rest := s[2:min(len(s), 2+maxLinkBody+2)]
	for j := 0; j < len(rest); j++ {
		switch rest[j] {
		case 0x07:
			return rest[:j], 2 + j + 1
		case 0x1b:
			if j+1 < len(rest) && rest[j+1] == '\\' {
				return rest[:j], 2 + j + 2
			}
			return "", 0
		}
	}
	return "", 0
}
