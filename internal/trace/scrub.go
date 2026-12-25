package trace

import (
	"regexp"
	"strings"
)

// redacted is the marker every scrubbed value is replaced with.
const redacted = "[redacted]"

type scrubRule struct {
	re    *regexp.Regexp
	repl  string
	match func(string) bool // necessary precondition; false guarantees re cannot match
}

// scrubRules is the secret scrubber applied to every free-form string that
// reaches the spool or trace.db. It is deliberately broad (false positives
// cost a summary detail, false negatives leak a secret). The name/value and
// Authorization rules follow internal/session/spawn_failure.go's
// redactSpawnFailureDiagnostic, which is unexported in package session;
// the token-shape rules are added for free text.
var scrubRules = []scrubRule{
	// Credentials in a URL: the password of scheme://user:password@host,
	// up to the last "@" of the authority (a password may hold "@", ":",
	// "&" and other punctuation). The scheme, user and host are kept.
	{
		re:    regexp.MustCompile(`\b([A-Za-z][A-Za-z0-9+.-]*://[^\s:/?#@\[\]]*):[^\s/?#]+@`),
		repl:  "${1}:" + redacted + "@",
		match: func(s string) bool { return strings.Contains(s, "://") && strings.IndexByte(s, '@') >= 0 },
	},
	// Signing and key query parameters (?key=, &sig=, X-Amz-Signature=...).
	// token=, access_token=, secret= and the like are namedValueRe's.
	{
		re:    regexp.MustCompile(`(?i)([?&](?:key|sig|signature|x-amz-signature|x-amz-credential|x-goog-signature|x-goog-credential)=)[^\s&#"'<>]+`),
		repl:  "${1}" + redacted,
		match: func(s string) bool { return strings.IndexByte(s, '=') >= 0 && strings.ContainsAny(s, "?&") },
	},
	// PEM private key blocks (whole block, or an unterminated head).
	{
		re:    regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`),
		repl:  redacted,
		match: func(s string) bool { return strings.Contains(s, "-----BEGIN ") },
	},
	// Authorization: Bearer/Basic <value>, and a bare "Bearer <value>".
	{
		re:   regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{6,}`),
		repl: "${1} " + redacted,
		match: func(s string) bool {
			return len(s) >= 12 && strings.ContainsAny(s, "bB") && strings.ContainsAny(s, " \t\n\r\f\v")
		},
	},
	// Provider token shapes.
	{
		re:    regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{12,}`),
		repl:  redacted,
		match: func(s string) bool { return len(s) >= 15 && strings.Contains(s, "sk-") },
	}, // Anthropic sk-ant-, OpenAI sk-/sk-proj-
	{
		re:   regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{12,}`),
		repl: redacted,
		match: func(s string) bool {
			return len(s) >= 16 && strings.Contains(s, "gh") && strings.IndexByte(s, '_') >= 0
		},
	}, // GitHub tokens
	{
		re:    regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`),
		repl:  redacted,
		match: func(s string) bool { return len(s) >= 31 && strings.Contains(s, "github_pat_") },
	}, // GitHub fine-grained PAT
	{
		re:   regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
		repl: redacted,
		match: func(s string) bool {
			return len(s) >= 20 && (strings.Contains(s, "AKIA") || strings.Contains(s, "ASIA"))
		},
	}, // AWS access key id
	{
		re:    regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`),
		repl:  redacted,
		match: func(s string) bool { return len(s) >= 15 && strings.Contains(s, "xox") },
	}, // Slack
	{
		re:    regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}`),
		repl:  redacted,
		match: func(s string) bool { return len(s) >= 34 && strings.Contains(s, "AIza") },
	}, // Google API key
	{
		re:    regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{16,}`),
		repl:  redacted,
		match: func(s string) bool { return len(s) >= 22 && strings.Contains(s, "glpat-") },
	}, // GitLab PAT
	{
		re:    regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
		repl:  redacted,
		match: func(s string) bool { return len(s) >= 29 && strings.Contains(s, "eyJ") },
	}, // JWT
	// Long opaque blobs: hex >= 32, base64 >= 40 (no "-", so UUID-shaped ids survive).
	{
		re:    regexp.MustCompile(`\b[0-9a-fA-F]{32,}\b`),
		repl:  redacted,
		match: func(s string) bool { return len(s) >= 32 },
	},
	{
		re:    regexp.MustCompile(`[A-Za-z0-9+/_]{40,}={0,2}`),
		repl:  redacted,
		match: func(s string) bool { return len(s) >= 40 },
	},
}

// namedValueRe matches name=value / name: value for secret-shaped names.
// A Bearer/Basic value is left to the Authorization rule, which keeps the
// scheme word. A value already redacted is kept, and so is the host after
// a URL password the URL rule redacted ("x-access-token:[redacted]@host");
// every other value is replaced.
var namedValueRe = regexp.MustCompile(`(?i)\b([A-Za-z0-9_-]*(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential|auth)[A-Za-z0-9_-]*)(["']?\s*[:=]\s*["']?)([^\s"'&;|,}]+)`)

// Scrub removes secret-shaped substrings from s. It is applied to every
// summary and free-form field before a record is spooled.
func Scrub(s string) string {
	if len(s) < 5 {
		return s
	}
	for _, r := range scrubRules {
		if r.match != nil && !r.match(s) {
			continue
		}
		s = r.re.ReplaceAllString(s, r.repl)
	}
	if strings.IndexByte(s, ':') < 0 && strings.IndexByte(s, '=') < 0 {
		return s
	}
	return namedValueRe.ReplaceAllStringFunc(s, func(m string) string {
		parts := namedValueRe.FindStringSubmatch(m)
		v := strings.ToLower(parts[3])
		if v == "bearer" || v == "basic" || v == redacted || strings.HasPrefix(v, redacted+"@") {
			return m
		}
		return parts[1] + parts[2] + redacted
	})
}
