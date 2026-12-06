//go:build unix

package security

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// sshd skips an AuthorizedKeysFile that is not a regular file; the probe
// must too, and must not block opening a FIFO.
func TestAuthorizedKeysSkipsNonRegularFile(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".ssh", "authorized_keys"), "ssh-ed25519 "+edBlob+" one\n", 0o600)
	if err := syscall.Mkfifo(filepath.Join(home, ".ssh", "authorized_keys2"), 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		got, err := AuthorizedKeys(Env{Home: home})
		done <- result{len(got), err}
	}()
	select {
	case r := <-done:
		if r.err != nil || r.n != 1 {
			t.Fatalf("want the one key from the regular file and no error, got %d, %v", r.n, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("AuthorizedKeys blocked on a FIFO authorized_keys2")
	}
}
