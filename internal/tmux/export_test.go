package tmux

import (
	"os/exec"
	"testing"
)

// SetCachedSubstateForTest seeds the cached substate so tests can exercise
// layers that read it without classifying a real pane. It lives in a _test.go
// file so it never ships in the binary (issue #2986 item 6).
func (s *Session) SetCachedSubstateForTest(sub Substate, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastSubstate, s.lastSubstateDetail = sub, detail
}

// ResetServerAliveCacheForTest forces the next IsServerAlive call to probe, now and after the test.
func ResetServerAliveCacheForTest(t testing.TB) {
	t.Helper()
	resetServerAliveCache()
	t.Cleanup(resetServerAliveCache)
}

// SetKeySenderHookForTest runs hook with the tmux arguments of every key
// delivery command (send-keys, load-buffer, paste-buffer) right before it is
// built, for the rest of the test.
func SetKeySenderHookForTest(t testing.TB, hook func(args []string)) {
	t.Helper()
	orig := keySenderExec
	keySenderExec = func(socketName string, args ...string) *exec.Cmd {
		hook(args)
		return orig(socketName, args...)
	}
	t.Cleanup(func() { keySenderExec = orig })
}
