package harness

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSharedEvalBinary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-deck")
	if err := os.WriteFile(path, []byte("old"), 0o700); err != nil {
		t.Fatal(err)
	}
	var builds atomic.Int32
	build := func(out string) error {
		builds.Add(1)
		return os.WriteFile(out, []byte("current"), 0o700)
	}
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			bin, err := sharedBinary(dir, build)
			if err == nil && bin != path {
				err = errors.New("packages did not share the same binary")
			}
			results <- err
		}()
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if builds.Load() != 1 {
		t.Fatalf("built %d times, want one", builds.Load())
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "current" {
		t.Fatalf("stale binary: %q, %v", b, err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := sharedBinary(dir, build); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("expected changed binary error, got %v", err)
	}
}

func TestSharedEvalBuildFailure(t *testing.T) {
	dir := t.TempDir()
	interrupted := errors.New("interrupted build")
	_, err := sharedBinary(dir, func(out string) error {
		if err := os.WriteFile(out, []byte("partial"), 0o700); err != nil {
			return err
		}
		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatal(err)
	}
	bin, err := sharedBinary(dir, func(out string) error { return os.WriteFile(out, []byte("complete"), 0o700) })
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(bin); err != nil || string(b) != "complete" {
		t.Fatalf("partial binary reused: %q, %v", b, err)
	}
}
