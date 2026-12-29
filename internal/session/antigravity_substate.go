package session

import "github.com/asheshgoplani/agent-deck/internal/tmux"

func (i *Instance) antigravityPaneSubstate(sub Substate, ts *tmux.Session) Substate {
	if sub != SubstateNone || ts == nil || !IsAntigravityCompatible(i.Tool) {
		return sub
	}
	if !ts.Exists() || ts.IsPaneDead() {
		return sub // no live frame, as getSubstate reports for a dead pane
	}
	raw, err := ts.CapturePane()
	if err != nil {
		return sub
	}
	return tmux.ClassifyAntigravitySubstate(raw)
}

// antigravityMenuOnScreenLocked reports whether an Antigravity session's pane
// shows a sign-in, workspace-trust or first-run menu (#3624). Such a session
// is blocked on the operator and reads waiting, never idle, even after the
// operator has seen it. Caller holds i.mu; it is released around the capture.
// stopped reports a concurrent Kill() published while unlocked.
func (i *Instance) antigravityMenuOnScreenLocked(pass *StatusUpdatePass) (open, stopped bool) {
	if i.tmuxSession == nil || !pass.IsAntigravityCompatible(i.Tool) {
		return false, false
	}
	ts := i.tmuxSession
	i.mu.Unlock()
	raw, err := ts.CapturePane()
	// A remain-on-exit pane can keep the last menu after the process exits.
	open = err == nil && tmux.ClassifyAntigravitySubstate(raw) == SubstateInteractiveMenu && !ts.IsPaneDead()
	i.mu.Lock()
	if i.Status == StatusStopped {
		return false, true
	}
	return open && ts == i.tmuxSession, false
}
