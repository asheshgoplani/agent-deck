package tmux

import (
	"testing"
	"time"
)

// Issue #3220: the cached status feed reports when a pane's substate was
// last classified, so the time must move only with a classification.
func TestCachedSubstateAt_SetByClassificationAndInherited(t *testing.T) {
	s := &Session{Name: "substate-at", Command: "claude", detectedTool: "claude", SocketName: DefaultSocketName()}
	if got := s.CachedSubstateAt(); !got.IsZero() {
		t.Fatalf("CachedSubstateAt before any classification = %v, want zero", got)
	}
	before := time.Now()
	s.mu.Lock()
	s.classifyFrameLocked("✻ Simmering…\n────────────────────────\n❯\n────────────────────────\nHaiku 4.5\n")
	s.mu.Unlock()
	at := s.CachedSubstateAt()
	if at.Before(before) || at.After(time.Now()) {
		t.Fatalf("CachedSubstateAt = %v, want the classification time (after %v)", at, before)
	}
	next := &Session{Name: "substate-at", Command: "claude", detectedTool: "claude", SocketName: DefaultSocketName()}
	next.InheritCachedSubstate(s)
	if next.CachedSubstate() != s.CachedSubstate() || !next.CachedSubstateAt().Equal(at) {
		t.Fatalf("inherited %q at %v, want %q at %v", next.CachedSubstate(), next.CachedSubstateAt(), s.CachedSubstate(), at)
	}
}
