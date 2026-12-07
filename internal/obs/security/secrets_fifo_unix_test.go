//go:build unix

package security

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO where the secret-file probe expects a directory (~/.ssh, a config
// dir's profiles) must not block it: one mkfifo by a same-user process
// would otherwise stall every collector run with no probe status saying so.
func TestSecretFilesFIFODirDoesNotBlock(t *testing.T) {
	home := t.TempDir()
	cfg := filepath.Join(home, ".agent-deck")
	if err := os.MkdirAll(cfg, 0o700); err != nil {
		t.Fatal(err)
	}
	fifos := []string{filepath.Join(home, ".ssh"), filepath.Join(cfg, "profiles")}
	for _, p := range fifos {
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}
	}
	// Unblock a reader stuck in open so a failing run does not leak it.
	t.Cleanup(func() {
		for _, p := range fifos {
			if f, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = f.Close()
			}
		}
	})
	done := make(chan struct{})
	go func() {
		_, _ = SecretFiles(Env{Home: home, ConfigDirs: []string{cfg}})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("SecretFiles blocked on a FIFO in place of a directory")
	}
}
