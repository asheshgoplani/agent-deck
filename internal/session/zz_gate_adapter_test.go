package session

import "github.com/asheshgoplani/agent-deck/internal/tmux"

// recoveryFirstEnterCheck is the conductor recovery's check before its first
// Enter (the red run swaps in that head's inline check).
func recoveryFirstEnterCheck(message string) tmux.PostPasteCheck {
	return conductorRecoveryFirstEnterCheck("claude", message)
}
