//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Under the notify writer lock, a completion that meets a held verified
// reply from another turn must not open or read the Codex rollout: a large
// or slow rollout would otherwise hold the lock while queued writers drop
// their status after codexWriterLockBudget. inotify records every open and
// read of the rollout made by the locked writer.
func TestIssue3569CodexWriterLockReadsNoRollout(t *testing.T) {
	const instance, thread, sender = "inotify-worker", "inotify-thread", "inotify-sender"
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	setupCodexNotify2899(t, instance, thread)
	t.Cleanup(session.SetCommsLedgerForTest(false))
	paths, err := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".codex", "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("find seeded rollout: %v, %v", paths, err)
	}

	tagged := session.SendEnvelope(sender) + "\nRun the checks."
	lock, err := session.AcquireCodexAcceptanceLock(thread, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	rememberCodexSend(&codexAcceptedTurnReceipt{
		InstanceID: instance, CodexSessionID: thread, TurnGeneration: thread + ":turn-1",
	}, tagged)
	lock.Release()
	if hook := runCodexNotifyPayload(t, instance, map[string]any{
		"type": "agent-turn-complete", "thread-id": thread, "turn-id": "turn-1",
		"input-messages": []string{tagged}, "last-assistant-message": "Done turn-1",
	}); hook.CodexReplyFrom != sender {
		t.Fatalf("turn-1 did not publish its verified reply: %+v", hook)
	}

	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Skipf("inotify unavailable: %v", err)
	}
	defer syscall.Close(fd)
	if _, err := syscall.InotifyAddWatch(fd, paths[0], syscall.IN_OPEN|syscall.IN_ACCESS); err != nil {
		t.Skipf("inotify watch unavailable: %v", err)
	}

	writeCodexHookStatusDone(instance, "waiting", thread, "agent-turn-complete", "turn-2",
		&codexNotifyText{LastAssistantMessage: "Done turn-2"})

	buf := make([]byte, 4096)
	n, err := syscall.Read(fd, buf)
	if err == nil && n > 0 {
		t.Fatalf("the locked notify writer opened or read the Codex rollout (%d bytes of inotify events)", n)
	}
	if err != nil && !errors.Is(err, syscall.EAGAIN) {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(getHooksDir(), instance+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"codex_completed_generation":"`+thread+`:turn-2"`) {
		t.Fatalf("turn-2 did not publish: %s", data)
	}
}
