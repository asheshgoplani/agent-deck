//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The notify writer reads the status snapshot while it holds the writer
// lock. A FIFO planted at that path, with no writer, must not stall it: the
// notify must return promptly and leave the FIFO in place.
func TestIssue3569CodexNotifyStatusFIFODoesNotBlock(t *testing.T) {
	const instance, thread = "fifo-worker", "fifo-thread"
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	setupCodexNotify2899(t, instance, thread)
	if err := os.MkdirAll(getHooksDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(getHooksDir(), instance+".json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	os.Args = []string{"agent-deck", "codex-notify",
		`{"type":"agent-turn-complete","thread-id":"` + thread + `","turn-id":"turn-1","last-assistant-message":"Done."}`}

	done := make(chan struct{})
	go func() {
		defer close(done)
		handleCodexNotify()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		// Release the blocked reader so the goroutine ends with the test.
		if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
		<-done
		t.Fatal("codex-notify blocked for over 5s opening a FIFO at the status path under the writer lock")
	}
	info, err := os.Lstat(fifo)
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("status path after notify: %v, %v; want the FIFO left untouched", info, err)
	}
}
