package session

import "github.com/asheshgoplani/agent-deck/internal/tmux"

// SetTmuxSessionForTest assigns the unexported tmuxSession field. Tests in
// other packages (notably internal/ui) need this to construct an Instance with
// a *tmux.Session attached without going through storage hydration or a real
// tmux server.
//
// Do not call from non-test code; production paths populate tmuxSession via
// Start (instance.go) or storage.LoadWithGroups (storage.go).
func (i *Instance) SetTmuxSessionForTest(s *tmux.Session) {
	i.tmuxSession = s
}

// SetTerminatedPaneSubstateForTest records a terminated-pane verdict (as
// classifyTerminatedPane does) so tests in other packages can drive a
// non-empty substate without a real pane. Test-only, like the helper above.
func (i *Instance) SetTerminatedPaneSubstateForTest(sub Substate) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.terminatedPaneSubstate = sub
}

// HoldLockForTest takes the instance mutex as a writer, as UpdateStatus does
// across its tmux subprocess calls, and returns its release. Tests in other
// packages use it to prove a draw path never waits on another session's
// lock (#1753). Test-only, like the helpers above.
func (i *Instance) HoldLockForTest() (release func()) {
	i.mu.Lock()
	return i.mu.Unlock
}

// SetMarkSeenHookForTest sets the hook markSeen runs between a visit's
// decision and its mark write, so tests in other packages (internal/ui) can
// land an input in that window. nil clears it. Test-only, like the helpers
// above.
func SetMarkSeenHookForTest(f func()) {
	testHookMarkSeenUnlocked = f
}
