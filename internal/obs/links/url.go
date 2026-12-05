package links

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
)

// githubURLRe matches a GitHub pull request or issue URL. Owner and repo
// follow GitHub's own name rules (owner: alphanumeric or single dashes, at
// most 39 characters, not starting with a dash; repo: alphanumeric, '.',
// '_' or '-', at most 100). The number is checked again in Go (length,
// value, what follows it). The only fragment kept is a review id.
var githubURLRe = regexp.MustCompile(
	`https?://(?:www\.)?github\.com/` +
		`([A-Za-z0-9][A-Za-z0-9-]{0,38})/` +
		`([A-Za-z0-9._-]{1,100})/` +
		`(pull|issues)/` +
		`([0-9]+)` +
		`(?:/[a-z]+)?` +
		`(#pullrequestreview-[0-9]+)?`)

// githubMarker is the cheap pre-filter: a line without it is never handed
// to the regex.
var githubMarker = []byte("github.com/")

const (
	maxNumberDigits = 10
	maxReviewDigits = 18
	reviewFragment  = "#pullrequestreview-"
)

// extractLinks returns every GitHub PR, issue or review link in b, in order,
// rebuilt from the parsed parts: nothing after the number (query string,
// path, other fragments) is ever copied.
func extractLinks(b []byte) []parsedLink {
	if !bytes.Contains(b, githubMarker) {
		return nil
	}
	var out []parsedLink
	for _, m := range githubURLRe.FindAllSubmatchIndex(b, -1) {
		owner := strings.ToLower(string(b[m[2]:m[3]]))
		repo := strings.ToLower(string(b[m[4]:m[5]]))
		section := string(b[m[6]:m[7]])
		numStr := string(b[m[8]:m[9]])
		// What follows the number must not extend it ("/pull/12abc").
		if m[9] < len(b) && isWordByte(b[m[9]]) {
			continue
		}
		if repo == "." || repo == ".." || strings.HasSuffix(owner, "-") || strings.Contains(owner, "--") {
			continue
		}
		num, ok := parseID(numStr, maxNumberDigits)
		if !ok {
			continue
		}
		l := parsedLink{Owner: owner, Repo: repo, Number: num}
		base := "https://github.com/" + owner + "/" + repo + "/"
		switch {
		case section == "issues":
			l.Kind = KindIssue
			l.URL = base + "issues/" + strconv.FormatInt(num, 10)
		case m[10] >= 0:
			rid, ok := parseID(string(b[m[10]+len(reviewFragment):m[11]]), maxReviewDigits)
			if !ok || (m[11] < len(b) && isWordByte(b[m[11]])) {
				// A malformed review fragment still names the PR.
				l.Kind = KindPR
				l.URL = base + "pull/" + strconv.FormatInt(num, 10)
				break
			}
			l.Kind = KindReview
			l.URL = base + "pull/" + strconv.FormatInt(num, 10) + reviewFragment + strconv.FormatInt(rid, 10)
		default:
			l.Kind = KindPR
			l.URL = base + "pull/" + strconv.FormatInt(num, 10)
		}
		out = append(out, l)
	}
	return out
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

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
