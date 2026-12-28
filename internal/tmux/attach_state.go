package tmux

import "errors"

// ErrServerNotAnswering is what an attach reports for LivenessUnknown. The
// caller adds its own way out (a key, a command, a button).
var ErrServerNotAnswering = errors.New("tmux isn't answering right now, it may just be busy")

// AttachState is ExistsState for a user who wants to attach (#3634): an
// absence that rests only on a refusal nobody can explain is LivenessUnknown.
// Everything automatic keeps using ExistsState, which never returns it.
func (s *Session) AttachState() LivenessState {
	state := s.ExistsState()
	if state == LivenessAbsent && SocketOwnerUnknown(s.SocketName) {
		return LivenessUnknown
	}
	return state
}

// SocketOwnerUnknown reports whether socketName's socket file refuses every
// connect and nothing says if a server still holds it: no kernel socket
// table, no recent listing, and no server pid recorded by this process. A
// recorded server that is gone settles it, and so does a missing file.
func SocketOwnerUnknown(socketName string) bool {
	return !validProofSelector(socketName) || SocketOwnerUnknownAt(SocketPathFor(socketName))
}

// SocketOwnerUnknownAt checks the exact path used by a tmux -S client.
func SocketOwnerUnknownAt(path string) bool {
	if !validSocketFilePath(path) {
		return true
	}
	file := socketFile(path)
	if file == nil || socketFileHeld(path) {
		return false
	}
	key := serverPIDKey(path)
	if _, known := socketBoundInProcNet(key); known {
		return false
	}
	r := ownerAtKey(key)
	return r.pid <= 0 || !r.matchesSocket(file) || (r.start == "" && processTmuxState(r.pid) != processStateNotTmux)
}
