package session

import "testing"

// Every automated sender maps its tool to a gate family; compatible tools
// take their base tool's family, unknown custom tools the custom family.
func TestInputGateTool(t *testing.T) {
	for tool, want := range map[string]string{
		"claude": "claude", "codex": "codex", "gemini": "gemini", "antigravity": "antigravity",
		"opencode": "opencode", "cursor": "cursor", "pi": "pi", "kimi": "kimi", "crush": "crush", "hermes": "hermes", "shell": "shell", "my-custom-tool": "custom", "": "shell",
	} {
		if got := InputGateTool(tool); got != want {
			t.Errorf("InputGateTool(%q) = %q, want %q", tool, got, want)
		}
	}
}
