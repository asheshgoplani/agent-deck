package session

import (
	"os"
	"path/filepath"
	"testing"
)

// Issue #3617, round 5 (decision 2, exact): an unknown hook
// (owner=false) sets an unattended origin only when none is set, never
// overwrites one, and clears only an origin it set itself (its session id +
// the per-set token). Overwrite-then-clear is impossible.

const (
	heartbeatPrompt3617r5 = "[HEARTBEAT] [ops] Status: 1 waiting."
	orderPrompt3617r5     = "[ORDER nightly] run the report"
)

func originID3617r5(t *testing.T, name string) string {
	t.Helper()
	id := "inst-r5-" + name
	t.Cleanup(func() { ClearTurnOrigin(id) })
	return id
}

func TestIssue3617_UnknownNeverOverwritesOwnersOrigin(t *testing.T) {
	id := originID3617r5(t, "overwrite")
	if err := RecordTurnOriginFor(id, "own", heartbeatPrompt3617r5, true); err != nil {
		t.Fatal(err)
	}
	if err := RecordTurnOriginFor(id, "other", orderPrompt3617r5, false); err != nil {
		t.Fatal(err)
	}
	if got := LoadTurnOrigin(id); got != TurnOriginHeartbeat {
		t.Fatalf("an unknown hook overwrote the owner's origin: %q", got)
	}
	EndTurnOrigin(id, "other", false)
	if err := RecordTurnOriginFor(id, "other", "hello", false); err != nil {
		t.Fatal(err)
	}
	if got := LoadTurnOrigin(id); got != TurnOriginHeartbeat {
		t.Fatalf("overwrite-then-clear: an unknown hook cleared the owner's origin, now %q", got)
	}
}

// The same session id is not enough: an origin the owner set is never
// cleared by an unknown hook, even one carrying the owner's session id.
func TestIssue3617_UnknownWithOwnersSessionIDCannotClear(t *testing.T) {
	id := originID3617r5(t, "same-sid")
	if err := RecordTurnOriginFor(id, "own", heartbeatPrompt3617r5, true); err != nil {
		t.Fatal(err)
	}
	EndTurnOrigin(id, "own", false)
	if got := LoadTurnOrigin(id); got != TurnOriginHeartbeat {
		t.Fatalf("an unknown hook with the owner's session id cleared the owner's origin: %q", got)
	}
	EndTurnOrigin(id, "own", true)
	if got := LoadTurnOrigin(id); got != "" {
		t.Fatalf("the owner clears its origin, still %q", got)
	}
}

// An unknown hook sets an origin when none is set; another session id
// cannot clear or replace it; its own Stop clears it.
func TestIssue3617_UnknownClearsOnlyTheOriginItSet(t *testing.T) {
	id := originID3617r5(t, "own-set")
	if err := RecordTurnOriginFor(id, "child", orderPrompt3617r5, false); err != nil {
		t.Fatal(err)
	}
	if got := LoadTurnOrigin(id); got != "order:nightly" {
		t.Fatalf("an unknown hook sets an unattended origin when none is set (fail safe), got %q", got)
	}
	if err := RecordTurnOriginFor(id, "other", heartbeatPrompt3617r5, false); err != nil {
		t.Fatal(err)
	}
	EndTurnOrigin(id, "other", false)
	if got := LoadTurnOrigin(id); got != "order:nightly" {
		t.Fatalf("another unknown session replaced or cleared the origin: %q", got)
	}
	EndTurnOrigin(id, "child", false)
	if got := LoadTurnOrigin(id); got != "" {
		t.Fatalf("an unknown hook clears the origin it set itself, still %q", got)
	}
}

// A claim left from an earlier set matches no later origin: the token is per
// set.
func TestIssue3617_StaleClaimMatchesNoLaterOrigin(t *testing.T) {
	id := originID3617r5(t, "stale-claim")
	if err := RecordTurnOriginFor(id, "child", orderPrompt3617r5, false); err != nil {
		t.Fatal(err)
	}
	claim, err := os.ReadFile(filepath.Join(GetHooksDir(), id+".turn-origin-claim"))
	if err != nil {
		t.Fatalf("the unknown set leaves its claim: %v", err)
	}
	EndTurnOrigin(id, "child", false)
	// The owner sets a new origin with the same session id; the old claim
	// is put back (a write that lost a race).
	if err := RecordTurnOriginFor(id, "child", heartbeatPrompt3617r5, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(GetHooksDir(), id+".turn-origin-claim"), claim, 0o600); err != nil {
		t.Fatal(err)
	}
	EndTurnOrigin(id, "child", false)
	if got := LoadTurnOrigin(id); got != TurnOriginHeartbeat {
		t.Fatalf("a stale claim cleared a later origin: %q", got)
	}
}

// Review nit: a reason change keeps the deferral's first time.
func TestIssue3617_DeferralKeepsSinceAcrossReasons(t *testing.T) {
	id := "inst-r5-since"
	writeDeferredMarker3617(t, id, "no_launch_receipt")
	if err := RecordInboxDeferred(id, "not_the_launched_agent"); err != nil {
		t.Fatal(err)
	}
	d, ok := LoadInboxDeferred(id)
	if !ok || d.Reason != "not_the_launched_agent" {
		t.Fatalf("marker %+v %v", d, ok)
	}
	if d.Since.Unix() != 1700000000 {
		t.Fatalf("a reason change reset since to %v: it understates how long the records waited", d.Since)
	}
}
