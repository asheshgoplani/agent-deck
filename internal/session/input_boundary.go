package session

import "github.com/asheshgoplani/agent-deck/internal/send"

// InputBoundaryFor is the input boundary check (send.InputBoundary) for a
// send to tool. gates are the composer gates its readiness wait used; pass
// zero gates when the send did not wait for readiness, so only an open menu
// or an unreadable pane refuses.
func InputBoundaryFor(tool string, gates send.PromptGates) send.InputBoundary {
	return send.InputBoundary{
		Tool:   PromptDetectorTool(tool),
		Gates:  gates,
		Cursor: tool == "cursor" && gates != (send.PromptGates{}),
	}
}
