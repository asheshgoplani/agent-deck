package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Exercise the real notifier binary and tmux status detection with a Claude
// pane that settles without writing a reply, past the transcript flush window.
func TestUntieredIdleBinary(t *testing.T) {
	parallelSubprocessTest(t)
	e := newDeliveryEnv(t)
	writeFile(t, filepath.Join(e.root, "config", "agent-deck", "config.toml"),
		fmt.Sprintf("[claude]\ncommand = %q\nhooks_enabled = false\n", filepath.Join(e.root, "fakebin", "claude")), 0o600)
	parent := e.startFakeNoHooks("parent", "idle", "")
	child := e.startFakeNoHooks("child", "busy", parent.id)
	writeFile(t, child.transcript, "{\"type\":\"system\",\"subtype\":\"init\"}\n", 0o600)
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(child.transcript, old, old); err != nil {
		t.Fatal(err)
	}
	e.startNotifyDaemon()
	issue2530WaitFor(t, 20*time.Second, "child running", func() bool { return e.childStatus(child.id) == "running" })
	e.setPhaseNoHooks(child, "idle")
	// The fake appends a turn-duration notice on settle; age that write too.
	if err := os.Chtimes(child.transcript, old, old); err != nil {
		t.Fatal(err)
	}
	issue2530WaitFor(t, 20*time.Second, "child settled", func() bool { return e.childStatus(child.id) == "waiting" })
	// Observe multiple notifier polls, including its asynchronous inbox writer.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := e.pendingFrom(parent.id, child.id); len(got) != 0 {
			t.Fatalf("silent idle produced parent inbox records: %+v", got)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Log("running -> waiting at empty prompt: no parent inbox record")
}
