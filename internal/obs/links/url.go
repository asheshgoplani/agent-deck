package links

import (
	"bytes"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// githubPathRe is the whole path of a GitHub pull request or issue URL,
// anchored at both ends. Owner and repo follow GitHub's own name rules
// (owner: alphanumeric or single dashes, at most 39 characters, not
// starting with a dash; repo: alphanumeric, '.', '_' or '-', at most 100).
// One lowercase sub page ("/files") and a trailing slash are allowed.
var githubPathRe = regexp.MustCompile(
	`^/([A-Za-z0-9][A-Za-z0-9-]{0,38})/([A-Za-z0-9._-]{1,100})/(pull|issues)/([0-9]{1,10})(?:/[a-z]+)?/?$`)

// githubMarker is the cheap pre-filter: a line without it (see
// hasGitHubMarker) is never scanned.
var githubMarker = []byte("github.com/")

// schemeSep separates a URL's scheme from its host.
var schemeSep = []byte("://")

// hasGitHubMarker reports whether b may hold a GitHub URL. The common
// lowercase host is one fast search; otherwise every "://" is checked for
// a "github.com/" or "www.github.com/" host of any letter case after it.
func hasGitHubMarker(b []byte) bool {
	if bytes.Contains(b, githubMarker) {
		return true
	}
	for i := 0; ; {
		k := bytes.Index(b[i:], schemeSep)
		if k < 0 {
			return false
		}
		i += k + len(schemeSep)
		if githubHost(b[i:]) {
			return true
		}
	}
}

// githubHost reports whether rest starts with a GitHub host and a slash,
// in any letter case.
func githubHost(rest []byte) bool {
	return hasPrefixFold(rest, "github.com/") || hasPrefixFold(rest, "www.github.com/")
}

// hasPrefixFold is bytes.HasPrefix ignoring ASCII case.
func hasPrefixFold(b []byte, prefix string) bool {
	return len(b) >= len(prefix) && bytes.EqualFold(b[:len(prefix)], []byte(prefix))
}

const (
	maxNumberDigits = 10
	maxReviewDigits = 18
	reviewPrefix    = "pullrequestreview-"
	reviewFragment  = "#" + reviewPrefix
)

// extractLinks returns every GitHub PR, issue or review link in b, in order,
// rebuilt from the parsed parts: nothing but owner, repo, number and a
// review id is ever copied (no query string, no other fragment).
//
// A candidate is an "http://" or "https://" token (scheme in any letter
// case) that starts at the start of b or right after a character that
// cannot be part of a URL (see leftBoundary; so a GitHub URL inside another
// URL's path, query or fragment is never a candidate), and that ends at the
// first whitespace, quote, bracket, '|', backslash (JSON escape) or
// non-ASCII byte. Each candidate is parsed with net/url and must name
// github.com or www.github.com (in any case), with no userinfo and no port.
func extractLinks(b []byte) []parsedLink {
	if !hasGitHubMarker(b) {
		return nil
	}
	var out []parsedLink
	for i := 0; i < len(b); {
		k := bytes.Index(b[i:], schemeSep)
		if k < 0 {
			break
		}
		sep := i + k
		var start int
		switch {
		case sep >= len("https") && hasPrefixFold(b[sep-len("https"):], "https"):
			start = sep - len("https")
		case sep >= len("http") && hasPrefixFold(b[sep-len("http"):], "http"):
			start = sep - len("http")
		default:
			i = sep + len(schemeSep)
			continue
		}
		// Skip the whole token, so a URL nested in it is never a candidate.
		end := start + tokenLen(b[start:])
		i = max(end, sep+len(schemeSep))
		if !leftBoundary(b, start) || !githubHost(b[sep+len(schemeSep):]) {
			continue
		}
		if l, ok := parseGitHubURL(trimTrailing(string(b[start:end]))); ok {
			out = append(out, l)
		}
	}
	return out
}

// leftBoundary reports whether a URL may start at b[i]: at the start of b,
// after whitespace or a JSON escape for a newline, tab or carriage return,
// or after a quote, an opening bracket or a Markdown marker ('>'
// blockquote or closing tag, '|' table cell, '*' emphasis) when no other
// URL's "://" comes before it in the same word (afterScheme). A GitHub URL
// embedded in another URL never qualifies: "[x](https://github.com/...)",
// "<b>https://github.com/...</b>" and "\"https://github.com/...\"" do;
// "https://evil/?u=(https://github.com/...)" and
// "https://evil/?q=\"https://github.com/..." do not.
func leftBoundary(b []byte, i int) bool {
	if i == 0 {
		return true
	}
	switch b[i-1] {
	case ' ', '\t', '\r', '\n':
		return true
	case '"', '\'', '`':
		// A quote right after JSON structure (':' ',' '[' '{', whitespace
		// or a JSON \n, \t, \r escape), skipping the backslash of an
		// escaped quote, opens a JSON string: compact JSON printed by a
		// tool ({\"url\":\"https://...\"}). Any other quote may sit in
		// another URL's query ("?q=\"https://github.com/..."), so it gets
		// the same check as a bracket.
		if jsonStringStart(b, i-1) {
			return true
		}
		return !afterScheme(b, i-1)
	case '(', '[', '<', '{', '>', '|', '*':
		// These can also sit inside another URL's path or query: only a
		// word with no other scheme before them starts a candidate.
		return !afterScheme(b, i-1)
	case 'n', 't', 'r':
		return jsonEscapeAt(b, i-1)
	}
	return false
}

// afterScheme reports whether the word that b[i] is in holds a "://"
// before b[i], that is, whether b[i] is inside another URL. A word ends at
// whitespace, a JSON \n, \t or \r escape, or an unescaped '"'. Every text
// this package scans is JSON (a JSONL record or a Gemini message), where a
// quote inside a string is escaped (\"), so an unescaped quote is always
// the edge of a JSON string, never part of a URL; an escaped one, a single
// quote or a backtick does not end the word.
func afterScheme(b []byte, i int) bool {
	for k := i - 1; k >= 0; k-- {
		switch b[k] {
		case ' ', '\t', '\r', '\n':
			return false
		case '"':
			if !escapedAt(b, k) {
				return false
			}
		case 'n', 't', 'r':
			if jsonEscapeAt(b, k) {
				return false
			}
		case ':':
			if k+2 < i && b[k+1] == '/' && b[k+2] == '/' {
				return true
			}
		}
	}
	return false
}

// escapedAt reports whether b[k] follows an odd number of backslashes.
func escapedAt(b []byte, k int) bool {
	n := 0
	for j := k - 1; j >= 0 && b[j] == '\\'; j-- {
		n++
	}
	return n%2 == 1
}

// jsonEscapeAt reports whether b[k] ('n', 't' or 'r') ends a JSON escape
// for a newline, tab or carriage return (an odd number of backslashes
// before it).
func jsonEscapeAt(b []byte, k int) bool {
	return escapedAt(b, k)
}

// jsonStringStart reports whether the quote at b[q] follows JSON
// structure: the start of b, ':' ',' '[' '{', whitespace or a JSON \n, \t,
// \r escape, looking past the backslashes that escape the quote itself.
func jsonStringStart(b []byte, q int) bool {
	p := q - 1
	for p >= 0 && b[p] == '\\' {
		p--
	}
	if p < 0 {
		return true
	}
	switch b[p] {
	case ':', ',', '[', '{', ' ', '\t', '\r', '\n':
		return true
	case 'n', 't', 'r':
		return jsonEscapeAt(b, p)
	}
	return false
}

// tokenLen is the length of the URL token at the start of b.
func tokenLen(b []byte) int {
	for k, c := range b {
		if c <= ' ' || c >= 0x7f {
			return k
		}
		switch c {
		case '"', '\'', '`', '\\', '(', ')', '[', ']', '<', '>', '{', '}', '|':
			return k
		}
	}
	return len(b)
}

// trimTrailing drops sentence punctuation after a URL ("see <url>.").
func trimTrailing(s string) string {
	return strings.TrimRight(s, ".,;:!?*")
}

// parseGitHubURL checks one candidate against the GitHub allowlist and
// rebuilds it canonically.
func parseGitHubURL(raw string) (parsedLink, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.Port() != "" {
		return parsedLink{}, false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return parsedLink{}, false
	}
	if host := strings.ToLower(u.Host); host != "github.com" && host != "www.github.com" {
		return parsedLink{}, false
	}
	// The path must be exactly what was written: no percent-encoding.
	if u.RawPath != "" || strings.Contains(raw[:pathEnd(raw)], "%") {
		return parsedLink{}, false
	}
	m := githubPathRe.FindStringSubmatch(u.Path)
	if m == nil {
		return parsedLink{}, false
	}
	owner, repo, section := strings.ToLower(m[1]), strings.ToLower(m[2]), m[3]
	if repo == "." || repo == ".." || strings.HasSuffix(owner, "-") || strings.Contains(owner, "--") {
		return parsedLink{}, false
	}
	num, ok := parseID(m[4], maxNumberDigits)
	if !ok {
		return parsedLink{}, false
	}
	// u.RawQuery is accepted but never read.
	l := parsedLink{Owner: owner, Repo: repo, Number: num}
	base := "https://github.com/" + owner + "/" + repo + "/"
	switch {
	case section == "issues":
		l.Kind = KindIssue
		l.URL = base + "issues/" + strconv.FormatInt(num, 10)
	default:
		l.Kind = KindPR
		l.URL = base + "pull/" + strconv.FormatInt(num, 10)
		if rid, ok := reviewID(u.EscapedFragment()); ok {
			l.Kind = KindReview
			l.URL += reviewFragment + strconv.FormatInt(rid, 10)
		}
	}
	return l, true
}

// pathEnd is the index in raw where the query or fragment starts.
func pathEnd(raw string) int {
	if k := strings.IndexAny(raw, "?#"); k >= 0 {
		return k
	}
	return len(raw)
}

// reviewID parses a "pullrequestreview-<digits>" fragment; any other
// fragment is not a review (and is dropped).
func reviewID(frag string) (int64, bool) {
	digits, ok := strings.CutPrefix(frag, reviewPrefix)
	if !ok {
		return 0, false
	}
	for k := 0; k < len(digits); k++ {
		if digits[k] < '0' || digits[k] > '9' {
			return 0, false
		}
	}
	return parseID(digits, maxReviewDigits)
}

// parseID parses a positive decimal id of at most maxDigits digits.
func parseID(s string, maxDigits int) (int64, bool) {
	if len(s) == 0 || len(s) > maxDigits {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}
