package harness

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestStatusBusyWhenAllPollSlotsHeld(t *testing.T) {
	bin, err := buildAgentDeck()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	cache := filepath.Join(home, ".cache", "agent-deck")
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	run := func() ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), bin, "status", "--json")
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "PATH=" + home + ":" + os.Getenv("PATH"), "AGENTDECK_SKIP_UPDATE_CHECK=1", "NO_COLOR=1"}
		return cmd.CombinedOutput()
	}
	if out, err := run(); err != nil {
		t.Fatalf("uncontended status: %v, %s", err, out)
	}
	// Simulate four other clients holding the shared polling budget.
	for i := range 4 {
		f, err := os.OpenFile(filepath.Join(cache, fmt.Sprintf("status-poll-%d.lock", i)), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
	}
	out, err := run()
	if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 75 || !bytes.Contains(out, []byte("busy")) {
		t.Fatalf("expected temporary failure for busy status, got %v, %s", err, out)
	}
}
