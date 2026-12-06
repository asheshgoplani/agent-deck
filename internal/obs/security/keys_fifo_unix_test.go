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
		got, err := AuthorizedKeys(Env{Home: home, DigestKey: fixtureDigestKey})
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

// A FIFO named like a system journal must not block the failed-login probe
// and is not a readable journal.
func TestSystemJournalFIFODoesNotBlock(t *testing.T) {
	dir := t.TempDir()
	mid := filepath.Join(dir, "0123456789abcdef")
	writeFile(t, filepath.Join(mid, "placeholder"), "", 0o600)
	if err := syscall.Mkfifo(filepath.Join(mid, "system.journal"), 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	done := make(chan bool, 1)
	go func() { done <- systemJournalReadable([]string{dir}) }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("a FIFO is not a readable system journal")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("systemJournalReadable blocked on a FIFO")
	}
}
