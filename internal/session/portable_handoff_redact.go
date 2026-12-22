package session

import (
	"regexp"
)

// redactHandoffSecrets scrubs common credential shapes from command/tool
// activity before it can enter a portable handoff. Tool output is omitted from
// the handoff by default; when a user opts into --include-tool-output these
// patterns redact the common secret forms plus shell/header assignments caught
// by the existing spawn-failure redactor.
var handoffSecretREs = []*regexp.Regexp{
	regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,}|xox[abprs]-[A-Za-z0-9-]{10,}|sk-[A-Za-z0-9_-]{16,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{20,})\b`),
	regexp.MustCompile(`(?i)\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`),
	regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{6,}`),
	regexp.MustCompile(`(?i)("?(?:api[_-]?key|access[_-]?key|secret[_-]?key|private[_-]?key|client[_-]?secret|refresh[_-]?token|access[_-]?token|auth[_-]?token|password|passwd|secret|token|authorization)"?\s*[:=]\s*"?)([^"\s,;]+)`),
	regexp.MustCompile(`(?i)(https?://[^/\s:@]+:)[^@\s/]+@`),
}

func redactHandoffSecrets(text string) string {
	if text == "" {
		return ""
	}
	redacted := redactSpawnFailureDiagnostic(text)
	for i, re := range handoffSecretREs {
		switch i {
		case 3:
			redacted = re.ReplaceAllString(redacted, `${1} [redacted]`)
		case 4:
			redacted = re.ReplaceAllString(redacted, `${1}[redacted]`)
		case 5:
			redacted = re.ReplaceAllString(redacted, `${1}[redacted]@`)
		default:
			redacted = re.ReplaceAllString(redacted, "[redacted]")
		}
	}
	return redacted
}
