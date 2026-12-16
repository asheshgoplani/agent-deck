package session

import "testing"

// Issue #3617 review (codex 2): the hook handler's drop markers are pruned
// with the instance's other hook artifacts.
func TestIssue3617_DropMarkersArePrunedWithTheInstance(t *testing.T) {
	for _, name := range []string{"inst-3617.bg-worker-dropped", "inst-3617.foreign-claude-hook", ".inst-3617.foreign-claude-hook.tmp-123"} {
		if got := hookArtifactID(name); got != "inst-3617" {
			t.Errorf("hookArtifactID(%q) = %q, want inst-3617", name, got)
		}
	}
}

// Round-7 review nit: the turn-origin lock must be filed under its instance id,
// not under "<id>.turn-origin" (the generic ".lock" suffix must not win).
func TestIssue3617_TurnOriginLockIsFiledUnderTheInstance(t *testing.T) {
	for _, name := range []string{"inst-3617.turn-origin.lock", ".inst-3617.turn-origin.lock.tmp-123"} {
		if got := hookArtifactID(name); got != "inst-3617" {
			t.Errorf("hookArtifactID(%q) = %q, want inst-3617", name, got)
		}
	}
}
