package session

import (
	"regexp"
	"strings"
)

const (
	// handoffNamePattern matches a setting name that ends in a credential word,
	// with the quotes a JSON or Python literal puts around it.
	handoffNamePattern = `[A-Za-z0-9_-]*(?:api[_-]?key|access[_-]?key|secret[_-]?key|private[_-]?key|client[_-]?secret|password|passwd|passphrase|secret|token|authorization)`
	// handoffValuePattern is an authorization scheme with its credential, a
	// quoted literal (also with escaped quotes, as in JSON inside JSON; a quote
	// before a letter is part of the value) or one bare word.
	handoffValuePattern = `(?:bearer|basic)\s+[^\s"',;]+|\\"[^"\n]*"?|"(?:\\.|[^"\\\n]|"\w)*"?|'(?:\\.|[^'\\\n]|'\w)*'?|[^"'\s,;][^\s,;]*`
)

// handoffTokenREs match credentials by their own shape, whatever stands next
// to them.
var handoffTokenREs = []*regexp.Regexp{
	regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,}|glpat-[A-Za-z0-9_-]{16,}|npm_[A-Za-z0-9]{30,}|xox[abprs]-[A-Za-z0-9-]{10,}|sk-[A-Za-z0-9_-]{16,}|[sr]k_live_[A-Za-z0-9]{16,}|(?:AKIA|ASIA)[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{20,})\b`),
	regexp.MustCompile(`(?i)\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`),
}

var (
	handoffURICredentialRE = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^/\s:@]*:)[^\s/]+@`)
	handoffAuthSchemeRE    = regexp.MustCompile(`(?i)\b(bearer|basic)\s+([A-Za-z0-9._~+/=-]{6,})`)
	handoffAssignmentRE    = regexp.MustCompile(`(?i)(` + handoffNamePattern + `)(\\?["']?\s*(?::=|=>|[:=])\s*)(` + handoffValuePattern + `)`)
	handoffVariableRE      = regexp.MustCompile(`^(?:\$\w+|\$\{\w+\}|[A-Za-z_][\w.]*\(\))$`)
	handoffOptionRE        = regexp.MustCompile(`(?i)(--` + handoffNamePattern + `)(\s+)(` + handoffValuePattern + `)`)
)

// redactHandoffSecrets scrubs common credential shapes from command and tool
// activity before it can enter a portable handoff. It is a pattern filter, not
// a guarantee.
func redactHandoffSecrets(text string) string {
	if text == "" {
		return ""
	}
	redacted := handoffAuthSchemeRE.ReplaceAllString(redactHandoffTokens(redactSpawnFailureDiagnostic(text)), `${1} [redacted]`)
	return redactHandoffNamedValues(redacted)
}

// redactHandoffConversation is redactHandoffSecrets for user and assistant
// turns and summaries. The one difference is the word after a bare "bearer" or
// "basic", which in prose is usually no credential.
func redactHandoffConversation(text string) string {
	if text == "" {
		return ""
	}
	redacted := handoffAuthSchemeRE.ReplaceAllStringFunc(redactHandoffTokens(text), func(match string) string {
		parts := handoffAuthSchemeRE.FindStringSubmatch(match)
		if len(parts[2]) < 16 && !strings.ContainsAny(parts[2], "0123456789=") {
			return match // "basic understanding"
		}
		return parts[1] + " [redacted]"
	})
	return redactHandoffNamedValues(redacted)
}

func redactHandoffTokens(text string) string {
	for _, re := range handoffTokenREs {
		text = re.ReplaceAllString(text, "[redacted]")
	}
	return handoffURICredentialRE.ReplaceAllString(text, `${1}[redacted]@`)
}

// redactHandoffNamedValues replaces the whole value given to a setting or an
// option with a credential name, also when part of it was already redacted. It
// keeps quotes, and values that only name where the secret comes from.
func redactHandoffNamedValues(text string) string {
	for _, pattern := range []*regexp.Regexp{handoffAssignmentRE, handoffOptionRE} {
		text = pattern.ReplaceAllStringFunc(text, func(match string) string {
			parts := pattern.FindStringSubmatch(match)
			name, value := parts[1]+parts[2], parts[3]
			if handoffVariableRE.MatchString(value) || (pattern == handoffOptionRE && strings.HasPrefix(value, "--")) {
				return match
			}
			for _, quote := range []string{`\"`, `"`, `'`} {
				if strings.HasPrefix(value, quote) {
					return name + quote + "[redacted]" + quote
				}
			}
			// Quotes and brackets that end a bare word belong to the text around it.
			tail := value[strings.LastIndex(value, "[redacted]")+1:]
			tail = strings.TrimPrefix(tail, "redacted]")
			return name + "[redacted]" + tail[len(strings.TrimRight(tail, "\"'`)]}\\")):]
		})
	}
	return text
}
