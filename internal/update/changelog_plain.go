package update

import (
	"regexp"
	"strings"
)

// ChangelogPlainItems returns a release's user-facing lines as plain text:
// the "### Highlights" bullets, or the first max top-level bullets of the
// section when it has no Highlights. Each item goes through
// StripChangelogMarkdown, and wrapped continuation lines are joined to their
// bullet. Nested bullets are left out. max <= 0 means no limit.
func ChangelogPlainItems(entry ChangelogEntry, max int) []string {
	lines := strings.Split(entry.Content, "\n")
	items := bulletsUnder(lines, true)
	if len(items) == 0 {
		items = bulletsUnder(lines, false)
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if max > 0 && len(out) >= max {
			break
		}
		if plain := StripChangelogMarkdown(it); plain != "" {
			out = append(out, plain)
		}
	}
	return out
}

// bulletsUnder collects top-level "- " bullets, only those under
// "### Highlights" when highlightsOnly is set.
func bulletsUnder(lines []string, highlightsOnly bool) []string {
	var items []string
	inSection := !highlightsOnly
	current := -1
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(line, "### ") {
			current = -1
			if highlightsOnly {
				inSection = strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(line, "### ")), "Highlights")
			}
			continue
		}
		if !inSection {
			continue
		}
		switch {
		case strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* "):
			items = append(items, strings.TrimSpace(line[2:]))
			current = len(items) - 1
		case trimmed == "":
			current = -1
		case strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* "):
			// Nested bullet: detail, not a headline.
			current = -1
		case current >= 0 && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")):
			items[current] += " " + trimmed
		}
	}
	return items
}

var (
	mdLinkRe   = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	mdParenRe  = regexp.MustCompile(`\s*\(([^()]*)\)`)
	mdSpacesRe = regexp.MustCompile(`\s+`)
	// creditTokenRe matches what a credits/refs parenthesis is made of:
	// "#123", "@name", "and", "by", "thanks", separators.
	creditTokenRe = regexp.MustCompile(`(?i)^(#\d+|@[\w.-]+|and|by|thanks|[,;&])$`)
)

// StripChangelogMarkdown turns one changelog line into plain words: bold
// markers and backticks dropped (the code text stays), links reduced to
// their text, and credit or cross-reference parentheses removed: "(thanks
// @x)", "(@x)", "(#123)", "(#1, @x; #2)", "(see New features)".
func StripChangelogMarkdown(s string) string {
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "`", "")
	s = mdLinkRe.ReplaceAllString(s, "$1")
	s = mdParenRe.ReplaceAllStringFunc(s, func(m string) string {
		inner := strings.TrimSpace(mdParenRe.FindStringSubmatch(m)[1])
		if isCreditParen(inner) {
			return ""
		}
		return m
	})
	s = mdSpacesRe.ReplaceAllString(strings.TrimSpace(s), " ")
	for _, p := range []string{" .", " ,", " ;", " :"} {
		s = strings.ReplaceAll(s, p, p[1:])
	}
	return s
}

func isCreditParen(inner string) bool {
	lower := strings.ToLower(inner)
	if strings.HasPrefix(lower, "see ") || strings.HasPrefix(lower, "thanks ") {
		return true
	}
	fields := strings.FieldsFunc(inner, func(r rune) bool { return r == ' ' || r == ',' || r == ';' })
	if len(fields) == 0 {
		return false
	}
	for _, f := range fields {
		if !creditTokenRe.MatchString(f) {
			return false
		}
	}
	return true
}
