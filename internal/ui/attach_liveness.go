package ui

import (
	"fmt"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// sessionLivenessForUI is sessionExistsForUI with an indeterminate probe
// kept apart (#3634): the session's tmux server refused the connect while a
// server still holds its socket (on macOS, a busy live server). The attach
// paths restart a session only on a definite absence; on an indeterminate
// probe they ask the user to try again (refusedAttach). A test override of
// sessionExists answers present or absent.
func (h *Home) sessionLivenessForUI(inst *session.Instance) tmux.LivenessState {
	if h.sessionExists != nil {
		if h.sessionExists(inst) {
			return tmux.LivenessPresent
		}
		return tmux.LivenessAbsent
	}
	if inst == nil {
		return tmux.LivenessAbsent
	}
	return inst.ExistsState()
}

// refusedAttach reports an attach that found the session's tmux server
// refusing connections: retryable, and never a reason to restart.
func (h *Home) refusedAttach(inst *session.Instance) {
	h.setError(fmt.Errorf("cannot reach %q: %w", inst.Title, tmux.ErrServerRefused))
}
