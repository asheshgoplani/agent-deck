package session

import (
	"strings"
	"sync"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// InputGateTool maps an agent-deck tool name to its send input-gate family
// (send.ComposerAtInput): the composer shape the gate must positively see
// before any key goes into the pane. Compatible custom tools take their
// base tool's family; another built-in tool is judged by its own prompt
// patterns in the bottom rows; the plain shell is the shell family; a
// custom tool with no known composer is the custom family, judged by its
// configured prompt_patterns (GatedPane resolves them).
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
	case send.GateGemini, send.GateOpenCode, "opencode2", send.GateCrush, "cursor", "deepseek", "omp":
		return t
	case "", send.GateShell:
		return send.GateShell
	}
	if tmux.DefaultRawPatterns(t) != nil {
		// A built-in tool without a composer reader: its own prompt
		// patterns, scoped to the bottom rows (send.ComposerAtInput).
		return t
	}
	return send.GateCustom
}

// MessageRefusal refuses a message that tool would not take as a message
// (send.MessageRefusal), before it is queued or typed.
func MessageRefusal(tool, message string) error {
	if isHermesTool(tool) {
		return send.MessageRefusal("hermes", message)
	}
	return send.MessageRefusal(InputGateTool(tool), message)
}

var customGateWarned sync.Map

// GatedPane wraps target (normally the session's *tmux.Session) behind the
// input gate for tool. Every automated write into an agent pane goes
// through one (send.Gated).
//
// A pattern tool and a custom tool are judged by their resolved prompt
// patterns: the built-in defaults merged with the user's config.toml
// prompt_patterns and prompt_patterns_extra (MergeToolPatterns), the same
// patterns status detection reads the pane with.
func GatedPane(target any, tool string) *send.GatedPane {
	family := InputGateTool(tool)
	var resolved *tmux.ResolvedPatterns
	switch {
	case family == send.GateCustom:
		resolved = gatePromptPatterns(tool)
		if resolved == nil || len(resolved.PromptStrings)+len(resolved.PromptRegexps) == 0 {
			if _, seen := customGateWarned.LoadOrStore(tool, true); !seen {
				logging.ForComponent(logging.CompSession).Warn("input_gate_custom_tool_without_prompt_patterns",
					"tool", logging.SanitizeValue(tool),
					"detail", "automated sends are refused only on a blank pane, a menu, a dialog or an approval panel; set prompt_patterns for this tool to gate them on its composer")
			}
		}
	case family != send.GateShell && family == strings.ToLower(strings.TrimSpace(tool)) && tmux.DefaultRawPatterns(family) != nil && !composerReaderFamily(family):
		resolved = gatePromptPatterns(tool)
	}
	g := send.GatedWithPatterns(target, family, resolved)
	if cfg, err := LoadUserConfig(); err == nil {
		g.SetEchoWait(cfg.GetSendEchoWait())
	}
	if HoldsWhileWorking(tool) {
		g.SetHermes()
	}
	return g
}

// HoldsWhileWorking reports a tool that is sent a message only at rest: a send
// that meets it working waits in the queue. Measured with Hermes 0.21.7.
func HoldsWhileWorking(tool string) bool {
	return isHermesTool(tool)
}

// SupportsDraftComposer reports whether tool has a verified multiline agent
// composer that holds pasted text as an unsent draft until the user explicitly
// submits it. Plain shells, unknown custom tools, and tools without a terminal
// composer (such as deepseek) return false so forwarded output can never
// execute newlines as commands.
func SupportsDraftComposer(tool string) bool {
	switch InputGateTool(tool) {
	case send.GateClaude, send.GateCodex, send.GateGemini,
		send.GateAntigravity, send.GateOpenCode, "opencode2",
		"devin", "cursor", "omp", "pi":
		return true
	default:
		return false
	}
}

// composerReaderFamily: families judged by a composer reader of their own,
// not by prompt patterns.
func composerReaderFamily(family string) bool {
	switch family {
	case send.GateClaude, send.GateCodex, send.GateGemini, send.GateAntigravity, send.GateOpenCode, "opencode2", send.GateCrush, "cursor", "deepseek", "omp", "devin":
		return true
	}
	return false
}

func gatePromptPatterns(tool string) *tmux.ResolvedPatterns {
	raw := MergeToolPatterns(tool)
	if raw == nil {
		return nil
	}
	resolved, err := tmux.CompilePatterns(raw)
	if err != nil {
		return nil
	}
	return resolved
}
