package session

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Issue #3617, round 4 (decision A): while a Claude session's last turn edge
// was deferred (its hooks could not be proven its own Claude's), nothing
// delivers its records automatically. The deferral is visible and lossless.
// The tests write the hook handler's marker file by its path, the contract
// between the hook handler and the daemon.

func writeDeferredMarker3617(t *testing.T, id, reason string) {
	t.Helper()
	dir := GetHooksDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, id+".inbox-deferred")
	if err := os.WriteFile(path, []byte(reason+"\n"+"1700000000"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
}

// The wake line typed into a deferred Claude parent's own pane says the
// records are waiting and names the drain for its own inbox, instead of
// claiming they are in this turn's context. A parent that is not deferred
// keeps the plain line.
func TestIssue3617_DeferredClaudeWakeNamesTheDrain(t *testing.T) {
	deferred := &Instance{ID: "inst-deferred-3617w", Title: "parent", Tool: "claude", Status: StatusIdle}
	plain := &Instance{ID: "inst-plain-3617w", Title: "parent", Tool: "claude", Status: StatusIdle}
	writeDeferredMarker3617(t, deferred.ID, "no_agent_marker")
	msg := "[INBOX] urgent · kid (c1): waiting" + nudgeContextSuffix

	got := wakeLineFor(deferred, msg)
	if strings.Contains(got, "in this turn's context") {
		t.Fatalf("a deferred parent's wake line still claims the details are in context: %q", got)
	}
	if !strings.Contains(got, "records are waiting") || !strings.Contains(got, "`agent-deck inbox drain --json "+deferred.ID+"`") {
		t.Fatalf("a deferred parent's wake line must say the records wait and name its drain: %q", got)
	}
	if strings.Contains(got, "\n") {
		t.Fatalf("the wake line must stay one line: %q", got)
	}
	if got := wakeLineFor(plain, msg); got != msg {
		t.Fatalf("a parent that is not deferred keeps its line, got %q", got)
	}
	if got := wakeLineFor(deferred, DigestNudgeMessage(2, 1)); !strings.Contains(got, "agent-deck inbox drain --json "+deferred.ID) {
		t.Fatalf("the digest wake of a deferred parent must name its drain: %q", got)
	}
}

// The TTL sweep never deletes the records of an instance whose last turn
// edge was deferred; it still sweeps every other instance's.
func TestIssue3617_TTLSweepKeepsDeferredInstanceRecords(t *testing.T) {
	// Unique ids and fingerprints per run: the producer's in-process dedup
	// cache outlives a removed inbox file (go test -count=N).
	run := strconv.FormatInt(time.Now().UnixNano(), 36)
	deferredID, plainID := "inst-deferred-3617ttl-"+run, "inst-plain-3617ttl-"+run
	writeDeferredMarker3617(t, deferredID, "not_the_launched_agent")
	old := time.Now().Add(-30 * 24 * time.Hour)
	for _, id := range []string{deferredID, plainID} {
		t.Cleanup(func() { _ = os.Remove(InboxPathFor(id)) })
		ev := TransitionNotificationEvent{
			ChildSessionID: "kid-3617ttl", ChildTitle: "kid", FromStatus: "running", ToStatus: "waiting",
			Timestamp: old, LastOutputHash: "h-" + id + "-" + run, Text: "old record for " + id,
		}
		if err := WriteInboxEvent(id, ev); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := SweepInboxByTTL(7 * 24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	if !InboxHasPending(deferredID) {
		t.Fatal("the TTL sweep deleted the records of an instance whose last turn edge was deferred")
	}
	if InboxHasPending(plainID) {
		t.Fatal("control: the TTL sweep must still delete another instance's expired records")
	}
}
