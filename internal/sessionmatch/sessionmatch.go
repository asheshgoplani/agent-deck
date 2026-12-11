// Package sessionmatch holds the shared fuzzy session matcher used by both
// `agent-deck switch` (cmd/agent-deck/switch_match.go) and the voice desk
// (`agent-deck voice do`, internal/voicedesk/resolve.go). It implements the
// voice daemon's strict matchSession scoring over the title, with the group
// path as extra words.
package sessionmatch

import (
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Target is one session `agent-deck switch` can go to.
type Target struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Group  string `json:"group"`
	Path   string `json:"path"`
	Status string `json:"status"`
}

// The voice daemon's strict matchSession values (claude-code-voice
// daemon/src/session-router.ts): the best fuzzy score must lead the next by
// the gap, and a live session gets a small bonus.
const (
	FuzzyGap    = 0.15
	ActiveBonus = 0.02
)

// Matcher runs the shared fuzzy session scoring with a caller-selected case
// normalizer. A nil Normalize defaults to strings.ToLower.
type Matcher struct {
	Normalize func(string) string
}

// DefaultMatcher uses strings.ToLower, matching internal/voicedesk's word
// coverage normalization so voice-desk resolution stays unchanged for Unicode
// characters such as U+0130 (İ).
var DefaultMatcher = Matcher{Normalize: strings.ToLower}

// EqualFoldMatcher uses Fold so two tokens compare equal exactly when
// strings.EqualFold reports them equal, matching `agent-deck switch` and
// exact session-ref title folding.
var EqualFoldMatcher = Matcher{Normalize: Fold}

func (m Matcher) normalize(text string) string {
	if m.Normalize == nil {
		return strings.ToLower(text)
	}
	return m.Normalize(text)
}

// TargetScore is the fuzzy score of one session using DefaultMatcher: its
// title alone or its group path words followed by the title, whichever is
// better. A number in the query must appear exactly among those words ("0956"
// is not "0955").
func TargetScore(query string, t Target) float64 {
	return DefaultMatcher.TargetScore(query, t)
}

// TargetScore is the fuzzy score of one session: its title alone or
// its group path words followed by the title, whichever is better. A number
// in the query must appear exactly among those words ("0956" is not "0955").
func (m Matcher) TargetScore(query string, t Target) float64 {
	named := append(m.Tokens(t.Group), m.Tokens(t.Title)...)
	for _, w := range m.Tokens(query) {
		if strings.IndexFunc(w, isASCIIDigit) >= 0 && !containsString(named, w) {
			return 0
		}
	}
	score := m.TitleScore(query, t.Title)
	if t.Group != "" {
		score = math.Max(score, m.TitleScore(query, t.Group+" "+t.Title))
	}
	return score
}

func isASCIIDigit(r rune) bool { return r >= '0' && r <= '9' }

var (
	nonWord   = regexp.MustCompile(`[^\p{Latin}\p{Devanagari}\p{M}\p{N} ]`)
	stopWords = map[string]bool{"the": true, "session": true, "a": true, "to": true, "my": true, "one": true, "please": true}
)

// Fold maps s to a form in which two strings are equal exactly when
// strings.EqualFold reports them equal, for code that needs a key (a map,
// a prefix or substring test) rather than a pairwise comparison. Each rune
// becomes the smallest lowercase rune of its simple case-folding orbit (the
// smallest rune of the orbit when it has no lowercase one), so ASCII letters
// come out lowercase.
func Fold(s string) string {
	return strings.Map(foldRune, s)
}

func foldRune(r rune) rune {
	best, bestLower := r, unicode.IsLower(r)
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		lower := unicode.IsLower(f)
		if (lower && !bestLower) || (lower == bestLower && f < best) {
			best, bestLower = f, lower
		}
	}
	return best
}

// Tokens is the voice daemon's tokens() using DefaultMatcher: lowercased
// Latin, Devanagari and digit words, punctuation as spaces, stop words dropped.
func Tokens(text string) []string {
	return DefaultMatcher.Tokens(text)
}

// Tokens splits text into normalized Latin, Devanagari and digit words,
// treating punctuation as spaces and dropping stop words.
func (m Matcher) Tokens(text string) []string {
	var out []string
	for _, w := range strings.Fields(nonWord.ReplaceAllString(m.normalize(text), " ")) {
		if !stopWords[w] {
			out = append(out, w)
		}
	}
	return out
}

// TitleScore is the voice daemon's titleScore() using DefaultMatcher: 0..1
// from exact, containment, token overlap and edit distance.
func TitleScore(query, title string) float64 {
	return DefaultMatcher.TitleScore(query, title)
}

// TitleScore is the voice daemon's titleScore(): 0..1 from exact,
// containment, token overlap and edit distance.
func (m Matcher) TitleScore(query, title string) float64 {
	q, t := m.Tokens(query), m.Tokens(title)
	if len(q) == 0 || len(t) == 0 {
		return 0
	}
	qs, ts := strings.Join(q, " "), strings.Join(t, " ")
	if qs == ts {
		return 1
	}
	if strings.Contains(ts, qs) || strings.Contains(qs, ts) {
		return 0.9
	}
	overlap := 0
	for _, w := range q {
		for _, x := range t {
			if x == w || (utf8.RuneCountInString(w) >= 4 && (strings.HasPrefix(x, w) || strings.HasPrefix(w, x))) || Similar(w, x) {
				overlap++
				break
			}
		}
	}
	tokenScore := float64(overlap) / float64(max(len(q), min(len(t), len(q)+1)))
	ql, tl := utf8.RuneCountInString(qs), utf8.RuneCountInString(ts)
	edit := 1 - float64(Levenshtein(qs, ts))/float64(max(ql, tl))
	return math.Max(tokenScore*0.85, edit*0.8)
}

func Similar(a, b string) bool {
	la, lb := utf8.RuneCountInString(a), utf8.RuneCountInString(b)
	if la-lb > 2 || lb-la > 2 || la < 4 {
		return false
	}
	return Levenshtein(a, b) <= max(1, la/4)
}

// Levenshtein is the edit distance between a and b, by runes.
func Levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		diag := prev[0]
		prev[0] = i
		for j := 1; j <= len(rb); j++ {
			tmp := prev[j]
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			prev[j] = min(prev[j]+1, prev[j-1]+1, diag+cost)
			diag = tmp
		}
	}
	return prev[len(rb)]
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
