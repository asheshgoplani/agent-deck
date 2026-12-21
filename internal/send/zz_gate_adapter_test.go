package send

import "github.com/asheshgoplani/agent-deck/internal/tmux"

// The input-gate tests reach production code through these two adapters,
// so the same test files also run against the head before the gate (the
// red run swaps in an adapter that calls that head's API). Here they are the
// production entry points: every automated write goes through Gated.

// gatedSubmit is the shared initial submit behind the input gate.
func gatedSubmit(p TypedSender, family, message string, expectedBreaks int, suggestionShown, composerEmpty bool, read ComposerFullBodyReader) error {
	_, err := TypeAndSubmitReport(Gated(p, family), message, expectedBreaks, suggestionShown, composerEmpty, read)
	return err
}

// gatePane is the surface a retry Enter or a draft is written through.
type gatePane interface {
	EnterPresser
	SendKeysChunked(content string) error
}

// gatedPane is the pane an automated retry or draft writes to.
func gatedPane(p any, family string) gatePane { return Gated(p, family) }

// gatedSubmitPatterns is gatedSubmit for a tool judged by resolved prompt
// patterns (a custom tool's config.toml prompt_patterns).
func gatedSubmitPatterns(p TypedSender, family string, patterns *tmux.ResolvedPatterns, message string) error {
	_, err := TypeAndSubmitReport(GatedWithPatterns(p, family, patterns), message, 0, false, false, nil)
	return err
}
