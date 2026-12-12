package classify

import "strings"

// Moved from internal/recall/classify/classify.go.
//
// SkillName mirrors distill.py's extract_skill_name: the last path segment
// on the marker's line, or "" when the text is not a skill load.
func SkillName(text string) string {
	_, after, ok := strings.Cut(text, SkillLoadMarker)
	if !ok {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(after), "\n")
	line = strings.TrimRight(strings.TrimSpace(line), "/")
	if line == "" {
		return "unknown"
	}
	if i := strings.LastIndexByte(line, '/'); i >= 0 {
		line = line[i+1:]
	}
	if line == "" {
		return "unknown"
	}
	return line
}

// Moved from internal/recall/classify/rules.go.
//
// RulesJSON returns the embedded rules.json bytes (for the drift test and
// for `recall status --json`).
func RulesJSON() []byte { return rulesJSON }
