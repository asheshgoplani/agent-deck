// Package sessionmatch holds the fuzzy scoring the voice desk
// (`agent-deck voice do`) uses to resolve a spoken session name. Its rules are
// a copy of the `agent-deck switch` matcher's fuzzy score
// (cmd/agent-deck/switch_match.go, the voice daemon's strict matchSession
// port: the title, with the group path as extra words). `switch` does not use
// this package yet: unifying the two is a follow-up, and until then a change
// to one must be made in the other.
package sessionmatch

import (
	"math"
	"regexp"
	"strings"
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

// TargetScore is the fuzzy score of one session: its title alone or
// its group path words followed by the title, whichever is better. A number
// in the query must appear exactly among those words ("0956" is not "0955").
func TargetScore(query string, t Target) float64 {
	named := append(Tokens(t.Group), Tokens(t.Title)...)
	for _, w := range Tokens(query) {
		if strings.IndexFunc(w, isASCIIDigit) >= 0 && !containsString(named, w) {
			return 0
		}
	}
	score := TitleScore(query, t.Title)
	if t.Group != "" {
		score = math.Max(score, TitleScore(query, t.Group+" "+t.Title))
	}
	return score
}

func isASCIIDigit(r rune) bool { return r >= '0' && r <= '9' }

var (
	nonWord   = regexp.MustCompile(`[^\p{Latin}\p{Devanagari}\p{M}\p{N} ]`)
	stopWords = map[string]bool{"the": true, "session": true, "a": true, "to": true, "my": true, "one": true, "please": true}
)

// Tokens is the voice daemon's tokens(): lowercase Latin, Devanagari
// and digit words, punctuation as spaces, stop words dropped.
func Tokens(text string) []string {
	var out []string
	for _, w := range strings.Fields(nonWord.ReplaceAllString(strings.ToLower(text), " ")) {
		if !stopWords[w] {
			out = append(out, w)
		}
	}
	return out
}

// TitleScore is the voice daemon's titleScore(): 0..1 from exact,
// containment, token overlap and edit distance.
func TitleScore(query, title string) float64 {
	q, t := Tokens(query), Tokens(title)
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
