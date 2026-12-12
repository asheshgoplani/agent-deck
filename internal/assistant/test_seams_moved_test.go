package assistant

// Moved from internal/assistant/templates.go.
//
// SkillKinds lists the kinds that keep their guide in a SKILL.md file; a
// ready file for each lives in docs/assistants/skills/<kind>/SKILL.md.
func SkillKinds() []string {
	var out []string
	for _, k := range Kinds() {
		if k.skillPath != "" {
			out = append(out, k.ID)
		}
	}
	return out
}
