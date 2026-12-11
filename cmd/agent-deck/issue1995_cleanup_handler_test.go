package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// runCleanupForce drives the real `worktree cleanup --force` handler from cwd,
// calling beforeConfirm once the handler is blocked on the [y/N] prompt (so
// the repository can change between classification and deletion), then
// answers "y". It returns the handler's stdout.
func runCleanupForce(t *testing.T, cwd, profile string, beforeConfirm func()) string {
	t.Helper()
	t.Chdir(cwd)

	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	origIn, origOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	restore := func() { os.Stdin, os.Stdout = origIn, origOut }
	defer restore()

	var mu sync.Mutex
	var buf bytes.Buffer
	sawPrompt := make(chan struct{})
	var once sync.Once
	go func() {
		chunk := make([]byte, 4096)
		for {
			n, rerr := outR.Read(chunk)
			if n > 0 {
				mu.Lock()
				buf.Write(chunk[:n])
				has := strings.Contains(buf.String(), "Continue?")
				mu.Unlock()
				if has {
					once.Do(func() { close(sawPrompt) })
				}
			}
			if rerr != nil {
				return
			}
		}
	}()
	go func() {
		select {
		case <-sawPrompt:
		case <-time.After(60 * time.Second):
		}
		if beforeConfirm != nil {
			beforeConfirm()
		}
		_, _ = io.WriteString(inW, "y\n")
	}()

	handleWorktreeCleanup(profile, []string{"--force"})
	restore()
	_ = outW.Close()
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	return buf.String()
}

func dirExists(p string) bool { _, err := os.Stat(p); return err == nil }

// Regression for #1995: `worktree cleanup --force` inferred orphanhood from
// the session registry only, deleting worktrees that held unpushed commits.
// Unregistered worktrees with unpushed work must be protected even under
// --force, while genuinely empty unregistered ones are still removed.
func TestRegression_Issue1995_CleanupForceKeepsUnpushedWorktree(t *testing.T) {
	main, unpushed, busy, empty, _ := cleanupFixture(t)
	out := runCleanupForce(t, main, "_test_1995a", nil)
	if !dirExists(unpushed) {
		t.Errorf("#1995: --force deleted worktree with an unpushed commit\n%s", out)
	}
	if dirExists(empty) || dirExists(busy) {
		t.Errorf("clean, pushed unregistered worktrees should still be removed (empty=%v busy=%v)\n%s", dirExists(empty), dirExists(busy), out)
	}
}

// Regression for #1995: reality is re-checked at the deletion boundary. A
// worktree that was clean when classified, but gained an unpushed commit while
// the confirmation prompt was waiting, must survive --force.
func TestRegression_Issue1995_CleanupRevalidatesAfterConfirmation(t *testing.T) {
	main, _, _, empty, _ := cleanupFixture(t)
	out := runCleanupForce(t, main, "_test_1995b", func() {
		if err := os.WriteFile(filepath.Join(empty, "late"), []byte("late work\n"), 0o600); err != nil {
			t.Error(err)
			return
		}
		runFixtureGit(t, empty, "add", "late")
		runFixtureGit(t, empty, "commit", "-m", "late unpushed work")
	})
	if !dirExists(empty) {
		t.Errorf("#1995: worktree that gained an unpushed commit during confirmation was deleted\n%s", out)
	}
}
