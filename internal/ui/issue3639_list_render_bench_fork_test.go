package ui

import "github.com/asheshgoplani/agent-deck/internal/session"

// issue3639BenchMarkFork records a fork link for the list benchmark. On a
// revision without the field, make it a no-op to measure the same list.
func issue3639BenchMarkFork(inst *session.Instance, originID string) {
	inst.ForkedFrom = originID
}
