package slashcmd

import (
	"regexp"
	"strings"
)

// modelSpec is a model id, alias or display name reduced to what tells two
// models apart: the family ("opus", "sonnet", "haiku", ...), the version
// numbers, and the 1M-context variant. "claude-opus-5-5[1m]",
// "opus[1m]" and "Opus 5.5 (1M context)" share family opus and oneM; the
// first and the last also share version 5.5.
type modelSpec struct {
	family  string
	version []string // empty for an alias ("opus", "haiku")
	oneM    bool
}

var (
	trailingOneM = regexp.MustCompile(`\s*(\[1m\]|\(1m context\))$`)
	// dateToken is a release date in a full id: claude-haiku-4-5-20251001.
	dateToken = regexp.MustCompile(`^\d{6,}$`)
	numToken  = regexp.MustCompile(`^\d+$`)
	// labelNoise is picker decoration after the name: "(recommended)",
	// "(default)", "(current)", "· current".
	labelNoise = regexp.MustCompile(`\s*(\((recommended|default|current)\)|·.*)$`)
	// trailingModelTag matches one known trailing model qualifier at the end
	// of a Claude "Set model to <display>" name.
	trailingModelTag = regexp.MustCompile(`(?i)\s*(\[1m\]|\(1m context\)|\((recommended|default|current)\))$`)
	familyWord       = regexp.MustCompile(`^[a-z]+$`)
	// cleanModelToken matches a single non-flag model identifier token: begins
	// with a letter or digit, no spaces or parentheses, allowing plain custom
	// names (kimi-k2, deepseek-chat, qwen3-coder, glm-4.6, opusplan), standard
	// aliases/ids (opus, claude-opus-5-5[1m]), and provider-qualified ids/ARNs
	// containing ':', '/', or '@'.
	cleanModelToken = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]*(?:\[1m\])?$`)
)

func stripLabelNoise(s string) string {
	s = strings.TrimSpace(s)
	for {
		next := strings.TrimSpace(labelNoise.ReplaceAllString(s, ""))
		if next == s {
			return s
		}
		s = next
	}
}

// exactModelNameMatch reports whether want names the exact same model as got
// (case-insensitively, ignoring picker/echo decoration like "(default)" or
// "(recommended)"), without parsing into family and version.
func exactModelNameMatch(want, got string) bool {
	w := strings.TrimSpace(want)
	if w == "" || strings.HasPrefix(w, "-") {
		return false
	}
	g := stripLabelNoise(got)
	return g != "" && strings.EqualFold(w, g)
}

// isCleanModelDisplay reports whether s consists strictly of a clean model
// name (either a single clean model token or an Anthropic display name of
// optional "claude", one family word, and optional version/date numbers) plus
// optional trailing known qualifiers ((1M context), [1m], (default),
// (recommended), (current)), with no extra prose words.
func isCleanModelDisplay(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.HasPrefix(s, "-") {
		return false
	}
	for {
		next := trailingModelTag.ReplaceAllString(s, "")
		if next == s {
			break
		}
		s = strings.TrimSpace(next)
	}
	if s == "" || strings.ContainsAny(s, "()[]·") {
		return false
	}
	if cleanModelToken.MatchString(s) {
		return true
	}
	s = strings.NewReplacer("-", " ", ".", " ", "_", " ").Replace(s)
	seenFamily := false
	for _, tok := range strings.Fields(s) {
		switch {
		case tok == "claude", dateToken.MatchString(tok), numToken.MatchString(tok):
		case !seenFamily && familyWord.MatchString(tok):
			seenFamily = true
		default:
			return false
		}
	}
	return seenFamily
}

// parseModelSpec reduces s to a modelSpec. ok is false when s names no
// family (empty, or only numbers) or contains unexpected words or punctuation
// (such as "opus-latest", "opus(x)", "opus fable", or "default junk").
func parseModelSpec(s string) (modelSpec, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.HasPrefix(s, "-") {
		return modelSpec{}, false
	}
	var spec modelSpec
	for {
		switch {
		case trailingOneM.MatchString(s):
			if spec.oneM {
				return modelSpec{}, false
			}
			spec.oneM = true
			s = strings.TrimSpace(trailingOneM.ReplaceAllString(s, ""))
		case labelNoise.MatchString(s):
			s = strings.TrimSpace(labelNoise.ReplaceAllString(s, ""))
		default:
			goto parsedTags
		}
	}
parsedTags:
	if s == "" || strings.ContainsAny(s, "()[]") {
		return modelSpec{}, false
	}
	s = strings.NewReplacer("-", " ", ".", " ", "_", " ").Replace(s)
	for _, tok := range strings.Fields(s) {
		switch {
		case tok == "claude", dateToken.MatchString(tok):
		case numToken.MatchString(tok):
			spec.version = append(spec.version, tok)
		case spec.family == "" && familyWord.MatchString(tok):
			spec.family = tok
		default:
			return modelSpec{}, false
		}
	}
	return spec, spec.family != ""
}

// matches reports whether display (a picker label or a "Set model to"
// name) is the model want names: the same family token (whole token, so
// "s" never matches sonnet), the same 1M variant, and, when want has a
// version, exactly that version ("opus-4" is not Opus 4.6). An alias
// matches every version of its family.
func (want modelSpec) matches(display modelSpec) bool {
	if want.family == "" || want.family != display.family || want.oneM != display.oneM {
		return false
	}
	if len(want.version) == 0 {
		return true
	}
	return strings.Join(want.version, ".") == strings.Join(display.version, ".")
}

// isDefaultModel reports the "default" alias, which Claude resolves itself.
func isDefaultModel(s string) bool {
	spec, ok := parseModelSpec(s)
	return ok && spec.family == "default" && len(spec.version) == 0 && !spec.oneM
}

// ValidModelArg reports whether s is a well-formed /model argument: either a
// single clean model token (plain alias/id, custom name like kimi-k2, or
// provider id/ARN with ':', '/', '@'), or a valid Anthropic display name
// without unexpected words or odd parentheses.
func ValidModelArg(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "-") || strings.EqualFold(s, "default[1m]") {
		return false
	}
	if cleanModelToken.MatchString(s) {
		return true
	}
	spec, ok := parseModelSpec(s)
	if !ok {
		return false
	}
	if spec.family == "default" {
		return len(spec.version) == 0 && !spec.oneM
	}
	return true
}

// IsCLIFlagModel reports whether s is a single non-flag token suitable for
// storing and passing to Claude's --model CLI flag on restart and fork:
// begins with a letter or digit, no spaces or parentheses, and not "default".
func IsCLIFlagModel(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "-") || isDefaultModel(s) || strings.EqualFold(s, "default[1m]") {
		return false
	}
	return cleanModelToken.MatchString(s)
}

// modelMatches reports whether display names the model requested as arg.
// "default" matches any model Claude reports switching to.
func modelMatches(arg, display string) bool {
	if isDefaultModel(arg) {
		return strings.TrimSpace(display) != ""
	}
	want, ok := parseModelSpec(arg)
	if !ok {
		return false
	}
	got, ok := parseModelSpec(display)
	return ok && want.matches(got)
}

// ModelMatches is modelMatches for callers outside the package (the CLI's
// saved-default guard).
func ModelMatches(arg, display string) bool { return modelMatches(arg, display) }

// IsDefaultModel reports the "default" alias.
func IsDefaultModel(s string) bool { return isDefaultModel(s) }
