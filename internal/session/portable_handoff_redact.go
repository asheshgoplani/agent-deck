package session

import (
	"regexp"
	"strings"
)

const (
	// handoffNamePattern matches a setting name that ends in a credential word,
	// with the quotes a JSON or Python literal puts around it.
	handoffNamePattern = `[A-Za-z0-9_-]*(?:api[_-]?key|access[_-]?key|secret[_-]?key|private[_-]?key|client[_-]?secret|password|passwd|passphrase|secret|token|authorization)`
	// handoffValuePattern is a quoted literal (also with escaped quotes, as in
	// JSON inside JSON) or one bare word.
	handoffValuePattern = `\\"[^"\n]*"?|"(?:\\.|[^"\\\n])*"?|'(?:\\.|[^'\\\n])*'?|[^"'\s,;]+`
)

// handoffTokenREs match credentials by their own shape, whatever stands next
// to them.
var handoffTokenREs = []*regexp.Regexp{
	regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,}|glpat-[A-Za-z0-9_-]{16,}|npm_[A-Za-z0-9]{30,}|xox[abprs]-[A-Za-z0-9-]{10,}|sk-[A-Za-z0-9_-]{16,}|[sr]k_live_[A-Za-z0-9]{16,}|(?:AKIA|ASIA)[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{20,})\b`),
	regexp.MustCompile(`(?i)\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`),
}

var (
	handoffURICredentialRE = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://[^/\s:@"']*:)[^\s/"']+@`)
	handoffAuthSchemeRE    = regexp.MustCompile(`(?i)\b(bearer|basic)\s+([A-Za-z0-9._~+/=-]{6,})`)
	handoffAssignmentRE    = regexp.MustCompile(`(?i)(` + handoffNamePattern + `)(\\?["']?\s*(?::=|=>|[:=])\s*)(` + handoffValuePattern + `)`)
	handoffOptionRE        = regexp.MustCompile(`(?i)(--` + handoffNamePattern + `)(\s+)(` + handoffValuePattern + `)`)
)

// redactHandoffSecrets scrubs common credential shapes from command and tool
// activity before it can enter a portable handoff. It is a pattern filter, not
// a guarantee.
func redactHandoffSecrets(text string) string {
	if text == "" {
		return ""
	}
	redacted := redactHandoffTokens(redactSpawnFailureDiagnostic(text))
	redacted = handoffAuthSchemeRE.ReplaceAllString(redacted, `${1} [redacted]`)
	return redactHandoffAssignments(redacted, handoffAssignmentRE, func(string, string, string) bool { return true })
}

// redactHandoffConversation is redactHandoffSecrets for user and assistant
// turns and summaries. Turns are prose and code, where "token = lexer.next()"
// or "max_tokens: 4096" is no credential, so a named value goes only when it
// looks like a literal secret.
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
	redacted = redactHandoffAssignments(redacted, handoffAssignmentRE, looksLikeSecretLiteral)
	return redactHandoffAssignments(redacted, handoffOptionRE, looksLikeSecretLiteral)
}

func redactHandoffTokens(text string) string {
	for _, re := range handoffTokenREs {
		text = re.ReplaceAllString(text, "[redacted]")
	}
	return handoffURICredentialRE.ReplaceAllString(text, `${1}[redacted]@`)
}

// redactHandoffAssignments replaces the values pattern finds, keeping their
// quotes, where secret accepts the key, separator and value.
func redactHandoffAssignments(text string, pattern *regexp.Regexp, secret func(key, separator, value string) bool) string {
	return pattern.ReplaceAllStringFunc(text, func(match string) string {
		parts := pattern.FindStringSubmatch(match)
		key, separator, value := parts[1], parts[2], parts[3]
		if strings.Contains(value, "[redacted") || !secret(key, separator, value) {
			return match
		}
		for _, quote := range []string{`\"`, `"`, `'`} {
			if strings.HasPrefix(value, quote) {
				return key + separator + quote + "[redacted]" + quote
			}
		}
		return key + separator + "[redacted]"
	})
}

func looksLikeSecretLiteral(key, separator, value string) bool {
	if literal := strings.Trim(value, `\"'`); literal != value {
		return literal != "" && !strings.HasPrefix(literal, "$")
	}
	if strings.ContainsAny(value, "()[]{}<>") || strings.HasPrefix(value, "$") {
		return false // an expression or a placeholder
	}
	name := strings.ToLower(key)
	password := strings.HasSuffix(name, "password") || strings.HasSuffix(name, "passwd") ||
		strings.HasSuffix(name, "passphrase") || strings.HasSuffix(name, "secret")
	hasDigit := strings.ContainsAny(value, "0123456789")
	allDigits := strings.Trim(value, "0123456789.") == ""
	switch {
	case separator == "=" && password:
		return true
	case len(value) < 6:
		return false
	case password:
		return true
	default:
		return !allDigits && (hasDigit || separator == "=")
	}
}
