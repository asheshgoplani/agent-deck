package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Regression tests for the five cases of the round-4 review of #3584. Each
// one checks the other side of the maintainer's probe for its case: the fix
// must not wake the parent where it did not before.

// Case 1: a busy instance keeps the attention it had. A menu the parent was
// told about stays told while a timed-out refresh holds the lock, and the
// poll that reads it again once the lock is free does not wake again.
func TestUntieredBootEdge_BusyInstanceKeepsToldMenu(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)
	b.pane = SubstateInteractiveMenu
	poll()
	b.wantWakes(t, 1, "the menu")

	b.child.mu.Lock()
	finished := make(chan struct{})
	go func() {
		poll()
		close(finished)
	}()
	select {
	case <-finished:
		b.child.mu.Unlock()
	case <-time.After(750 * time.Millisecond):
		b.child.mu.Unlock()
		<-finished
		t.Fatal("a busy instance stalled the poll")
	}
	poll()
	b.wantWakes(t, 1, "the told menu, read again after the lock was free")
}

// Case 2: a replacement spawn that boots quietly to its prompt is the boot,
// as the first spawn was, and a spawn record the sweep removes is no news.
func TestUntieredBootEdge_ReplacementSpawnBootIsQuiet(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)

	clearUntokenedRecords(b.child.ID)
	spawned := now.Add(-2 * time.Second)
	b.untokenedSpawn(t, spawned)
	b.hookEvent("SessionStart", spawned.Add(time.Second))
	for range 3 {
		poll()
	}
	b.wantQuiet(t)
	if bootOf, ok := readUntokenedRecord(b.child.ID, ".boot"); !ok || !bootOf.Equal(spawned) {
		t.Fatalf("the replacement's boot must be confirmed for its own spawn: %v %v", bootOf, ok)
	}

	clearUntokenedRecords(b.child.ID)
	poll()
	poll()
	b.wantQuiet(t)
}

// Case 2: a spawn record swept while its boot's menu is open is no news.
func TestUntieredBootEdge_SweptRecordWithMenuOpenIsQuiet(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)
	b.pane = SubstateInteractiveMenu
	poll()
	b.wantWakes(t, 1, "the menu")
	clearUntokenedRecords(b.child.ID)
	poll()
	poll()
	b.wantWakes(t, 1, "the menu, its spawn record swept")
}

// Case 3: a blocking event of the previous process, before the fresh-start
// token, is not this boot's attention: the boot still gets its info line.
func TestFreshStartBoot_EarlierBlockingEventIsStillBoot(t *testing.T) {
	f := newTurnTestFixture(t)
	st := stubRestartPIDs(t)
	st.substate = string(SubstateIdleAtEmptyPrompt)
	f.freshStart(time.Now().Add(-10 * time.Second))
	if err := os.MkdirAll(filepath.Dir(hookStatusFilePath(f.child.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	appendHookHistoryLine(t, f.child.ID, "PermissionRequest", time.Now().Add(-time.Minute))
	tok, ok := readFreshStartToken(f.child.ID)
	if !ok {
		t.Fatal("missing fresh-start token")
	}
	zero := uint64(0)
	tok.TurnSeq = &zero
	writeTokenFile(freshStartDir, f.child.ID, ".json", tok)
	st.hook = sessionStartNow()
	appendHookHistoryLine(t, f.child.ID, "SessionStart", time.Now())
	f.turnSeqFile(t, 0)
	f.d.recordTerminalTurns("default", f.byID, f.status("waiting"), nil)
	if got := f.pending(t); len(got) != 1 || got[0] != freshStartLine || *f.sends != 0 {
		t.Fatalf("the boot after an earlier process's request: records=%q wakes=%d", got, *f.sends)
	}
}

// Case 4: an unknown pane retires nothing, and a clear prompt still does: a
// request seen on an unreadable pane, then answered (the prompt is back past
// the grace), wakes once and adds nothing after.
func TestUntieredBootEdge_ClearPromptAfterUnknownPaneRetiresRequest(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-60*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)

	b.pane = SubstateNone
	appendHookHistoryLine(t, b.child.ID, "PermissionRequest", now.Add(-20*time.Second))
	poll()
	poll()
	b.wantWakes(t, 1, "the request on an unknown pane")
	b.pane = SubstateIdleAtEmptyPrompt
	poll()
	b.pane = SubstateNone
	poll()
	b.pane = SubstateIdleAtEmptyPrompt
	poll()
	b.wantWakes(t, 1, "the answered request")
}

// Case 4: a held menu that reads as an unknown pane for one poll is the same
// menu when it reads again.
func TestUntieredBootEdge_HeldMenuThroughUnknownPaneWakesOnce(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)
	b.pane = SubstateInteractiveMenu
	poll()
	b.pane = SubstateNone
	poll()
	b.pane = SubstateInteractiveMenu
	poll()
	b.wantWakes(t, 1, "one held menu")
}

// Case 4: only an unknown pane keeps the attention. A running pane shows the
// menu is gone, so a menu after it is a new one.
func TestUntieredBootEdge_RunningPaneRetiresMenu(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)
	b.pane = SubstateInteractiveMenu
	poll()
	b.wantWakes(t, 1, "the first menu")
	b.pane = SubstateRunning
	poll()
	time.Sleep(10 * time.Millisecond)
	b.pane = SubstateInteractiveMenu
	poll()
	b.wantWakes(t, 2, "a menu after the pane ran")
}

// Case 5: one event read first in the hook file and then also in the history,
// its line 400 ms later, is one occurrence; so is it once SessionStart has
// written over the hook file.
func TestUntieredBootEdge_BlockingHookThenItsHistoryLineWakesOnce(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)

	b.pane = SubstateInteractiveMenu
	at := now.Add(-2 * time.Second)
	b.hook = &HookStatus{Status: "waiting", Event: "PermissionRequest", UpdatedAt: at.Truncate(time.Second), ReceivedAt: at}
	poll()
	b.wantWakes(t, 1, "the request in the hook file")
	appendHookHistoryLine(t, b.child.ID, "PermissionRequest", at.Add(400*time.Millisecond))
	poll()
	b.hook = &HookStatus{Status: "waiting", Event: "SessionStart", UpdatedAt: now.Truncate(time.Second), ReceivedAt: now}
	poll()
	b.wantWakes(t, 1, "one request, in the hook file and then in the history")
}

// Case 5: two requests of the same kind 500 ms apart, each with its history
// line, are two occurrences.
func TestUntieredBootEdge_SameKindBlockingHooksAreDistinct(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)

	b.pane = SubstateInteractiveMenu
	first := now.Add(-2 * time.Second)
	b.hookEvent("PermissionRequest", first)
	poll()
	b.wantWakes(t, 1, "the first request")
	b.hookEvent("PermissionRequest", first.Add(500*time.Millisecond))
	poll()
	b.wantWakes(t, 2, "a second request 500 ms later")
}

// readUntokenedRecord and clearUntokenedRecords read and remove
// runtime/untokened-start/<id><suffix> by its literal path, so the tests
// build on main and fail there by assertion.
func readUntokenedRecord(id, suffix string) (time.Time, bool) {
	path, err := runtimeTokenPath("untokened-start", id, suffix)
	if err != nil {
		return time.Time{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, false
	}
	var rec struct {
		At time.Time `json:"at"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.At.IsZero() {
		return time.Time{}, false
	}
	return rec.At, true
}

func clearUntokenedRecords(id string) {
	for _, suffix := range []string{".json", ".boot"} {
		if path, err := runtimeTokenPath("untokened-start", id, suffix); err == nil {
			_ = os.Remove(path)
		}
	}
}
