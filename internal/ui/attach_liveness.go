package ui

import (
	"fmt"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// sessionLivenessForUI is sessionExistsForUI with an indeterminate probe
// or unknown one kept apart (#3634): the session's tmux server refused the connect while a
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
	if ts := inst.GetTmuxSession(); ts != nil {
		return ts.AttachState()
	}
	return tmux.LivenessAbsent
}

// refusedAttach reports an attach that found the session's tmux server
// refusing connections: retryable, and never a reason to restart by itself.
// When this process cannot tell a busy server from a dead one, the message
// also names the key that restarts the session.
func (h *Home) refusedAttach(inst *session.Instance, state tmux.LivenessState) {
	if state != tmux.LivenessUnknown {
		h.setError(fmt.Errorf("cannot reach %q: %w", inst.Title, tmux.ErrServerRefused))
		return
	}
	way := "restart the session"
	if key := h.actionKey(hotkeyRestart); key != "" {
		way = "press " + key + " to " + way
	}
	h.setError(fmt.Errorf("%w. Try again; if it stays that way, %s.", tmux.ErrServerNotAnswering, way)) //nolint:staticcheck // ST1005: a sentence shown to the user
}
