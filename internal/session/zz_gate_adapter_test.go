package session

import "github.com/asheshgoplani/agent-deck/internal/tmux"

// recoveryFirstEnterCheck is the conductor recovery's check before its Enter, on a
// screen that stays as it is.
func recoveryFirstEnterCheck(message string) tmux.PostPasteCheck {
	return func(raw string, captureErr error) (bool, error) {
		pane := &fakeRecoveryPane{frame: func(int) (string, error) { return raw, captureErr }}
		return conductorRecoveryFirstEnterCheck(pane, "claude", message)(raw, captureErr)
	}
}
