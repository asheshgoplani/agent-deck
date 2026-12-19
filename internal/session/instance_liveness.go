package session

import "github.com/asheshgoplani/agent-deck/internal/tmux"

// ExistsState is Exists with an indeterminate probe kept apart: when the
// tmux server's socket refused the connect while a server still holds it
// (on macOS, a busy live server, #3634) the answer is
// tmux.LivenessIndeterminate, which Exists folds into true. A caller that
// would restart or otherwise act on a dead session acts only on
// tmux.LivenessAbsent. No tmux session at all is absent.
func (i *Instance) ExistsState() tmux.LivenessState {
	ts := i.GetTmuxSession()
	if ts == nil {
		return tmux.LivenessAbsent
	}
	return ts.ExistsState()
}
