package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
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
	var locks []*os.File
	for i := range 4 {
		f, err := os.OpenFile(filepath.Join(cache, fmt.Sprintf("status-poll-%d.lock", i)), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		locks = append(locks, f)
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	cmd := exec.CommandContext(t.Context(), bin, "status", "--json")
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "PATH=" + home + ":" + os.Getenv("PATH"), "AGENTDECK_SKIP_UPDATE_CHECK=1", "NO_COLOR=1"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var got struct {
		Live  *bool
		Total int
	}
	if err != nil || json.Unmarshal(out, &got) != nil || got.Live == nil || *got.Live || got.Total != 0 || !bytes.Contains(stderr.Bytes(), []byte("stored")) {
		t.Fatalf("expected stored status, got %v %s %s", err, out, stderr.String())
	}
	if elapsed := time.Since(start); elapsed < 4500*time.Millisecond || elapsed > 10*time.Second {
		t.Fatalf("unexpected wait %s", elapsed)
	}

	command := func(args ...string) *exec.Cmd {
		child := exec.CommandContext(t.Context(), bin, args...)
		child.Dir, child.Env = home, cmd.Env
		return child
	}
	syncCmd := command("list", "--json", "--sync")
	if b, e := syncCmd.CombinedOutput(); e == nil || syncCmd.ProcessState == nil || syncCmd.ProcessState.ExitCode() != 75 || !bytes.Contains(b, []byte("busy")) {
		t.Fatalf("explicit remote poll: %v %s", e, b)
	}
	interrupted := command("status", "--json")
	if err := interrupted.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	before := time.Now()
	signalErr := interrupted.Process.Signal(os.Interrupt)
	if err := interrupted.Wait(); signalErr != nil || err == nil || time.Since(before) > 2*time.Second {
		t.Fatalf("interrupt during wait: signal %v, wait %v", signalErr, err)
	}
	retry := command("status", "--json")
	var reply, diag bytes.Buffer
	retry.Stdout, retry.Stderr = &reply, &diag
	if err := retry.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	for _, f := range locks {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}
	got.Live = nil
	if err := retry.Wait(); err != nil || json.Unmarshal(reply.Bytes(), &got) != nil || got.Live != nil || bytes.Contains(diag.Bytes(), []byte("stored")) {
		t.Fatalf("retry after release: %v %s %s", err, reply.String(), diag.String())
	}
}
