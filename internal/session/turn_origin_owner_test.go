package session

import (
	"os"
	"path/filepath"
	"testing"
)

// The turn origin keeps the session id that set it: an unproven hook may
// clear only its own session's marker, and a SessionStart never clears the
// marker of its own session's turn.
func TestIssue3617_TurnOriginClearRules(t *testing.T) {
	setupConductorTest(t)
	const id = "0a1b2c3d-1700003617"
	if err := RecordTurnOriginFor(id, "s-a", "[HEARTBEAT] x", false); err != nil {
		t.Fatal(err)
	}
	EndTurnOrigin(id, "s-b", false)
	_ = RecordTurnOriginFor(id, "s-b", "typed by someone", false)
	ClearTurnOriginOnSessionStart(id, "s-b", false)
	ClearTurnOriginOnSessionStart(id, "s-a", true)
	if got := LoadTurnOrigin(id); got != TurnOriginHeartbeat {
		t.Fatalf("another session's hooks or a same-session SessionStart cleared the origin: %q", got)
	}
	EndTurnOrigin(id, "s-a", false)
	if got := LoadTurnOrigin(id); got != "" {
		t.Fatalf("the Stop of the session that set it must clear it, got %q", got)
	}
	_ = RecordTurnOriginFor(id, "s-a", "[HEARTBEAT] x", true)
	ClearTurnOriginOnSessionStart(id, "s-new", true)
	if got := LoadTurnOrigin(id); got != "" {
		t.Fatalf("a new session's SessionStart (owner) must clear an older origin, got %q", got)
	}
	_ = RecordTurnOriginFor(id, "s-a", "[HEARTBEAT] x", true)
	EndTurnOrigin(id, "", true)
	if got := LoadTurnOrigin(id); got != "" {
		t.Fatalf("the owner's Stop clears unconditionally, got %q", got)
	}
	// A symlinked origin file is not read.
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("order:evil"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, turnOriginPath(id)); err != nil {
		t.Fatal(err)
	}
	if got := LoadTurnOrigin(id); got != "" {
		t.Fatalf("a symlinked turn-origin file was read: %q", got)
	}
}
