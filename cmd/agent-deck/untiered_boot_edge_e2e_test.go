package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A Claude child launched through a shell wrapper gets no fresh-start token
// (#2954 writes one only for a plain claude command), so its first idle edge,
// seen before its process ran any hook, reached the parent as an untiered,
// urgent "<child>: idle" and blocked the parent's Stop. The boot is not a
// finished turn: it must reach the parent as nothing urgent. The child's first
// turn still blocks the parent's Stop with its reply.
func TestUntieredBootEdge_WrappedLaunchDoesNotWake(t *testing.T) {
	t.Parallel()
	e := newRestartEnv(t)
	parent := e.startFake("parent", "idle", "")
	wrapped := `/bin/sh -c 'exec ` + filepath.Join(e.root, "fakebin", "claude") + ` "$@"' agentdeck`
	child := e.launchChildCmd("child", parent, wrapped, "")
	child.wait(t)
	issue2530WaitFor(t, 20*time.Second, "child at its prompt", func() bool {
		st := e.childStatus(child.id)
		return st == "idle" || st == "waiting"
	})
	time.Sleep(quietWindow) // a negative check: nothing urgent over several passes
	for _, rec := range e.pendingFrom(parent.id, child.id) {
		if rec["tier"] != "info" {
			t.Fatalf("the wrapped child's boot reached the parent as urgent: %v", rec)
		}
	}
	if out := e.stopHook(parent); strings.Contains(out, "block") {
		t.Fatalf("the parent's Stop must not block on the child's boot, got %s", out)
	}

	e.setPhase(child.fakeTarget, "busy")
	e.waitStatus(child.fakeTarget, "running")
	done := deliveryToken("FIRST_TURN_DONE")
	child.reply(t, "pong\n\n===AGENTDECK_DONE=== status=ok summary="+done)
	e.setPhase(child.fakeTarget, "idle")
	e.waitRecords(parent, child.fakeTarget, 20*time.Second, urgentWith(done))
	if out := e.stopHook(parent); !strings.Contains(out, "block") || !strings.Contains(out, done) {
		t.Fatalf("the child's first turn must block the parent's Stop with its reply, got %q", out)
	}
}
