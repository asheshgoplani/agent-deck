package main

import (
	"os"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Reply receipts belong to their session and go
// with its other hook artifacts when it is deleted.
func TestIssue3569CodexSendReceiptsPrunedOnDelete(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("AGENTDECK_PROFILE", "")
	storage, err := session.NewStorageWithProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	gone := session.NewInstanceWithTool("gone", t.TempDir(), "codex")
	keep := session.NewInstanceWithTool("keep", t.TempDir(), "codex")
	if err := saveSessionData(storage, []*session.Instance{gone, keep}, nil); err != nil {
		t.Fatal(err)
	}
	const thread = "prune-thread"
	for _, inst := range []*session.Instance{gone, keep} {
		rememberCodexSend(&codexAcceptedTurnReceipt{
			InstanceID: inst.ID, CodexSessionID: thread, TurnGeneration: thread + ":turn-1",
		}, session.SendEnvelope("sender")+"\nhi")
		if _, err := os.Lstat(codexSendPath(inst.ID, thread)); err != nil {
			t.Fatalf("receipt for %s not written: %v", inst.ID, err)
		}
	}
	if err := storage.DeleteInstance(gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(codexSendPath(gone.ID, thread)); !os.IsNotExist(err) {
		t.Fatalf("deleted session's reply receipts remain at %s (%v)", codexSendPath(gone.ID, thread), err)
	}
	if _, err := os.Lstat(codexSendPath(keep.ID, thread)); err != nil {
		t.Fatalf("another session's reply receipts were pruned: %v", err)
	}
}
