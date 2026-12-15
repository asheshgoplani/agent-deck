package session

import (
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// InputGateTool maps an agent-deck tool name to its send input-gate family
// (send.ComposerAtInput): the composer shape the gate must positively see
// before any key goes into the pane. Compatible custom tools take their
// base tool's family; another built-in tool is judged by its own prompt
// patterns in the bottom rows; a custom tool with no known composer is a
// shell-family tool, whose composer is an empty prompt line at the bottom of
// the pane.
func InputGateTool(tool string) string {
	switch {
	case IsClaudeCompatible(tool):
		return send.GateClaude
	case IsCodexCompatible(tool):
		return send.GateCodex
	case IsAntigravityCompatible(tool):
		return send.GateAntigravity
	case IsDevinCompatible(tool):
		return "devin"
	}
	t := strings.ToLower(strings.TrimSpace(tool))
	switch t {
	case send.GateGemini, send.GateOpenCode, "opencode2", "cursor", "deepseek", "omp":
		return t
	}
	if t != "" && tmux.DefaultRawPatterns(t) != nil {
		// A built-in tool without a composer reader: its own prompt
		// patterns, scoped to the bottom rows (send.ComposerAtInput).
		return t
	}
	return send.GateShell
}

// GatedPane wraps target (normally the session's *tmux.Session) behind the
// input gate for tool. Every automated write into an agent pane goes
// through one (send.Gated).
func GatedPane(target any, tool string) *send.GatedPane {
	return send.Gated(target, InputGateTool(tool))
}
